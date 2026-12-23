package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/integrations/chat"
)

const (
	// maxPollFailures is how many polls in a row may fail before the caller's own, longer waits take over.
	maxPollFailures = 5
	// maxAttempts is how often one update is tried before it is given up, so that one that can never be recorded does not hold up the rest for ever.
	maxAttempts = 5
	// batch is how many updates one poll asks for.
	batch = 50
	// recent is how far below the cursor an update counts as already handled. Telegram starts from a random number after a week without updates, so one further below is new.
	recent = 1000
	// maxPresses is how many presses are answered at once.
	maxPresses = 16
	// replyWait is how long an answer to a command or a press waits out a rate limit.
	replyWait = 10 * time.Second
)

type update struct {
	ID       int64          `json:"update_id"`
	Message  *message       `json:"message"`
	Callback *callback      `json:"callback_query"`
	Member   *memberChanged `json:"my_chat_member"`
}

type pollBody struct {
	Offset  int64    `json:"offset,omitempty"`
	Limit   int      `json:"limit"`
	Timeout int      `json:"timeout"`
	Allowed []string `json:"allowed_updates"`
}

// listener is one run of Listen.
type listener struct {
	c     *Client
	creds *chat.Credentials
	h     chat.Handler
	me    *botInfo
	// after is the caller's context without its end, for answering what was already taken.
	after context.Context
	wg    sync.WaitGroup
	slots chan struct{}
}

// Listen implements chat.Platform. One poll at a time asks for updates and hands them over in order. An update is confirmed, which makes Telegram forget it, only once the handler has recorded it, so what is under way when Marmot stops comes again. Answers and presses run beside the poll.
//
// The offset is sent only to confirm, with a poll that does not wait: a poll without one starts from the first update that is not confirmed, whatever its number, which holds when Telegram starts numbering anew. The first poll does not wait either, so that the bot is known to be connected at once.
func (c *Client) Listen(ctx context.Context, creds *chat.Credentials, cur chat.Cursor, h chat.Handler) error {
	me, err := c.me(ctx, creds)
	if err != nil {
		return ended(ctx, err)
	}
	next, err := cur.Load(ctx)
	if err != nil {
		return ended(ctx, fmt.Errorf("reading where the last poll got to: %w", err))
	}
	l := &listener{c: c, creds: creds, h: h, me: me, after: context.WithoutCancel(ctx), slots: make(chan struct{}, maxPresses)}
	defer l.wg.Wait()
	l.beside(func(ctx context.Context) {
		if err := c.setCommands(ctx, creds); err != nil {
			log.Debug().Err(err).Msg("Setting the Telegram bot's list of commands failed")
		}
	})

	up := false
	connected := func(on bool) {
		if on != up {
			up = on
			h.Connected(on)
		}
	}
	defer connected(false)
	var confirm, stuck int64
	limit, failures, attempts := batch, 0, 0
	for {
		hold := c.poll
		if !up || confirm > 0 {
			hold = 0
		}
		updates, err := c.updates(ctx, creds, confirm, limit, hold)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			if after, limited := chat.RateLimited(err); limited {
				if chat.Sleep(ctx, after) != nil {
					return nil
				}
				continue
			}
			if errors.Is(err, chat.ErrTooLong) && limit > 1 {
				limit = 1
				continue
			}
			if refusedWith(err, http.StatusConflict, "webhook") {
				return fmt.Errorf("%w: %s", chat.ErrFatal, webhookSet)
			}
			failures++
			if errors.Is(err, chat.ErrFatal) || failures >= maxPollFailures {
				return err
			}
			// A 409 means that another poll is open, often this Marmot's own from a moment ago, which Telegram has yet to let go of.
			connected(false)
			if chat.Sleep(ctx, c.pause<<(failures-1)) != nil {
				return nil
			}
			continue
		}
		connected(true)
		failures, confirm, limit = 0, 0, batch
		held := false
		for _, u := range updates {
			if u.ID < next && u.ID >= next-recent {
				confirm = u.ID + 1
				continue
			}
			if err := l.take(ctx, u); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if u.ID != stuck {
					stuck, attempts = u.ID, 0
				}
				// Only when the cursor can be saved is it this update, rather than everything, that cannot be recorded.
				if cur.Save(ctx, u.ID) == nil {
					attempts++
				}
				if attempts < maxAttempts {
					log.Warn().Err(err).Int64("update_id", u.ID).Msg("Recording a Telegram message failed; it is asked for again")
					confirm, held = u.ID, true
					break
				}
				log.Error().Err(err).Int64("update_id", u.ID).Msg("A Telegram message could not be recorded and is left out")
			}
			confirm = u.ID + 1
		}
		if len(updates) == 0 {
			continue
		}
		if !held {
			if err := cur.Save(ctx, confirm); err != nil && ctx.Err() == nil {
				// What is handled twice after a restart is told apart by its event id.
				log.Warn().Err(err).Msg("Saving how far the Telegram poll got failed")
			}
			continue
		}
		if chat.Sleep(ctx, c.pause<<min(max(attempts-1, 0), 4)) != nil {
			return nil
		}
	}
}

// ended is nil when it is ctx that ended.
func ended(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

// updates makes one poll. It has a deadline of its own, a little past the time Telegram holds it open, so a connection that died without a word does not stop the bot.
func (c *Client) updates(ctx context.Context, creds *chat.Credentials, offset int64, limit int, hold time.Duration) ([]update, error) {
	pctx, cancel := context.WithTimeout(ctx, hold+c.grace)
	defer cancel()
	var raw []json.RawMessage
	err := c.call(pctx, creds, "getUpdates", pollBody{Offset: offset, Limit: limit, Timeout: int(hold / time.Second), Allowed: []string{"message", "callback_query", "my_chat_member"}}, &raw)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, chat.ErrUnreachable
	}
	if err != nil {
		return nil, err
	}
	out := make([]update, 0, len(raw))
	for _, r := range raw {
		var u update
		if json.Unmarshal(r, &u) != nil {
			// One update of a form not known here is passed over by its number, and does not hold up the rest.
			var id struct {
				ID int64 `json:"update_id"`
			}
			if json.Unmarshal(r, &id) != nil {
				continue
			}
			u = update{ID: id.ID}
		}
		out = append(out, u)
	}
	return out, nil
}

// take hands one update over. An error means that it was not recorded.
func (l *listener) take(ctx context.Context, u update) error {
	switch {
	case u.Callback != nil:
		cb := *u.Callback
		l.beside(func(ctx context.Context) { l.press(ctx, cb) })
	case u.Member != nil:
		if w, ok := l.h.(chat.ChannelWatcher); ok {
			if ch, ok := u.Member.change(l.me); ok {
				return bounded(ctx, func(ctx context.Context) error { w.ChannelChanged(ctx, ch); return nil })
			}
		}
	case u.Message != nil:
		m := u.Message
		if m.MigrateTo != 0 {
			if w, ok := l.h.(chat.ChannelWatcher); ok {
				ch := chat.ChannelChange{WorkspaceID: l.me.id(), Channel: chat.Channel{ID: strconv.FormatInt(m.MigrateTo, 10), Name: m.Chat.name()}, Was: m.Chat.id()}
				return bounded(ctx, func(ctx context.Context) error { w.ChannelChanged(ctx, ch); return nil })
			}
			return nil
		}
		in, cmd := m.read(l.me)
		switch {
		case cmd != nil:
			return l.command(ctx, *cmd)
		case in != nil:
			return bounded(ctx, func(ctx context.Context) error { return l.h.Message(ctx, *in) })
		}
	}
	return nil
}

// command waits for the command itself, since the next message may depend on it, and sends its answer beside the poll.
func (l *listener) command(ctx context.Context, cmd chat.Command) error {
	var out chat.Outgoing
	err := bounded(ctx, func(ctx context.Context) error {
		o := l.h.Command(ctx, cmd)
		// A handler that answers after its time finds nobody reading out.
		if ctx.Err() == nil {
			out = o
		}
		return nil
	})
	if err != nil {
		return err
	}
	if !out.Empty() {
		l.beside(func(ctx context.Context) {
			err := chat.Retry(ctx, replyWait, func(ctx context.Context) error {
				_, err := l.c.Send(ctx, l.creds, cmd.Target, out)
				return err
			})
			if err != nil {
				log.Warn().Err(err).Str("command", cmd.Name).Msg("Answering a Telegram command failed")
			}
		})
	}
	return nil
}

// press answers a button. Telegram shows the presser that something is under way until it is answered, so it always is.
func (l *listener) press(ctx context.Context, cb callback) {
	select {
	case l.slots <- struct{}{}:
		defer func() { <-l.slots }()
	case <-ctx.Done():
		return
	}
	answer := func(text string) {
		body := map[string]any{"callback_query_id": cb.ID}
		if text != "" {
			body["text"] = text
			// A notice at the top of the screen goes by too fast for a sentence.
			body["show_alert"] = len(text) > 40
		}
		if err := l.c.short(ctx, l.creds, "answerCallbackQuery", body, nil); err != nil {
			log.Debug().Err(err).Msg("Answering a Telegram press failed")
		}
	}
	p, ok := cb.read(l.me)
	if !ok {
		answer("")
		return
	}
	var res chat.PressResult
	err := bounded(ctx, func(ctx context.Context) error {
		r := l.h.Press(ctx, *p)
		if ctx.Err() == nil {
			res = r
		}
		return nil
	})
	if err != nil {
		answer("That took too long. Try again.")
		return
	}
	reply := chat.PlainText(res.Reply)
	if len([]rune(reply)) > maxNotice {
		_, err := l.c.Send(ctx, l.creds, chat.Target{ChannelID: p.Actor.UserID}, chat.Outgoing{Text: chat.Escape(reply), OnlyTo: p.Actor.UserID})
		if err == nil {
			reply = "The answer is in your private chat with this bot."
		}
	}
	answer(chat.Truncate(reply, maxNotice))
	if res.Update != nil {
		if err := chat.Retry(ctx, replyWait, func(ctx context.Context) error { return l.c.Edit(ctx, l.creds, p.On, *res.Update) }); err != nil {
			log.Warn().Err(err).Msg("Updating a Telegram message after a press failed")
		}
	}
}

// beside runs f beside the poll. It is given time to end when Marmot stops, since what it answers is already confirmed.
func (l *listener) beside(f func(ctx context.Context)) {
	l.wg.Go(func() {
		ctx, cancel := context.WithTimeout(l.after, chat.PressTimeout+replyWait)
		defer cancel()
		defer func() {
			if r := recover(); r != nil {
				log.Error().Str("panic", fmt.Sprintf("%T", r)).Msg("Answering on Telegram failed")
			}
		}()
		f(ctx)
	})
}

// bounded gives a handler PressTimeout and then goes on without it. A handler that panics has failed; what it said is not logged, since it can hold a message's text.
func bounded(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, chat.PressTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		defer func() {
			if r := recover(); r != nil {
				done <- fmt.Errorf("the handler failed (%T)", r)
			}
		}()
		done <- f(ctx)
	}()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return errors.New("the handler took too long")
	}
}

// setCommands fills the menu Telegram shows for the bot.
func (c *Client) setCommands(ctx context.Context, creds *chat.Credentials) error {
	type command struct {
		Command     string `json:"command"`
		Description string `json:"description"`
	}
	return c.short(ctx, creds, "setMyCommands", map[string][]command{"commands": {
		{"ask", "Ask Marmot a question"},
		{chat.CommandNew, "Start a new conversation"},
		{chat.CommandHelp, "What this bot does and how to link your account"},
		{chat.CommandUnlink, "Stop linking this account to Marmot"},
	}}, nil)
}
