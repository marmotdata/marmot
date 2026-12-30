package discord

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// Interaction types, and the first answers to them.
const (
	interactionCommand = 2
	interactionButton  = 3

	// deferReply shows that an answer is coming, and deferUpdate leaves the message as it is until it is edited.
	deferReply  = 5
	deferUpdate = 6
)

const (
	// ackTimeout is how long the first answer may take: Discord drops an interaction that has none after three seconds.
	ackTimeout = 2800 * time.Millisecond
	// ackTry leaves room for a second try when the first gets no answer.
	ackTry = 1300 * time.Millisecond
	// replyTimeout is how long showing the result may take. Discord takes it for fifteen minutes.
	replyTimeout = 20 * time.Second
)

type option struct {
	Name    string          `json:"name"`
	Value   json.RawMessage `json:"value"`
	Options []option        `json:"options"`
}

type interaction struct {
	ID            string   `json:"id"`
	ApplicationID string   `json:"application_id"`
	Type          int      `json:"type"`
	Token         string   `json:"token"`
	GuildID       string   `json:"guild_id"`
	ChannelID     string   `json:"channel_id"`
	Channel       *channel `json:"channel"`
	Member        *struct {
		User user `json:"user"`
	} `json:"member"`
	User    *user `json:"user"`
	Message *struct {
		ID string `json:"id"`
	} `json:"message"`
	Data struct {
		Name     string   `json:"name"`
		CustomID string   `json:"custom_id"`
		Options  []option `json:"options"`
	} `json:"data"`
}

func (in interaction) actor() chat.Actor {
	var u user
	switch {
	case in.Member != nil:
		u = in.Member.User
	case in.User != nil:
		u = *in.User
	}
	return chat.Actor{Provider: chat.ProviderDiscord, WorkspaceID: in.GuildID, UserID: u.ID, Name: u.name()}
}

func (in interaction) direct() bool { return in.GuildID == "" }

// place is the channel and, inside a thread, the thread.
func (in interaction) place() (channelID, thread string) {
	if in.Channel != nil && isThread(in.Channel.Type) && in.Channel.ParentID != "" {
		return in.Channel.ParentID, in.ChannelID
	}
	return in.ChannelID, ""
}

// interaction acknowledges a command or a button at once, whatever is waiting, and then has it answered: a command in its turn, a button straight away.
func (l *listener) interaction(ctx context.Context, data []byte) error {
	var in interaction
	if json.Unmarshal(data, &in) != nil || in.actor().UserID == "" {
		return nil
	}
	switch in.Type {
	case interactionCommand:
		cmd, ok := in.command()
		if !ok {
			return nil
		}
		acked := make(chan error, 1)
		l.wg.Go(func() {
			acked <- fault.Try(nil, "Acknowledging a Discord command failed", func() error { return l.ack(in, deferReply) })
		})
		return l.later(ctx, func(ctx context.Context) {
			err := <-acked
			if err != nil && !hasCode(err, codeAlreadyAnswered) {
				log.Warn().Err(err).Msg("A Discord command could not be acknowledged and is not run")
				return
			}
			cctx, cancel := context.WithTimeout(ctx, chat.PressTimeout)
			defer cancel()
			out := l.h.Command(cctx, cmd)
			l.beside(func() { l.answer(in, out, err != nil) })
		})
	case interactionButton:
		id, ok := chat.ButtonID(in.Data.CustomID)
		if !ok || in.Message == nil {
			return nil
		}
		l.beside(func() { l.press(in, id) })
	}
	return nil
}

func (in interaction) command() (chat.Command, bool) {
	if in.Data.Name != "marmot" || len(in.Data.Options) == 0 {
		return chat.Command{}, false
	}
	sub := in.Data.Options[0]
	channelID, thread := in.place()
	cmd := chat.Command{EventID: in.ID, Actor: in.actor(), Target: chat.Target{ChannelID: channelID, ThreadID: thread}, Direct: in.direct(), ThreadKey: thread, Name: sub.Name}
	for _, o := range sub.Options {
		if o.Name == "code" {
			_ = json.Unmarshal(o.Value, &cmd.Arg) // a code that does not read is refused as a wrong one
		}
	}
	return cmd, true
}

// ack gives the first answer. When Discord has it from an earlier try the error has codeAlreadyAnswered.
func (l *listener) ack(in interaction, kind int) error {
	ctx, cancel := context.WithTimeout(context.Background(), ackTimeout)
	defer cancel()
	body := map[string]any{"type": kind}
	if kind == deferReply {
		body["data"] = map[string]any{"flags": flagEphemeral}
	}
	try := func(ctx context.Context) error {
		return l.c.call(ctx, http.MethodPost, "/interactions/"+url.PathEscape(in.ID)+"/"+url.PathEscape(in.Token)+"/callback", "", body, nil)
	}
	first, stop := context.WithTimeout(ctx, ackTry)
	err := try(first)
	stop()
	if errors.Is(err, chat.ErrUnreachable) || errors.Is(err, context.DeadlineExceeded) {
		if err = try(ctx); hasCode(err, codeAlreadyAnswered) {
			return nil // the first try arrived after all
		}
	}
	return err
}

func (in interaction) webhook() string {
	return "/webhooks/" + url.PathEscape(in.ApplicationID) + "/" + url.PathEscape(in.Token)
}

// reply makes a request that shows a result, waiting out a rate limit.
func (l *listener) reply(what string, f func(ctx context.Context) error) {
	ctx, cancel := context.WithTimeout(context.Background(), replyTimeout)
	defer cancel()
	if err := chat.Retry(ctx, replyTimeout/2, f); err != nil {
		log.Warn().Err(err).Msg(what)
	}
}

// answer fills in the answer to a command. again is set when an earlier delivery was acknowledged, whose answer may be there already.
func (l *listener) answer(in interaction, out chat.Outgoing, again bool) {
	original := in.webhook() + "/messages/@original"
	if out.Empty() {
		if !again {
			l.reply("Clearing a Discord command's answer failed", func(ctx context.Context) error {
				return l.c.call(ctx, http.MethodDelete, original, "", nil, nil)
			})
		}
		return
	}
	if err := chat.Fit(l.c.Limits(), out); err != nil {
		log.Warn().Err(err).Msg("The answer to a Discord command cannot be shown")
		out = chat.Outgoing{Text: "The answer does not fit in a message. Open Marmot to see it."}
	}
	l.reply("Answering a Discord command failed", func(ctx context.Context) error { return l.patch(ctx, original, out) })
}

func (l *listener) patch(ctx context.Context, path string, out chat.Outgoing) error {
	if err := chat.Fit(l.c.Limits(), out); err != nil {
		return err
	}
	return withAddresses(out, func(b messageBody) error { return l.c.call(ctx, http.MethodPatch, path, "", b, nil) })
}

// press has a button answered. Once it is acknowledged it is seen through even when listening ends, since the person was told that it was taken.
func (l *listener) press(in interaction, id string) {
	if err := l.ack(in, deferUpdate); err != nil && !hasCode(err, codeAlreadyAnswered) {
		log.Warn().Err(err).Msg("A Discord button could not be acknowledged and does nothing")
		return
	}
	channelID, thread := in.place()
	ctx, cancel := context.WithTimeout(context.Background(), chat.PressTimeout)
	defer cancel()
	res := l.h.Press(ctx, chat.Press{EventID: in.ID, Actor: in.actor(), ButtonID: id, On: chat.Ref{ChannelID: channelID, MessageID: messageID(thread, in.Message.ID)}, Direct: in.direct()})
	if res.Update != nil {
		l.reply("Updating a Discord message after a button failed", func(ctx context.Context) error {
			return l.patch(ctx, in.webhook()+"/messages/@original", *res.Update)
		})
	}
	if strings.TrimSpace(res.Reply) == "" {
		return
	}
	lines := strings.Split(res.Reply, "\n")
	for i := range lines {
		lines[i] = chat.Escape(lines[i])
	}
	text, _ := l.c.Limits().SplitText(strings.Join(lines, "\n"), "", 1)
	if len(text) == 0 {
		return
	}
	body := render(chat.Outgoing{Text: text[0]})
	body.Flags = flagEphemeral
	l.reply("Answering a Discord button failed", func(ctx context.Context) error {
		return l.c.call(ctx, http.MethodPost, in.webhook(), "", body, nil)
	})
}
