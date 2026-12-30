// Package stream shows an answer in chat while it is being written: one message, edited as text arrives, within what the platform allows. Every platform shares it.
package stream

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	// DefaultMessages is the most messages one answer takes, its cards included.
	DefaultMessages = 6
	// maxFailures is how many edits in a row may fail before the message is left alone.
	maxFailures = 3
	// editWait is how long the last edit waits out a rate limit before the answer is sent as a new message, which platforms count apart from edits.
	editWait = 5 * time.Second
	// sendWait is how long a new message waits out a rate limit: a late answer is better than none.
	sendWait = time.Minute
	// startWait is how long the first message waits.
	startWait = 10 * time.Second
	// maxBackoff bounds how far a rate limit stretches the time between edits, as a multiple of the platform's own.
	maxBackoff = 4

	defaultPlaceholder = "Working on it"
	takenBack          = "(this part was taken back)"
	replaces           = "This replaces the message above."
	noAnswer           = "No answer came back. Ask again."
)

// Config says where an answer goes and what it may take.
type Config struct {
	Platform chat.Platform
	Creds    *chat.Credentials
	To       chat.Target
	// Direct is whether To is a direct message, where edits may come faster.
	Direct bool
	// OnlyTo is the one account that may see the answer, or empty.
	OnlyTo string
	// LinkBase is this Marmot's address, and MoreURL the page that has the whole answer. Either may be empty.
	LinkBase string
	MoreURL  string
	// Placeholder is shown until there is text, and again when all of it is taken back.
	Placeholder string
	// Messages is the most messages the answer takes. 0 is DefaultMessages.
	Messages int
	// Posted is called after each new message, and Removed after one is deleted. Both are called one at a time and may be nil.
	Posted  func(ctx context.Context, ref chat.Ref, out chat.Outgoing)
	Removed func(ctx context.Context, ref chat.Ref)
}

// Stream is one answer being written. Text, Retract, Say and Event may be called from any goroutine and never wait for the platform.
type Stream struct {
	cfg    Config
	limits chat.Limits

	mu      sync.Mutex
	said    []string
	pending strings.Builder
	closed  bool

	wake chan struct{}
	stop chan struct{}
	done chan struct{}

	// What follows is the loop's own until done is closed, and Finish's after.
	posts []post
	// dead is set when editing is over: too many failures, or the message is gone.
	dead bool
	// blind is set when a new message may or may not have been posted. No more are sent until the end, since one that was could not be taken back.
	blind    bool
	failures int
	backoff  int
}

// post is one message on the platform.
type post struct {
	ref   chat.Ref
	shown string
	// fixed is set when the platform refused to delete it.
	fixed bool
}

// Start posts the placeholder and begins to keep it up to date until Finish, or until ctx ends. It fails when the placeholder cannot be posted, and then there is no stream.
func Start(ctx context.Context, cfg Config) (*Stream, error) {
	if cfg.Placeholder == "" {
		cfg.Placeholder = defaultPlaceholder
	}
	if cfg.Messages <= 0 {
		cfg.Messages = DefaultMessages
	}
	s := &Stream{cfg: cfg, limits: cfg.Platform.Limits(), wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{}), backoff: 1}
	err := chat.Retry(ctx, startWait, func(ctx context.Context) error { return s.send(ctx, cfg.Placeholder) })
	if err != nil {
		return nil, err
	}
	go s.run(ctx)
	return s, nil
}

// Event takes the assistant's text events, so that a Stream can stand behind a sink. Every other event is left to the caller.
func (s *Stream) Event(name string, data any) {
	switch name {
	case "text":
		if m, ok := data.(map[string]string); ok {
			s.Text(m["text"])
		}
	case "retract":
		s.Retract()
	}
}

// Text adds to what is being written.
func (s *Stream) Text(t string) {
	s.change(func() { s.pending.WriteString(t) })
}

// Retract takes back what was written since the last Say. The message stops showing it with the next edit.
func (s *Stream) Retract() {
	s.change(s.pending.Reset)
}

// Say settles a finished paragraph or answer in place of what was being written. It is not taken back by Retract.
func (s *Stream) Say(t string) {
	s.change(func() {
		s.pending.Reset()
		if t = strings.Trim(t, "\n"); strings.TrimSpace(t) != "" {
			s.said = append(s.said, t)
		}
	})
}

func (s *Stream) change(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	f()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Refs returns the messages of the answer. It is for after Finish.
func (s *Stream) Refs() []chat.Ref {
	<-s.done
	out := make([]chat.Ref, 0, len(s.posts))
	for _, p := range s.posts {
		out = append(out, p.ref)
	}
	return out
}

// text is what the answer reads now. While it is being written, markup that is not closed yet is held back.
func (s *Stream) text(settled bool) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	parts := append([]string(nil), s.said...)
	p := s.pending.String()
	if !settled {
		p = chat.Settled(p)
	}
	if strings.TrimSpace(p) != "" {
		parts = append(parts, p)
	}
	return strings.Join(parts, "\n\n")
}

// run makes one request at a time, each decided on the newest text once the time between edits has passed.
func (s *Stream) run(ctx context.Context) {
	defer close(s.done)
	defer fault.Caught(fault.About{"provider": s.cfg.Platform.Provider()}, "Keeping a chat answer up to date failed", func() { s.dead = true })
	wait := s.interval()
	for {
		if !s.pause(ctx, wait) {
			return
		}
		wait = s.interval()
		acted, err := s.step(ctx)
		if !acted {
			wait = 0
			select {
			case <-ctx.Done():
				return
			case <-s.stop:
				return
			case <-s.wake:
			}
			continue
		}
		if after, limited := chat.RateLimited(err); limited {
			// The newest text goes out once the wait is over; what was refused is forgotten.
			s.backoff = min(s.backoff*2, maxBackoff)
			wait = max(after, s.interval())
			continue
		}
		switch {
		case err == nil:
			s.failures = 0
		case ctx.Err() != nil:
			return
		default:
			s.failures++
			log.Debug().Err(err).Str("provider", s.cfg.Platform.Provider()).Msg("Editing a chat answer failed")
		}
		if s.failures >= maxFailures || errors.Is(err, chat.ErrGone) || errors.Is(err, chat.ErrFatal) {
			s.dead = true
			return
		}
	}
}

func (s *Stream) interval() time.Duration {
	return s.limits.Interval(s.cfg.Direct) * time.Duration(s.backoff)
}

// pause waits for d, and is false when the stream is over.
func (s *Stream) pause(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-s.stop:
		return false
	case <-t.C:
	}
	select {
	case <-s.stop:
		return false
	default:
		return ctx.Err() == nil
	}
}

// step makes the one request that brings the messages closest to the text. acted is false when they already read as it does.
func (s *Stream) step(ctx context.Context) (acted bool, err error) {
	parts, _ := s.limits.SplitText(s.text(false), s.cfg.LinkBase, s.cfg.Messages)
	if len(parts) == 0 {
		parts = []string{s.cfg.Placeholder}
	}
	// What was taken back goes first.
	if n := len(s.posts); n > len(parts) {
		last := &s.posts[n-1]
		if !last.fixed {
			return true, s.remove(ctx)
		}
		if i := s.stale(len(parts)); i >= 0 {
			return true, s.edit(ctx, i, takenBack)
		}
	}
	for i, p := range parts {
		if i < len(s.posts) {
			if s.posts[i].shown != p {
				return true, s.edit(ctx, i, p)
			}
			continue
		}
		if s.blind {
			return false, nil
		}
		err := s.send(ctx, p)
		var refused *chat.APIError
		if _, limited := chat.RateLimited(err); err != nil && !limited && !errors.As(err, &refused) {
			s.blind = true
		}
		return true, err
	}
	return false, nil
}

// stale is the first message from i on that still shows what was taken back, or -1.
func (s *Stream) stale(i int) int {
	for ; i < len(s.posts); i++ {
		if s.posts[i].shown != takenBack {
			return i
		}
	}
	return -1
}

func (s *Stream) out(text string) chat.Outgoing {
	return chat.Outgoing{Text: text, LinkBase: s.cfg.LinkBase, OnlyTo: s.cfg.OnlyTo}
}

func (s *Stream) send(ctx context.Context, text string) error {
	return s.sendOut(ctx, s.out(text), text)
}

func (s *Stream) sendOut(ctx context.Context, out chat.Outgoing, shown string) error {
	ref, err := s.cfg.Platform.Send(ctx, s.cfg.Creds, s.cfg.To, out)
	if err != nil {
		return err
	}
	s.posts = append(s.posts, post{ref: ref, shown: shown})
	if s.cfg.Posted != nil {
		s.cfg.Posted(ctx, ref, out)
	}
	return nil
}

func (s *Stream) edit(ctx context.Context, i int, text string) error {
	if err := s.cfg.Platform.Edit(ctx, s.cfg.Creds, s.posts[i].ref, s.out(text)); err != nil {
		return err
	}
	s.posts[i].shown = text
	return nil
}

// remove deletes the last message. One the platform will not delete is kept, to be edited instead.
func (s *Stream) remove(ctx context.Context) error {
	last := len(s.posts) - 1
	ref := s.posts[last].ref
	err := s.cfg.Platform.Delete(ctx, s.cfg.Creds, ref)
	if _, limited := chat.RateLimited(err); limited {
		return err
	}
	if err != nil {
		s.posts[last].fixed = true
		return nil
	}
	s.posts = s.posts[:last]
	if s.cfg.Removed != nil {
		s.cfg.Removed(ctx, ref)
	}
	return nil
}

// Finish shows the whole answer and then its cards, each as a message of its own, and returns once they are there. The answer's text is settled as it stands. ctx is separate from Start's, so that an answer is finished after its turn has timed out. The error says what could not be shown; what could be is.
func (s *Stream) Finish(ctx context.Context, cards ...chat.Outgoing) error {
	s.mu.Lock()
	again := s.closed
	s.closed = true
	s.mu.Unlock()
	if again {
		return errors.New("the answer is already finished")
	}
	// An edit on its way is waited for rather than given up: it could reach the platform after the last one.
	close(s.stop)
	<-s.done

	parts, kept, more := s.final(len(cards))
	cards = cards[:kept]
	if len(parts) == 0 && len(cards) == 0 {
		parts = []string{noAnswer}
	}
	err := s.settle(ctx, parts, &cards)
	for _, c := range cards {
		c = s.fitting(c)
		err = errors.Join(err, s.sure(ctx, func(ctx context.Context) error { return s.sendOut(ctx, c, "") }))
	}
	if more && s.cfg.MoreURL == "" {
		log.Debug().Str("provider", s.cfg.Platform.Provider()).Msg("A chat answer was cut and has no page to link to")
	}
	return err
}

// final divides the messages between the text and the cards, and ends the text with where the rest is when something is left out.
func (s *Stream) final(cards int) (parts []string, kept int, more bool) {
	text := s.text(true)
	room := s.cfg.Messages
	kept = min(cards, room)
	if strings.TrimSpace(text) != "" {
		kept = min(cards, max(room-1, 0))
	}
	parts, cut := s.limits.SplitText(text, s.cfg.LinkBase, room-kept)
	if !cut && kept == cards {
		return parts, kept, false
	}
	note := "See the rest in Marmot."
	if s.cfg.MoreURL != "" {
		note = chat.Link("See the rest in Marmot", s.cfg.MoreURL)
	}
	if len(parts) == 0 {
		// The note takes the place of a card, since there is no text to carry it.
		return []string{note}, max(kept-1, 0), true
	}
	last := parts[len(parts)-1]
	fitted, _ := chat.Split(last, s.limits.Text, 1, func(t string) int { return s.limits.TextSize(t+"\n\n"+note, s.cfg.LinkBase) })
	if len(fitted) > 0 {
		last = fitted[0]
	}
	parts[len(parts)-1] = last + "\n\n" + note
	return parts, kept, true
}

// settle makes the messages read as parts. A first card takes the placeholder's place when there is no text, and is then taken off cards.
func (s *Stream) settle(ctx context.Context, parts []string, cards *[]chat.Outgoing) error {
	if len(parts) == 0 {
		first := s.fitting((*cards)[0])
		if len(s.posts) > 0 && !s.dead {
			err := s.lastEdit(ctx, func(ctx context.Context) error {
				return s.cfg.Platform.Edit(ctx, s.cfg.Creds, s.posts[0].ref, first)
			})
			if err == nil {
				s.posts[0].shown = ""
				*cards = (*cards)[1:]
				return s.clear(ctx, 1)
			}
		}
		return s.clear(ctx, 0)
	}
	i := 0
	for ; i < len(parts) && i < len(s.posts); i++ {
		if s.posts[i].shown == parts[i] {
			continue
		}
		if s.dead || s.lastEdit(ctx, func(ctx context.Context) error { return s.edit(ctx, i, parts[i]) }) != nil {
			break
		}
	}
	// What the messages from i on show is out of date, so they go before the rest is sent anew.
	err := s.clear(ctx, i)
	if i == len(parts) {
		return err
	}
	if len(s.posts) > i {
		// The old text could not be taken away, so the new text says that it stands in its place.
		if err := s.sure(ctx, func(ctx context.Context) error { return s.send(ctx, replaces) }); err != nil {
			return err
		}
	}
	for ; i < len(parts); i++ {
		if err := s.sure(ctx, func(ctx context.Context) error { return s.send(ctx, parts[i]) }); err != nil {
			return err
		}
	}
	return nil
}

// clear removes the messages from i on. One that cannot be deleted is edited to say that it was taken back, and one that cannot be edited either is left.
func (s *Stream) clear(ctx context.Context, i int) error {
	for len(s.posts) > i && !s.posts[len(s.posts)-1].fixed {
		if err := s.lastEdit(ctx, s.remove); err != nil {
			s.posts[len(s.posts)-1].fixed = true
		}
	}
	for j := i; j < len(s.posts); j++ {
		if s.posts[j].shown == takenBack {
			continue
		}
		if err := s.lastEdit(ctx, func(ctx context.Context) error { return s.edit(ctx, j, takenBack) }); err != nil {
			return err
		}
	}
	return nil
}

// lastEdit makes one of the last edits, which waits out a short rate limit only.
func (s *Stream) lastEdit(ctx context.Context, f func(context.Context) error) error {
	return s.attempt(ctx, editWait, f)
}

// sure sends something that must arrive.
func (s *Stream) sure(ctx context.Context, f func(context.Context) error) error {
	return s.attempt(ctx, sendWait, f)
}

func (s *Stream) attempt(ctx context.Context, within time.Duration, f func(context.Context) error) error {
	var err error
	for try := range maxFailures {
		if try > 0 {
			if serr := chat.Sleep(ctx, s.limits.Interval(s.cfg.Direct)); serr != nil {
				return errors.Join(err, serr)
			}
		}
		err = chat.Retry(ctx, within, f)
		var large *chat.TooLargeError
		if _, limited := chat.RateLimited(err); err == nil || limited || ctx.Err() != nil || errors.Is(err, chat.ErrGone) || errors.Is(err, chat.ErrFatal) || errors.Is(err, chat.ErrEmpty) || errors.As(err, &large) {
			return err
		}
	}
	return err
}

// fitting is the card as the platform takes it: as it is, or as text when it is too large for that.
func (s *Stream) fitting(c chat.Outgoing) chat.Outgoing {
	if c.LinkBase == "" {
		c.LinkBase = s.cfg.LinkBase
	}
	if c.OnlyTo == "" {
		c.OnlyTo = s.cfg.OnlyTo
	}
	if c.Card == nil || chat.Fit(s.limits, c) == nil {
		return c
	}
	limit := s.limits.Text
	if limit <= 0 {
		limit = 2000
	}
	text := chat.Plain(c.Card, limit)
	if s.limits.TextSize(text, c.LinkBase) > limit {
		if parts, _ := s.limits.SplitText(text, c.LinkBase, 1); len(parts) > 0 {
			text = parts[0]
		}
	}
	return chat.Outgoing{Text: text, Buttons: c.Buttons, OnlyTo: c.OnlyTo, LinkBase: c.LinkBase}
}
