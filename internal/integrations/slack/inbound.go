package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// respondWithin bounds answering a press, rate limits included.
const respondWithin = 20 * time.Second

// callback is what wraps an event.
type callback struct {
	TeamID   string          `json:"team_id"`
	Shared   bool            `json:"is_ext_shared_channel"`
	Event    json.RawMessage `json:"event"`
	Installs []struct {
		TeamID string `json:"team_id"`
		UserID string `json:"user_id"`
		IsBot  bool   `json:"is_bot"`
	} `json:"authorizations"`
}

// message is a direct message or a mention.
type message struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"`
	Hidden      bool   `json:"hidden"`
	User        string `json:"user"`
	BotID       string `json:"bot_id"`
	Text        string `json:"text"`
	TS          string `json:"ts"`
	ThreadTS    string `json:"thread_ts"`
	Channel     string `json:"channel"`
	ChannelType string `json:"channel_type"`
	// UserTeam and SourceTeam are set in a channel shared with another workspace, and Team is the author's workspace elsewhere.
	UserTeam    string `json:"user_team"`
	SourceTeam  string `json:"source_team"`
	Team        string `json:"team"`
	Attachments []struct {
		Shared     bool              `json:"is_share"`
		Unfurl     bool              `json:"is_msg_unfurl"`
		AuthorID   string            `json:"author_id"`
		AuthorName string            `json:"author_name"`
		BotID      string            `json:"bot_id"`
		Text       string            `json:"text"`
		TS         json.Number       `json:"ts"`
		Files      []json.RawMessage `json:"files"`
	} `json:"attachments"`
}

// readable are the subtypes that are still a person writing.
var readable = []string{"", "file_share", "thread_broadcast", "me_message"}

// event handles one event. An error means that it was not taken and should be delivered again.
func (l *listener) event(ctx context.Context, raw json.RawMessage) error {
	var cb callback
	var kind struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &cb) != nil || json.Unmarshal(cb.Event, &kind) != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, answerTimeout)
	defer cancel()
	switch kind.Type {
	case "message", "app_mention":
		return l.message(ctx, cb)
	case "member_joined_channel", "channel_left", "group_left", "channel_id_changed":
		l.channel(ctx, cb, kind.Type)
	}
	return nil
}

// bots are the bot's own accounts: one for each workspace the app is installed in.
func (l *listener) bots(cb callback) []string {
	var out []string
	if l.creds.BotUserID != "" {
		out = append(out, l.creds.BotUserID)
	}
	for _, a := range cb.Installs {
		if a.IsBot && a.UserID != "" && !slices.Contains(out, a.UserID) {
			out = append(out, a.UserID)
		}
	}
	return out
}

func (l *listener) message(ctx context.Context, cb callback) error {
	var m message
	if json.Unmarshal(cb.Event, &m) != nil {
		return nil
	}
	direct := m.ChannelType == "im"
	bots := l.bots(cb)
	switch {
	case m.Type == "message" && !direct:
		// Only what is addressed to the bot is read.
		return nil
	case m.User == "" || m.TS == "" || m.Channel == "" || m.Hidden || !slices.Contains(readable, m.Subtype):
		return nil
	case m.BotID != "" || m.User == "USLACKBOT" || slices.Contains(bots, m.User):
		// Two bots answering one another would never stop, and the bot hears its own messages too.
		return nil
	}
	// The workspace is the author's own, which in a channel shared with another company may not be the one the app is installed in.
	team := m.UserTeam
	for _, t := range []string{m.SourceTeam, m.Team} {
		if team == "" {
			team = t
		}
	}
	if team == "" {
		if cb.Shared {
			log.Warn().Msg("Ignoring a Slack message in a shared channel that does not say which workspace its author is from")
			return nil
		}
		team = cb.TeamID
	}
	in := chat.Inbound{
		// The message's own id rather than the event's: editing a message that mentions the bot is a new event.
		EventID:   m.Channel + ":" + m.TS,
		Actor:     chat.Actor{Provider: chat.ProviderSlack, WorkspaceID: team, UserID: m.User},
		Direct:    direct,
		External:  cb.Shared && !direct,
		MessageID: m.TS,
		Text:      plain(m.Text, bots),
		ThreadKey: m.TS,
	}
	if m.ThreadTS != "" && m.ThreadTS != m.TS {
		// A reply in Slack is a reply to the message that began the thread.
		in.ThreadKey, in.ReplyTo = m.ThreadTS, m.ThreadTS
	}
	in.Target = chat.Target{ChannelID: m.Channel, ThreadID: in.ThreadKey}
	for _, a := range m.Attachments {
		if words := plain(a.Text, nil); (a.Shared || a.Unfurl) && words != "" {
			in.Quoted = &chat.Quote{MessageID: a.TS.String(), Actor: chat.Actor{Provider: chat.ProviderSlack, UserID: a.AuthorID, Name: a.AuthorName}, Text: words, Passed: len(a.Files) > 0}
			if a.BotID != "" {
				in.Quoted.Actor.UserID = ""
			}
			break
		}
	}
	return l.h.Message(ctx, in)
}

// channel tells a watcher that the bot was added to a channel or removed from it, or that sharing a private channel gave it a new id. The channel's name is not in the event.
func (l *listener) channel(ctx context.Context, cb callback, kind string) {
	w, ok := l.h.(chat.ChannelWatcher)
	if !ok {
		return
	}
	var e struct {
		User    string `json:"user"`
		Channel string `json:"channel"`
		Old     string `json:"old_channel_id"`
		New     string `json:"new_channel_id"`
	}
	if json.Unmarshal(cb.Event, &e) != nil {
		return
	}
	change := chat.ChannelChange{WorkspaceID: cb.TeamID, Channel: chat.Channel{ID: e.Channel}}
	switch kind {
	case "member_joined_channel":
		if !slices.Contains(l.bots(cb), e.User) {
			return
		}
	case "channel_id_changed":
		change.Channel.ID, change.Was = e.New, e.Old
	default:
		change.Gone = true
	}
	if change.Channel.ID != "" {
		w.ChannelChanged(ctx, change)
	}
}

var marked = regexp.MustCompile(`<([^<>]*)>`)

// plain writes a message as its author sees it, without the mention of the bot. Slack sends links and mentions as <...>, and escapes the characters that would read as one.
func plain(s string, bots []string) string {
	s = marked.ReplaceAllStringFunc(s, func(m string) string {
		target, label, labelled := strings.Cut(m[1:len(m)-1], "|")
		switch {
		case strings.HasPrefix(target, "@"):
			if slices.Contains(bots, target[1:]) {
				return ""
			}
			if labelled && label != "" {
				return "@" + strings.TrimPrefix(label, "@")
			}
			return target
		case strings.HasPrefix(target, "#"):
			if labelled && label != "" {
				return "#" + label
			}
			return target
		case strings.HasPrefix(target, "!"):
			if labelled && label != "" {
				return label
			}
			return "@" + target[1:]
		case labelled && label != "" && label != target && "http://"+label != target && "https://"+label != target && "mailto:"+label != target:
			return label + " (" + target + ")"
		case labelled && label != "":
			return label
		}
		return target
	})
	return strings.TrimSpace(strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&").Replace(s))
}

// command answers /marmot, with a reply only the person sees.
func (l *listener) command(ctx context.Context, raw json.RawMessage) map[string]any {
	var in struct {
		Text      string `json:"text"`
		UserID    string `json:"user_id"`
		UserName  string `json:"user_name"`
		TeamID    string `json:"team_id"`
		Team      string `json:"team_domain"`
		ChannelID string `json:"channel_id"`
		TriggerID string `json:"trigger_id"`
	}
	if json.Unmarshal(raw, &in) != nil || in.UserID == "" {
		return nil
	}
	cmd := chat.Command{
		EventID: in.TriggerID,
		Actor:   chat.Actor{Provider: chat.ProviderSlack, WorkspaceID: in.TeamID, WorkspaceName: in.Team, UserID: in.UserID, Name: in.UserName},
		Target:  chat.Target{ChannelID: in.ChannelID},
		Direct:  directID(in.ChannelID),
		Name:    chat.CommandHelp,
	}
	if words := strings.Fields(in.Text); len(words) > 0 {
		switch name := strings.ToLower(words[0]); name {
		case chat.CommandLink:
			// A code copied with a space in it is still one code.
			cmd.Name, cmd.Arg = name, strings.Join(words[1:], "")
		case chat.CommandUnlink, chat.CommandNew:
			cmd.Name, cmd.Arg = name, strings.Join(words[1:], " ")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, answerTimeout)
	defer cancel()
	out := l.h.Command(ctx, cmd)
	if out.Empty() {
		return nil
	}
	body, err := response(out)
	if err != nil {
		log.Warn().Err(err).Msg("The answer to a Slack command cannot be shown")
		return nil
	}
	body["response_type"] = "ephemeral"
	return body
}

// response renders an answer to a press or a command. A card too large for Slack becomes text.
func response(out chat.Outgoing) (map[string]any, error) {
	err := chat.Fit(limits, out)
	if err != nil && out.Card != nil && out.Text == "" {
		out.Text, out.Card = chat.Plain(out.Card, maxText), nil
		if parts, _ := limits.SplitText(out.Text, out.LinkBase, 1); len(parts) > 0 {
			out.Text = parts[0]
		}
		err = chat.Fit(limits, out)
	}
	if err != nil {
		return nil, err
	}
	return render(out), nil
}

// press handles a button. A link button's press is reported too, and nothing is done about it.
func (l *listener) press(ctx context.Context, raw json.RawMessage) {
	var p struct {
		Type string `json:"type"`
		User struct {
			ID       string `json:"id"`
			Username string `json:"username"`
			Name     string `json:"name"`
			TeamID   string `json:"team_id"`
		} `json:"user"`
		Team struct {
			ID     string `json:"id"`
			Domain string `json:"domain"`
		} `json:"team"`
		Container struct {
			ChannelID string `json:"channel_id"`
			MessageTS string `json:"message_ts"`
			ThreadTS  string `json:"thread_ts"`
			Ephemeral bool   `json:"is_ephemeral"`
		} `json:"container"`
		Actions []struct {
			ActionID string `json:"action_id"`
			ActionTS string `json:"action_ts"`
		} `json:"actions"`
		ResponseURL string `json:"response_url"`
	}
	if json.Unmarshal(raw, &p) != nil || p.Type != "block_actions" || p.User.ID == "" {
		return
	}
	button, at := "", ""
	for _, a := range p.Actions {
		if id, ok := chat.ButtonID(a.ActionID); ok {
			button, at = id, a.ActionTS
			break
		}
	}
	if button == "" {
		return
	}
	actor := chat.Actor{Provider: chat.ProviderSlack, WorkspaceID: p.User.TeamID, UserID: p.User.ID, Name: p.User.Name}
	if actor.Name == "" {
		actor.Name = p.User.Username
	}
	if actor.WorkspaceID == "" {
		actor.WorkspaceID = p.Team.ID
	}
	if actor.WorkspaceID == p.Team.ID {
		actor.WorkspaceName = p.Team.Domain
	}
	on := chat.Ref{ChannelID: p.Container.ChannelID, MessageID: p.Container.MessageTS}
	pressCtx, cancel := context.WithTimeout(ctx, chat.PressTimeout)
	defer cancel()
	res := l.h.Press(pressCtx, chat.Press{EventID: strings.Join([]string{on.MessageID, p.User.ID, at}, ":"), Actor: actor, ButtonID: button, On: on, Direct: directID(on.ChannelID)})

	ctx, stop := context.WithTimeout(ctx, respondWithin)
	defer stop()
	if res.Update != nil {
		body, err := response(*res.Update)
		if err == nil {
			body["replace_original"] = true
			err = l.client.respond(ctx, p.ResponseURL, body)
		}
		if err != nil && !p.Container.Ephemeral && p.Team.ID == l.creds.WorkspaceID {
			// Buttons that no longer do anything should not stay, so the message is edited the other way.
			err = chat.Retry(ctx, respondWithin, func(ctx context.Context) error { return l.client.Edit(ctx, l.creds, on, *res.Update) })
		}
		if err != nil {
			log.Warn().Err(err).Msg("Updating a Slack message after a press failed")
		}
	}
	if strings.TrimSpace(res.Reply) == "" {
		return
	}
	lines := strings.Split(res.Reply, "\n")
	for i := range lines {
		lines[i] = chat.Escape(lines[i])
	}
	body, err := response(chat.Outgoing{Text: strings.Join(lines, "\n")})
	if err == nil {
		body["response_type"] = "ephemeral"
		body["replace_original"] = false
		if p.Container.ThreadTS != "" {
			body["thread_ts"] = p.Container.ThreadTS
		}
		err = l.client.respond(ctx, p.ResponseURL, body)
	}
	if err != nil {
		log.Warn().Err(err).Msg("Answering a Slack button failed")
	}
}

// respond posts to a payload's response_url, which needs no token, once it is known to be Slack's. The address lets anyone who has it post, so it stays out of errors.
func (c *Client) respond(ctx context.Context, address string, body map[string]any) error {
	u, err := url.Parse(address)
	if err != nil || u.User != nil || !slices.Contains(c.ResponseOrigins, u.Scheme+"://"+u.Host) {
		return errors.New("the payload's response address is not Slack's")
	}
	data, err := json.Marshal(body)
	if err != nil {
		return errors.New("encoding the answer failed")
	}
	return chat.Retry(ctx, respondWithin, func(ctx context.Context) error {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, address, bytes.NewReader(data))
		if err != nil {
			return errors.New("building the request failed")
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		status, _, err := chat.Do(ctx, c.HTTP, req)
		if err != nil {
			return err
		}
		if status >= 300 {
			return fmt.Errorf("answering a press: %w", &chat.APIError{Provider: "Slack", Status: status})
		}
		return nil
	})
}
