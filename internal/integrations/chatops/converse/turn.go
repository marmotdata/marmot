package converse

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/fault"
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

	// caller is who the turn acts for, once known.
	caller assistant.Caller
	// quiet is set for a turn that decides on a change: its card says what became of it, and a message is posted only when there is more to say.
	quiet bool
	// mute is set when the answer could not be posted, and cut once it says that it was interrupted.
	mute, cut bool
	// bare is set where it is not known who reads the channel now, so that its messages keep nothing but how a change ended.
	bare bool

	mu  sync.Mutex
	out *stream.Stream
	// spoke is set once the answer has text of its own.
	spoke bool
	// results are the results and pages the answer shows, and changes what it asked for, in order.
	results []*assistant.Message
	changes []*assistant.Action
	// shows says which change a card on its way shows.
	shows map[*chat.Card]post
}

// run has ask answer, which is the one place a turn calls the assistant, and shows what comes of it.
func (t *turn) run(base context.Context, ask func(ctx context.Context, c assistant.Caller, sink assistant.Sink) error) {
	s := t.s
	saving := context.WithoutCancel(base)
	ended := s.now()
	defer func() { s.store.release(saving, t.thread, ended) }()
	defer fault.Caught(t.about(), "Answering in chat failed", func() { t.broke(saving) })
	if !s.turns.take(t.at.connectionID) {
		t.fail(base, "Marmot is answering many people right now. Try again in a minute.")
		return
	}
	defer s.turns.give(t.at.connectionID)
	ctx, stop := context.WithCancel(base)
	defer stop()
	t.stop = stop
	// Unguarded: hold ends the panics of the store, and stop only cancels a context
	s.wg.Go(func() { t.hold(ctx) })

	var err error
	if t.creds, t.platform, err = s.deps.Bots.Credentials(ctx, t.at.connectionID); err != nil {
		log.Warn().Err(err).Str("connection_id", t.at.connectionID).Msg("A chat bot cannot be used, so nobody was answered")
		return
	}
	t.linkBase = s.deps.Bots.URL(ctx, t.at.connectionID, "")
	c, err := s.caller(ctx, t.user, t.at, t.audience)
	if err == nil {
		t.caller = c
		if t.thread.conversationID != "" && !t.quiet {
			t.begin(ctx, t.thread.conversationID)
		}
		err = fault.Try(t.about(), "Answering in chat failed", func() error { return ask(ctx, c, t) })
		ended = s.now()
	}
	if t.mute && base.Err() == nil {
		t.fail(base, cannotPost)
		return
	}
	if err != nil && base.Err() == nil {
		if text := refusal(err); text == tryLater {
			log.Error().Err(err).Str("connection_id", t.at.connectionID).Msg("Answering in chat failed")
		}
		if t.stream() == nil {
			t.fail(base, refusal(err))
			return
		}
		t.say(refusal(err))
	}
	t.finish(saving, base.Err() != nil)
}

func (t *turn) about() fault.About { return fault.About{"connection_id": t.at.connectionID} }

// broke says that the turn went wrong, where its answer began or else as a reply.
func (t *turn) broke(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, finishWait)
	defer cancel()
	if out := t.stream(); out != nil {
		t.say(tryLater)
		if out.Finish(ctx) == nil {
			if err := t.s.store.finished(ctx, t.at.connectionID, out.Refs()); err != nil {
				log.Warn().Err(err).Msg("Recording a finished answer in chat failed")
			}
			return
		}
	}
	t.fail(ctx, tryLater)
}

// hold keeps the thread for as long as the turn runs, and ends the turn when it cannot.
func (t *turn) hold(ctx context.Context) {
	last := time.Now()
	for chat.Sleep(ctx, lockExtend) == nil {
		err := fault.Try(t.about(), "Keeping a chat thread for its answer failed", func() error { return t.s.store.extend(ctx, t.thread, t.s.now()) })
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
	if err := t.s.send(ctx, t.at, chat.Outgoing{Text: text}); err != nil && ctx.Err() == nil {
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
	t.mu.Lock()
	t.shows = map[*chat.Card]post{}
	t.mu.Unlock()
	record := func(what string, err error) {
		if err != nil {
			log.Warn().Err(err).Msg(what)
		}
	}
	out, err := stream.Start(ctx, stream.Config{
		Platform: t.platform, Creds: t.creds, To: t.at.target, Direct: t.at.direct, LinkBase: t.linkBase, MoreURL: t.conversationURL(conversationID),
		Posted: func(_ context.Context, ref chat.Ref, out chat.Outgoing) {
			record("Recording an answer in chat failed", t.s.store.posted(saving, t.at.connectionID, ref, t.thread.id, t.shown(out.Card), t.s.now()))
		},
		Removed: func(_ context.Context, ref chat.Ref) {
			record("Forgetting a message in chat failed", t.s.store.removed(saving, t.at.connectionID, ref))
		},
	})
	if err != nil {
		if ctx.Err() == nil {
			log.Warn().Err(chatops.Clean(t.creds, err)).Str("connection_id", t.at.connectionID).Msg("An answer could not be posted in chat")
			t.mute = true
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
	if name == "action" {
		if a, ok := data.(*assistant.Action); ok {
			t.changed(*a)
		}
		return
	}
	m, message := data.(*assistant.Message)
	speaks := name == "text" || message && slices.Contains([]string{"assistant", "notice", "error"}, m.Role)
	if t.stream() == nil && speaks {
		t.begin(t.s.base, t.thread.conversationID)
	}
	if message && slices.Contains([]string{"query", "items", "navigate"}, m.Role) {
		t.mu.Lock()
		t.results = append(t.results, m)
		t.mu.Unlock()
		return
	}
	if !message {
		if out := t.stream(); out != nil {
			out.Event(name, data)
		}
		return
	}
	switch m.Role {
	case "user":
		t.warn(m.Body)
	case "assistant", "notice":
		var body struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(m.Body, &body) == nil {
			t.say(body.Text)
		}
	case "error":
		text := wentWrong(m.Body)
		t.cut = text == interrupted
		t.say(text)
	}
}

// warn tells the person, and nobody else, that what they wrote looks like it holds a credential.
func (t *turn) warn(message json.RawMessage) {
	var body struct {
		Credential bool `json:"credential"`
	}
	if json.Unmarshal(message, &body) != nil || !body.Credential {
		return
	}
	out := chat.Outgoing{Text: holdsSecret}
	if t.linkBase != "" {
		out.Buttons = []chat.Button{{Label: "Connect a source", URL: strings.TrimRight(t.linkBase, "/") + "/pipelines/new"}}
	}
	if err := t.s.sayOut(t.at, out); err != nil {
		log.Warn().Err(err).Str("connection_id", t.at.connectionID).Msg("Warning about a credential in chat failed")
	}
}

// say settles text of the answer.
func (t *turn) say(text string) {
	out := t.stream()
	if out == nil {
		return
	}
	if strings.TrimSpace(text) != "" {
		t.mu.Lock()
		t.spoke = true
		t.mu.Unlock()
	}
	out.Say(text)
}

// shown is what to record about a message that is posted: the change its card shows, or that it is part of the answer.
func (t *turn) shown(c *chat.Card) post {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p, ok := t.shows[c]; ok && c != nil {
		delete(t.shows, c)
		return p
	}
	return post{kind: kindAnswer, state: stateOpen}
}

// changed takes in how a change stands. One with a message is edited there, and a new one is shown after the answer.
func (t *turn) changed(a assistant.Action) {
	t.mu.Lock()
	i := slices.IndexFunc(t.changes, func(b *assistant.Action) bool { return b.ID == a.ID })
	if i >= 0 {
		t.changes[i] = &a
	}
	t.mu.Unlock()
	if i >= 0 || t.redraw(context.WithoutCancel(t.s.base), &a, "") {
		return
	}
	t.mu.Lock()
	t.changes = append(t.changes, &a)
	t.mu.Unlock()
}

// redraw edits the messages that show a change to how it stands. It is false when there are none.
func (t *turn) redraw(ctx context.Context, a *assistant.Action, problem string) bool {
	refersTo := a.ID
	if id := proposalOf(a); id != "" {
		refersTo = id + " "
	}
	posts, err := t.s.store.changePosts(ctx, t.thread, refersTo)
	if err != nil {
		log.Warn().Err(err).Msg("The message of a change in chat could not be found")
	}
	if len(posts) == 0 {
		return false
	}
	if err := t.s.store.redrawing(ctx, t.thread, a, t.s.now()); err != nil {
		log.Warn().Err(err).Msg("The buttons of a change in chat could not be taken back")
	}
	out, rec := t.changeMessage(ctx, t.caller, a, problem)
	for _, p := range posts {
		out, rec := out, rec
		if t.isApart(p) {
			out, rec = t.apartMessage(ctx, a, problem), changeRecord(a)
		} else if t.bare {
			out, _ = changeView{title: "This change", url: t.conversationURL(t.thread.conversationID), note: stands(a)}.message(t.platform.Limits(), t.linkBase)
		}
		err := chatops.Clean(t.creds, chat.Retry(ctx, replyWait, func(ctx context.Context) error { return t.platform.Edit(ctx, t.creds, p.ref(), out) }))
		if err != nil && !errors.Is(err, chat.ErrGone) {
			log.Warn().Err(err).Msg("The message of a change in chat could not be edited")
		}
		if errors.Is(err, chat.ErrUnreachable) && rec.kind == kindAnswer {
			// It may still say that the change runs, so catchUp comes back to it
			rec.state = stateOpen
		}
		if err := t.s.store.posted(ctx, p.connectionID, p.ref(), t.thread.id, rec, t.s.now()); err != nil {
			log.Warn().Err(err).Msg("Recording the message of a change in chat failed")
		}
	}
	return true
}

// decide has the assistant act on a press, with the change's message saying so first.
func (t *turn) decide(ctx context.Context, c assistant.Caller, actionID string, d assistant.Decision, sink assistant.Sink) error {
	a, err := t.action(ctx, actionID)
	if err != nil {
		return err
	}
	if d.Approve && a.Ref == "" && d.Version != shownAs(a) {
		t.redraw(ctx, a, "This is not what the message showed. Look at it again.")
		return nil
	}
	if d.Approve && a.Status == assistant.ActionPending {
		running := *a
		running.Status = assistant.ActionRunning
		t.redraw(ctx, &running, "")
	}
	err = fault.Try(t.about(), "Deciding on a change in chat failed", func() error { return t.s.deps.Assistant.DecideOn(ctx, c, actionID, d, sink) })
	if err == nil {
		return nil
	}
	if refusal(err) == tryLater {
		log.Error().Err(err).Str("connection_id", t.at.connectionID).Msg("Deciding on a change in chat failed")
	}
	if t.stream() != nil {
		return err
	}
	// Nothing was decided, so the message goes back to how the change stands, with why
	ctx = context.WithoutCancel(ctx)
	if now, verr := t.action(ctx, actionID); verr == nil {
		a = now
	}
	t.redraw(ctx, a, refusal(err))
	return nil
}

func (t *turn) action(ctx context.Context, id string) (*assistant.Action, error) {
	d, err := t.s.deps.Assistant.View(ctx, t.caller, t.thread.conversationID)
	if err != nil {
		return nil, err
	}
	for _, a := range d.Actions {
		if a.ID == id {
			return a, nil
		}
	}
	return nil, assistant.ErrNotFound
}

// cards are what follows the answer's text: what it found, then what it asks for. When there are too many the changes come first, since those are waited for, and the text says where the rest is.
func (t *turn) cards(ctx context.Context) []chat.Outgoing {
	t.mu.Lock()
	results, changes := slices.Clone(t.results), slices.Clone(t.changes)
	t.mu.Unlock()
	l, url := t.platform.Limits(), t.conversationURL(t.thread.conversationID)
	var found, asked []chat.Outgoing
	for _, m := range results {
		var (
			out chat.Outgoing
			ok  bool
		)
		switch m.Role {
		case "query":
			out, ok = queryCard(l, t.linkBase, url, m.Body)
		case "items":
			out, ok = itemsCard(l, t.linkBase, url, m.Body)
		case "navigate":
			out, ok = pageCard(l, t.linkBase, m.Body)
		}
		if ok {
			found = append(found, out)
		}
	}
	for _, a := range changes {
		out, rec := t.changeMessage(ctx, t.caller, a, "")
		t.mu.Lock()
		t.shows[out.Card] = rec
		t.mu.Unlock()
		asked = append(asked, out)
	}
	if len(found)+len(asked) > maxCards {
		return append(asked, found...)
	}
	return append(found, asked...)
}

// settle edits the messages of changes that stopped waiting while the conversation went on, so that no button is left that does nothing.
func (t *turn) settle(ctx context.Context) {
	// The answer is there by now, so nobody is told that it went wrong
	defer fault.Caught(t.about(), "Redrawing the changes of a conversation in chat failed")
	left, err := t.s.store.left(ctx, t.thread, t.s.now())
	if err == nil && len(left) > 0 {
		var d *assistant.ConversationDetail
		if d, err = t.s.deps.Assistant.View(ctx, t.caller, t.thread.conversationID); err == nil {
			for _, a := range d.Actions {
				if slices.Contains(left, a.ID) && a.Status != assistant.ActionPending && a.Status != assistant.ActionWaiting {
					t.redraw(ctx, a, "")
				}
			}
		}
	}
	if err != nil {
		log.Warn().Err(err).Msg("The changes left in a chat conversation could not be looked at")
	}
}

// finish shows the end of the answer. It does so after the turn's own time is over too.
func (t *turn) finish(ctx context.Context, stopped bool) {
	wait := finishWait
	if stopped {
		wait = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	t.mu.Lock()
	more := len(t.results)+len(t.changes) > 0
	t.mu.Unlock()
	if t.stream() == nil && more && !stopped {
		t.begin(ctx, t.thread.conversationID)
	}
	if out := t.stream(); out != nil {
		if stopped && !t.cut {
			t.say(interrupted)
		} else if !stopped && t.first && !t.at.direct {
			t.say(mentionAgain)
		}
		cards := t.cards(ctx)
		if err := out.Finish(ctx, cards...); err != nil {
			log.Warn().Err(chatops.Clean(t.creds, err)).Str("connection_id", t.at.connectionID).Msg("Part of an answer could not be shown in chat")
		}
		t.placed(ctx, out.Refs(), cards)
		if err := t.s.store.finished(context.WithoutCancel(ctx), t.at.connectionID, out.Refs()); err != nil {
			log.Warn().Err(err).Msg("Recording a finished answer in chat failed")
		}
	}
	if t.thread.conversationID != "" && t.caller.UserID != "" {
		t.settle(ctx)
	}
}

// placed records the first card where it took the place of an answer without text, which is an edit and so was not posted.
func (t *turn) placed(ctx context.Context, refs []chat.Ref, cards []chat.Outgoing) {
	if len(refs) == 0 || len(cards) == 0 {
		return
	}
	t.mu.Lock()
	rec, waiting := t.shows[cards[0].Card]
	spoke := t.spoke
	t.mu.Unlock()
	if !waiting || spoke {
		return
	}
	if err := t.s.store.posted(context.WithoutCancel(ctx), t.at.connectionID, refs[0], t.thread.id, rec, t.s.now()); err != nil {
		log.Warn().Err(err).Msg("Recording the message of a change in chat failed")
	}
}
