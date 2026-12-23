package discord

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

// messageTries is how often a message is offered to a handler that cannot record it, waiting twice as long each time: about two minutes in all. Discord does not deliver a message again within a connection, so this stands in for it.
const messageTries = 8

// guildState is what the bot was told of one server.
type guildState struct {
	// role is the bot's own role, which people pick from the list as easily as the bot.
	role string
	// channels are the names of the channels that can be posted to, and threads the channel each open thread is in.
	channels map[string]string
	threads  map[string]string
}

// server takes what happens to servers and their channels.
func (l *listener) server(ctx context.Context, p payload) error {
	switch p.T {
	case "GUILD_CREATE":
		var g struct {
			ID       string    `json:"id"`
			Channels []channel `json:"channels"`
			Threads  []channel `json:"threads"`
			Roles    []role    `json:"roles"`
		}
		if json.Unmarshal(p.D, &g) != nil {
			return nil
		}
		s := &guildState{channels: map[string]string{}, threads: map[string]string{}}
		for _, ch := range g.Channels {
			if ch.postable() {
				s.channels[ch.ID] = ch.Name
			}
		}
		for _, t := range g.Threads {
			s.threads[t.ID] = t.ParentID
		}
		for _, r := range g.Roles {
			if l.botID != "" && r.Tags.BotID == l.botID {
				s.role = r.ID
			}
		}
		l.guilds[g.ID] = s
		if !l.awaited[g.ID] {
			return nil // joined just now, or back from an outage
		}
		delete(l.awaited, g.ID)
		var places []place
		for _, ch := range append(g.Channels, g.Threads...) {
			if ch.postable() || isThread(ch.Type) {
				places = append(places, place{id: ch.ID, parent: s.threads[ch.ID], last: ch.LastID})
			}
		}
		return l.later(ctx, func(ctx context.Context) { l.catchUp(ctx, g.ID, s.role, places) })
	case "GUILD_DELETE":
		var g struct {
			ID          string `json:"id"`
			Unavailable bool   `json:"unavailable"`
		}
		if json.Unmarshal(p.D, &g) != nil {
			return nil
		}
		s := l.guilds[g.ID]
		if s == nil || g.Unavailable {
			return nil // an outage: the server comes back by itself
		}
		for id, name := range s.channels {
			if err := l.changed(ctx, chat.ChannelChange{WorkspaceID: g.ID, Channel: chat.Channel{ID: id, Name: name}, Gone: true}); err != nil {
				return err
			}
		}
		delete(l.guilds, g.ID)
	case "CHANNEL_CREATE", "CHANNEL_UPDATE", "CHANNEL_DELETE":
		var ch channel
		if json.Unmarshal(p.D, &ch) != nil || !ch.postable() {
			return nil
		}
		gone := p.T == "CHANNEL_DELETE"
		s := l.guilds[ch.GuildID]
		if s != nil && !gone && s.channels[ch.ID] == ch.Name {
			return nil // something else about it changed
		}
		if err := l.changed(ctx, chat.ChannelChange{WorkspaceID: ch.GuildID, Channel: chat.Channel{ID: ch.ID, Name: ch.Name}, Gone: gone}); err != nil {
			return err
		}
		if s != nil && gone {
			delete(s.channels, ch.ID)
		} else if s != nil {
			s.channels[ch.ID] = ch.Name
		}
	case "THREAD_CREATE", "THREAD_DELETE":
		var t channel
		if json.Unmarshal(p.D, &t) != nil {
			return nil
		}
		if s := l.guilds[t.GuildID]; s != nil && p.T == "THREAD_DELETE" {
			delete(s.threads, t.ID)
		} else if s != nil {
			s.threads[t.ID] = t.ParentID
		}
	}
	return nil
}

func (l *listener) changed(ctx context.Context, change chat.ChannelChange) error {
	w, ok := l.h.(chat.ChannelWatcher)
	if !ok {
		return nil
	}
	return l.later(ctx, func(ctx context.Context) { w.ChannelChanged(ctx, change) })
}

// Message types that a person writes. Everything else is Discord saying that something happened.
const (
	messageDefault = 0
	messageReply   = 19
)

const referenceForward = 1

type message struct {
	ID          string   `json:"id"`
	ChannelID   string   `json:"channel_id"`
	ChannelType *int     `json:"channel_type"`
	GuildID     string   `json:"guild_id"`
	WebhookID   string   `json:"webhook_id"`
	Type        int      `json:"type"`
	Author      user     `json:"author"`
	Content     string   `json:"content"`
	Mentions    []user   `json:"mentions"`
	Roles       []string `json:"mention_roles"`
	Reference   *struct {
		Type      int    `json:"type"`
		MessageID string `json:"message_id"`
	} `json:"message_reference"`
	Referenced *struct {
		ID        string `json:"id"`
		WebhookID string `json:"webhook_id"`
		Author    user   `json:"author"`
		Content   string `json:"content"`
	} `json:"referenced_message"`
	Snapshots []struct {
		Message struct {
			Content string `json:"content"`
		} `json:"message"`
	} `json:"message_snapshots"`
}

// message queues what a person wrote to the bot, and drops the rest.
func (l *listener) message(ctx context.Context, data []byte) error {
	var m message
	if json.Unmarshal(data, &m) != nil {
		return nil
	}
	guild := l.guilds[m.GuildID]
	roleID := ""
	if guild != nil {
		roleID = guild.role
	}
	if !l.forBot(m, roleID) {
		return nil
	}
	in := l.inbound(m, roleID)
	parent, known := "", m.GuildID == "" || m.ChannelType != nil && !isThread(*m.ChannelType)
	if !known && guild != nil {
		if _, isChannel := guild.channels[m.ChannelID]; isChannel {
			known = true
		} else {
			parent, known = guild.threads[m.ChannelID]
		}
	}
	return l.later(ctx, func(ctx context.Context) {
		l.deliver(ctx, m.ID, func() error {
			if !known {
				var err error
				if parent, err = l.parent(ctx, m.ChannelID); err != nil {
					return err
				}
			}
			return l.h.Message(ctx, inThread(in, parent))
		})
	})
}

// forBot reports whether a person wrote a message to the bot. No bot is answered, this one included: two that answer each other would never stop.
func (l *listener) forBot(m message, roleID string) bool {
	if m.Type != messageDefault && m.Type != messageReply {
		return false
	}
	if m.Author.ID == "" || m.Author.ID == l.botID || m.Author.Bot || m.Author.System || m.WebhookID != "" {
		return false
	}
	return m.GuildID == "" || l.addressed(m, roleID)
}

// deliver offers a message until the handler has it.
func (l *listener) deliver(ctx context.Context, id string, f func() error) {
	for try := range messageTries {
		err := f()
		if err == nil {
			l.reached(ctx, number(id))
			return
		}
		if ctx.Err() != nil {
			return
		}
		if try == messageTries-1 {
			log.Error().Err(err).Str("message", id).Msg("A Discord message could not be recorded and is dropped")
			return
		}
		wait := time.Second << try
		if after, limited := chat.RateLimited(err); limited {
			wait = max(wait, after)
		}
		if l.c.sleep(ctx, wait) != nil {
			return
		}
	}
}

// parent asks which channel a thread is in. It is empty for a channel that is no thread.
func (l *listener) parent(ctx context.Context, id string) (string, error) {
	if p, ok := l.parents[id]; ok {
		return p, nil
	}
	if !snowflakePattern.MatchString(id) {
		return "", nil
	}
	var ch channel
	if err := l.c.call(ctx, http.MethodGet, "/channels/"+id, l.creds.BotToken, nil, &ch); err != nil {
		var r *refusal
		if errors.As(err, &r) && r.api.Status < http.StatusInternalServerError {
			return "", nil // the bot may not look, so the message counts as one in a channel nobody connected
		}
		return "", err
	}
	p := ""
	if isThread(ch.Type) {
		p = ch.ParentID
	}
	l.parents[id] = p
	return p, nil
}

// addressed reports whether a message in a server is for the bot. A mention of everyone is not.
func (l *listener) addressed(m message, roleID string) bool {
	return slices.ContainsFunc(m.Mentions, func(u user) bool { return u.ID == l.botID }) ||
		roleID != "" && slices.Contains(m.Roles, roleID) ||
		m.Type == messageReply && m.Referenced != nil && m.Referenced.Author.ID == l.botID
}

func (l *listener) inbound(m message, roleID string) chat.Inbound {
	in := chat.Inbound{
		EventID:   m.ID,
		Actor:     chat.Actor{Provider: chat.ProviderDiscord, WorkspaceID: m.GuildID, UserID: m.Author.ID, Name: m.Author.name()},
		Target:    chat.Target{ChannelID: m.ChannelID},
		Direct:    m.GuildID == "",
		MessageID: m.ID,
		Text:      l.text(m, roleID),
	}
	if !in.Direct {
		in.Target.ReplyTo = m.ID
	}
	switch ref := m.Reference; {
	case ref == nil:
	case ref.Type == referenceForward:
		// Discord does not say who wrote a forwarded message.
		for _, s := range m.Snapshots {
			if t := strings.TrimSpace(s.Message.Content); t != "" {
				in.Quoted = &chat.Quote{Actor: chat.Actor{Provider: chat.ProviderDiscord}, Text: t}
				break
			}
		}
	case m.Type == messageReply:
		in.ReplyTo = ref.MessageID
		q := m.Referenced
		if q == nil || q.Author.ID == l.botID || q.Author.ID == m.Author.ID || strings.TrimSpace(q.Content) == "" {
			break
		}
		in.Quoted = &chat.Quote{MessageID: q.ID, Actor: chat.Actor{Provider: chat.ProviderDiscord, WorkspaceID: m.GuildID, Name: q.Author.name()}, Text: strings.TrimSpace(q.Content)}
		if !q.Author.Bot && q.WebhookID == "" {
			in.Quoted.Actor.UserID = q.Author.ID
		}
	}
	return in
}

// text is what was written, without the mention of the bot and with anyone else's by their username, which holds no spaces or marks.
func (l *listener) text(m message, roleID string) string {
	var pairs []string
	if l.botID != "" {
		pairs = append(pairs, "<@"+l.botID+">", "", "<@!"+l.botID+">", "")
	}
	if roleID != "" {
		pairs = append(pairs, "<@&"+roleID+">", "")
	}
	for _, u := range m.Mentions {
		if u.ID != l.botID && u.Username != "" {
			pairs = append(pairs, "<@"+u.ID+">", "@"+u.Username, "<@!"+u.ID+">", "@"+u.Username)
		}
	}
	return strings.TrimSpace(strings.NewReplacer(pairs...).Replace(m.Content))
}

// inThread places a message in the channel its thread is in.
func inThread(in chat.Inbound, parent string) chat.Inbound {
	if parent == "" {
		return in
	}
	thread := in.Target.ChannelID
	in.ThreadKey = thread
	in.Target = chat.Target{ChannelID: parent, ThreadID: thread, ReplyTo: messageID(thread, in.Target.ReplyTo)}
	in.MessageID = messageID(thread, in.MessageID)
	in.ReplyTo = messageID(thread, in.ReplyTo)
	if in.Quoted != nil {
		q := *in.Quoted
		q.MessageID = messageID(thread, q.MessageID)
		in.Quoted = &q
	}
	return in
}
