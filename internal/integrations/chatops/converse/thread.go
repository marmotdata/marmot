package converse

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

const (
	// maxThreadMessages, maxThreadMessage and maxThreadText bound what of a thread the model is given, in messages and in characters of one and of all.
	maxThreadMessages = 40
	maxThreadMessage  = 1500
	maxThreadText     = 8000
	// threadWait bounds reading a thread with its names, and threadPatience how much of it goes to waiting for a rate limit.
	threadWait     = 10 * time.Second
	threadPatience = 5 * time.Second
	// nameFor is how long the name of someone who wrote in a thread is remembered, in memory alone.
	nameFor = 10 * time.Minute
	// namesAtOnce is how many names are looked up side by side.
	namesAtOnce = 8
)

// inThread is the thread a message was written in, as material for its answer. It is read when somebody mentions the bot there and at no other time. note is what to tell them when it could not be read.
func (t *turn) inThread(ctx context.Context, in chat.Inbound) (out *assistant.Thread, note string) {
	if in.Direct {
		return nil, ""
	}
	reader, ok := t.platform.(chat.ThreadReader)
	if !ok {
		// Elsewhere there is only the message replied to, when the platform sends it along
		q := in.Quoted
		if q == nil || in.ReplyTo == "" || q.MessageID != in.ReplyTo || q.Text == "" {
			return nil, ""
		}
		m := chat.ThreadMessage{ID: q.MessageID, Actor: q.Actor, Bot: q.Actor.UserID == "", Own: q.Actor.UserID != "" && q.Actor.UserID == t.creds.BotUserID, Text: q.Text}
		if m.Own {
			return nil, ""
		}
		return t.material(ctx, nil, []chat.ThreadMessage{m}, in.Actor, false), ""
	}
	if in.ThreadKey == "" || in.ThreadKey == in.MessageID {
		// Their message begins the thread, so there is nothing before it, and a later one reads on from here
		return &assistant.Thread{Until: in.MessageID}, ""
	}
	ctx, cancel := context.WithTimeout(ctx, threadWait)
	defer cancel()
	after := ""
	var err error
	if t.thread.conversationID != "" {
		after, err = t.s.deps.Assistant.ThreadReadUntil(ctx, t.user.ID, t.thread.conversationID)
	}
	var list []chat.ThreadMessage
	if err == nil {
		err = chat.Retry(ctx, threadPatience, func(ctx context.Context) (err error) {
			list, err = reader.Thread(ctx, t.creds, chat.Target{ChannelID: in.Target.ChannelID, ThreadID: in.ThreadKey}, after, in.MessageID)
			return err
		})
	}
	if err == nil {
		list, err = t.othersOf(ctx, in.Target.ChannelID, list)
	}
	if err != nil {
		log.Warn().Err(chatops.Clean(t.creds, err)).Str("connection_id", t.at.connectionID).Msg("A thread in chat could not be read, so it was answered without")
		return &assistant.Thread{Failed: true}, unread(err)
	}
	out = t.material(ctx, reader, list, in.Actor, after != "")
	out.Until = in.MessageID
	return out, ""
}

func unread(err error) string {
	const without = "I could not read the thread you mentioned me in, so I am answering without it"
	var lacks *chat.PermissionError
	switch _, limited := chat.RateLimited(err); {
	case errors.As(err, &lacks):
		return without + ": " + lacks.Fix + "."
	case errors.Is(err, chat.ErrLongThread):
		return without + ": it has too many messages."
	case limited:
		return without + ": the platform asks me to wait before I read more. Mention me again in a minute."
	}
	return without + "."
}

// othersOf leaves out the bot's own messages. An answer was written with the access of whoever asked for it, and only the report of an agent is for everyone in the channel.
func (t *turn) othersOf(ctx context.Context, channelID string, list []chat.ThreadMessage) ([]chat.ThreadMessage, error) {
	var own []string
	for _, m := range list {
		if m.Own {
			own = append(own, m.ID)
		}
	}
	if len(own) == 0 {
		return list, nil
	}
	reports, err := t.s.store.reports(ctx, t.at.connectionID, channelID, own)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(list, func(m chat.ThreadMessage) bool { return m.Own && !slices.Contains(reports, m.ID) }), nil
}

// material picks what of a thread the model is given: the first message, which says what it is about, and the newest there is room for. A message that may hold a secret is left out, and the text says so where it stood.
func (t *turn) material(ctx context.Context, reader chat.ThreadReader, list []chat.ThreadMessage, asker chat.Actor, since bool) *assistant.Thread {
	out := &assistant.Thread{Since: since}
	list = slices.Clone(list)
	for i := range list {
		// Before anything else, since this is what makes every line break a newline and shows a secret split by what nobody sees
		list[i].Text = llm.Scrub(list[i].Text)
	}
	secret := func(m chat.ThreadMessage) bool {
		return llm.CheckNoSecrets(m.Text) != nil || llm.CheckNoSecrets(m.Actor.Name) != nil
	}
	keep := map[int]bool{}
	room := maxThreadText
	take := func(i int) bool {
		text := chat.Truncate(list[i].Text, maxThreadMessage)
		n := len([]rune(text)) + 2*strings.Count(text, "\n")
		if len(keep) == maxThreadMessages || n > room {
			return false
		}
		room -= n
		keep[i] = true
		return true
	}
	if !since && len(list) > 0 {
		take(0)
	}
	for i := len(list) - 1; i >= 0 && !keep[i]; i-- {
		if !take(i) {
			break
		}
	}
	var writers []chat.Actor
	for i, m := range list {
		if keep[i] && !secret(m) && !m.Bot && !m.Own && !slices.ContainsFunc(writers, func(a chat.Actor) bool { return a.UserID == m.Actor.UserID }) {
			writers = append(writers, m.Actor)
		}
	}
	names := t.names(ctx, reader, writers)
	mentioned := func(text string) string {
		return mention.ReplaceAllStringFunc(text, func(s string) string {
			if s[1:] == t.creds.BotUserID {
				return "@Marmot"
			}
			if name := names[s[1:]]; name != "" {
				return "@" + name
			}
			return s
		})
	}
	var lines []string
	for i, m := range list {
		if !keep[i] {
			if out.LeftOut++; i+1 == len(list) || keep[i+1] {
				lines = append(lines, fmt.Sprintf("(left out here for want of room: %d)", out.LeftOut))
			}
			continue
		}
		if secret(m) {
			out.Secrets++
			lines = append(lines, "(a message left out because it may hold a secret)")
			continue
		}
		out.Read++
		who := names[m.Actor.UserID]
		switch {
		case m.Own:
			who = "Marmot, reporting"
		case m.Bot:
			if who = label(m.Actor.Name); who == "" {
				who = "a bot"
			}
		case m.Actor.UserID == asker.UserID && m.Actor.WorkspaceID == asker.WorkspaceID:
			who += " (who asks you now)"
		}
		text := "(no text)"
		if m.Text != "" {
			// Set in, so that no message can pass its own lines off as someone else's
			text = strings.ReplaceAll(mentioned(chat.Truncate(m.Text, maxThreadMessage)), "\n", "\n  ")
		}
		if !m.At.IsZero() {
			who = m.At.UTC().Format("2006-01-02 15:04") + " " + who
		}
		lines = append(lines, who+": "+text)
	}
	out.Text = strings.Join(lines, "\n")
	return out
}

var mention = regexp.MustCompile(`@\w+`)

// label is a name on one line, without what sets the asker's own apart. One with Marmot in it is no name, since that is what its own reports go by.
func label(name string) string {
	name = llm.Scrub(name)
	if strings.Contains(strings.ToLower(name), "marmot") {
		return ""
	}
	return chat.Truncate(strings.Join(strings.Fields(strings.NewReplacer("(", "", ")", "", ":", "").Replace(name)), " "), 40)
}

// names is what the people who wrote in a thread are called: as the platform shows them, else as Marmot knows them, else by number.
func (t *turn) names(ctx context.Context, reader chat.ThreadReader, writers []chat.Actor) map[string]string {
	found := make([]string, len(writers))
	var wg sync.WaitGroup
	slots := make(chan struct{}, namesAtOnce)
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	for i, a := range writers {
		if found[i] = label(a.Name); found[i] != "" || a.UserID == "" || reader == nil {
			continue
		}
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			found[i] = t.s.names.of(t.at.connectionID+" "+a.UserID, t.s.now(), func() (string, error) {
				if ctx.Err() != nil {
					return "", ctx.Err()
				}
				name, err := reader.PersonName(ctx, t.creds, a.UserID)
				var lacks *chat.PermissionError
				if _, limited := chat.RateLimited(err); limited || errors.As(err, &lacks) {
					// The others would fail the same way
					stop()
				}
				return label(name), err
			})
		})
	}
	wg.Wait()
	out, n := map[string]string{}, 0
	for i, a := range writers {
		if found[i] == "" && a.UserID != "" {
			if u, _, err := t.s.deps.Bots.LinkedUser(t.s.base, a); err == nil {
				if found[i] = label(u.Name); found[i] == "" {
					found[i] = label(u.Username)
				}
			}
		}
		if found[i] == "" {
			n++
			found[i] = fmt.Sprintf("Person %d", n)
		}
		out[a.UserID] = found[i]
	}
	return out
}

// names remembers for a short time what people are called, so that a thread asked about twice does not look everyone up twice.
type names struct {
	mu    sync.Mutex
	known map[string]knownName
}

type knownName struct {
	name  string
	until time.Time
}

func (n *names) of(key string, now time.Time, look func() (string, error)) string {
	n.mu.Lock()
	for k, v := range n.known {
		if !now.Before(v.until) {
			delete(n.known, k)
		}
	}
	v, ok := n.known[key]
	n.mu.Unlock()
	if ok {
		return v.name
	}
	name, err := look()
	if err != nil || name == "" {
		return ""
	}
	n.mu.Lock()
	n.known[key] = knownName{name: name, until: now.Add(nameFor)}
	n.mu.Unlock()
	return name
}
