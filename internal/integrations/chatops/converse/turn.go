package converse

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chat"
	"github.com/marmotdata/marmot/internal/integrations/chat/stream"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
)

// turn is one answer being written. It is the assistant's Sink.
type turn struct {
	s        *Service
	at       place
	user     *user.User
	audience audience
	thread   *thread
	// first is set for the first answer of a conversation.
	first bool

	creds    *chat.Credentials
	platform chat.Platform
	linkBase string
	stop     context.CancelFunc

	mu  sync.Mutex
	out *stream.Stream
}

// run has ask answer, which is the one place a turn calls the assistant, and shows what comes of it.
func (t *turn) run(base context.Context, ask func(ctx context.Context, c assistant.Caller, sink assistant.Sink) error) {
	s := t.s
	saving := context.WithoutCancel(base)
	ended := s.now()
	defer func() { s.store.release(saving, t.thread, ended) }()
	select {
	case s.turns <- struct{}{}:
		defer func() { <-s.turns }()
	default:
		t.fail(base, "Marmot is answering many people right now. Try again in a minute.")
		return
	}
	ctx, stop := context.WithCancel(base)
	defer stop()
	t.stop = stop
	s.wg.Go(func() { t.hold(ctx) })

	var err error
	if t.creds, t.platform, err = s.deps.Bots.Credentials(ctx, t.at.connectionID); err != nil {
		log.Warn().Err(err).Str("connection_id", t.at.connectionID).Msg("A chat bot cannot be used, so nobody was answered")
		return
	}
	t.linkBase = s.deps.Bots.URL(ctx, t.at.connectionID, "")
	c, err := s.caller(ctx, t.user, t.at, t.audience)
	if err == nil {
		if t.thread.conversationID != "" {
			t.begin(ctx, t.thread.conversationID)
		}
		err = ask(ctx, c, t)
		ended = s.now()
	}
	if err != nil && base.Err() == nil {
		if text := refusal(err); text == tryLater {
			log.Error().Err(err).Str("connection_id", t.at.connectionID).Msg("Answering in chat failed")
		}
		if t.stream() == nil {
			t.fail(base, refusal(err))
			return
		}
		t.stream().Say(refusal(err))
	}
	t.finish(saving, base.Err() != nil)
}

// hold keeps the thread for as long as the turn runs, and ends the turn when it cannot.
func (t *turn) hold(ctx context.Context) {
	last := time.Now()
	for chat.Sleep(ctx, lockExtend) == nil {
		err := t.s.store.extend(ctx, t.thread, t.s.now())
		switch {
		case err == nil:
			last = time.Now()
		case errors.Is(err, errLockLost) || time.Since(last) > lockFor-lockExtend:
			if ctx.Err() == nil {
				log.Warn().Err(err).Msg("A turn in chat lost its conversation, so it stops")
			}
			t.stop()
			return
		}
	}
}

func (t *turn) fail(ctx context.Context, text string) {
	if err := t.s.send(ctx, t.at, text); err != nil && ctx.Err() == nil {
		log.Warn().Err(err).Str("connection_id", t.at.connectionID).Msg("Saying in chat why there is no answer failed")
	}
}

func (t *turn) stream() *stream.Stream {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.out
}

// begin posts the placeholder, once the conversation is known and with it the page that has the whole answer. A turn nobody would see is stopped.
func (t *turn) begin(ctx context.Context, conversationID string) {
	saving := context.WithoutCancel(ctx)
	record := func(what string, err error) {
		if err != nil {
			log.Warn().Err(err).Msg(what)
		}
	}
	out, err := stream.Start(ctx, stream.Config{
		Platform: t.platform, Creds: t.creds, To: t.at.target, Direct: t.at.direct, LinkBase: t.linkBase, MoreURL: t.conversationURL(conversationID),
		Posted: func(_ context.Context, ref chat.Ref, _ chat.Outgoing) {
			record("Recording an answer in chat failed", t.s.store.posted(saving, t.at.connectionID, ref, t.thread, t.s.now()))
		},
		Removed: func(_ context.Context, ref chat.Ref) {
			record("Forgetting a message in chat failed", t.s.store.removed(saving, t.at.connectionID, ref))
		},
	})
	if err != nil {
		if ctx.Err() == nil {
			log.Warn().Err(chatops.Clean(t.creds, err)).Str("connection_id", t.at.connectionID).Msg("An answer could not be posted in chat")
		}
		t.stop()
		return
	}
	t.mu.Lock()
	t.out = out
	t.mu.Unlock()
}

// conversationURL opens the conversation in Marmot, for the person it belongs to.
func (t *turn) conversationURL(id string) string {
	if t.linkBase == "" {
		return ""
	}
	return strings.TrimRight(t.linkBase, "/") + "/?ask=" + url.QueryEscape(id)
}

// Event implements assistant.Sink.
func (t *turn) Event(name string, data any) {
	if name == "conversation" {
		conv, ok := data.(*assistant.Conversation)
		if !ok {
			return
		}
		// Kept before anything is read, so that a conversation in a channel is known for one from the start
		if err := t.s.store.began(t.s.base, t.thread, conv.ID); err != nil {
			log.Warn().Err(err).Msg("A conversation in chat could not be recorded, so its turn stops")
			t.stop()
			return
		}
		t.thread.conversationID = conv.ID
		t.begin(t.s.base, conv.ID)
		return
	}
	out := t.stream()
	if out == nil {
		return
	}
	if name != "message" {
		out.Event(name, data)
		return
	}
	m, ok := data.(*assistant.Message)
	if !ok {
		return
	}
	switch m.Role {
	case "assistant", "notice":
		var body struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(m.Body, &body) == nil {
			out.Say(body.Text)
		}
	case "error":
		out.Say(wentWrong(m.Body))
	}
}

// finish shows the end of the answer. It does so after the turn's own time is over too.
func (t *turn) finish(ctx context.Context, stopped bool) {
	out := t.stream()
	if out == nil {
		return
	}
	wait := finishWait
	if stopped {
		wait = 5 * time.Second
		out.Say(interrupted)
	} else if t.first && !t.at.direct {
		out.Say(mentionAgain)
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	if err := out.Finish(ctx); err != nil {
		log.Warn().Err(chatops.Clean(t.creds, err)).Str("connection_id", t.at.connectionID).Msg("Part of an answer could not be shown in chat")
	}
	if err := t.s.store.finished(context.WithoutCancel(ctx), t.at.connectionID, out.Refs()); err != nil {
		log.Warn().Err(err).Msg("Recording a finished answer in chat failed")
	}
}
