package llm

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/rs/zerolog/log"
)

// maxAskAgain is how many times more a reply is asked for when it broke off: once with the same request, in case the connection or the server was at fault, and once with replyLost.
const maxAskAgain = 2

// replyLost goes before what the model was sent when its reply broke off twice. The same request often breaks off again and again, with gpt-oss on Bedrock above all, and one with other words seldom does.
const replyLost = "(Your last reply broke off and did not arrive, so nothing in it ran. Go on from here.)\n\n"

// askAgainWait is the wait before the first of them, and twice that before the second. A variable so that tests need not wait.
var askAgainWait = 500 * time.Millisecond

// brokeOff is a reply the server began and did not finish.
type brokeOff struct {
	usage TokenUsage
	// lasting is set when the same request would fail the same way
	lasting bool
	err     error
}

func (e *brokeOff) Error() string { return e.err.Error() }
func (e *brokeOff) Unwrap() error { return e.err }

// BrokeOff reports whether err is a reply that the server began and did not finish.
func BrokeOff(err error) bool {
	var b *brokeOff
	return errors.As(err, &b)
}

// brokenError is a call that failed after at least one reply to it had broken off.
type brokenError struct {
	broken []TokenUsage
	err    error
}

func (e *brokenError) Error() string { return e.err.Error() }
func (e *brokenError) Unwrap() error { return e.err }

// Broken is what each reply that broke off used before a call failed with err, the last one included when BrokeOff(err). One the server gave no count for is empty.
func Broken(err error) []TokenUsage {
	var all *brokenError
	if errors.As(err, &all) {
		return all.broken
	}
	var b *brokeOff
	if errors.As(err, &b) {
		return []TokenUsage{b.usage}
	}
	return nil
}

type takeBackKey struct{}

// WithTakeBack is ctx for a SendStream whose caller can take back text it was given. takeBack is called when a reply broke off after some of its text went to onText, just before the request is sent again: what onText gets from then on starts the reply over. Without it a reply is asked for again only while onText has been given nothing.
func WithTakeBack(ctx context.Context, takeBack func()) context.Context {
	return context.WithValue(ctx, takeBackKey{}, takeBack)
}

type beforeAgainKey struct{}

// WithBeforeAgain is ctx for a call whose caller answers for each reply that is asked for. before is called with the error of a reply that broke off, before the request is sent again. An error it returns ends the call and is what the call returns.
func WithBeforeAgain(ctx context.Context, before func(brokeOff error) error) context.Context {
	return context.WithValue(ctx, beforeAgainKey{}, before)
}

type retriesKey struct{}

// openRetries is how often a request that got no reply at all is sent again. Asking again for a broken-off reply uses them up too, so the two add up and do not multiply.
func openRetries(ctx context.Context) int {
	if n, ok := ctx.Value(retriesKey{}).(int); ok {
		return n
	}
	return modelMaxRetries
}

// openOptions tells the Anthropic client the same, and only when it differs from what the client was made with.
func openOptions(ctx context.Context) []option.RequestOption {
	if _, ok := ctx.Value(retriesKey{}).(int); !ok {
		return nil
	}
	return []option.RequestOption{option.WithMaxRetries(openRetries(ctx))}
}

// askAgain calls ask, and up to maxAskAgain times more while its reply breaks off. ask must keep nothing of a reply it returns an error for, so that no call of one is ever run.
func askAgain(ctx context.Context, model string, turn Turn, onText func(string), ask func(ctx context.Context, turn Turn, onText func(string)) (*Reply, error)) (*Reply, error) {
	started, passed := time.Now(), false
	var pass func(string)
	if onText != nil {
		pass = func(s string) { passed = true; onText(s) }
	}
	takeBack, _ := ctx.Value(takeBackKey{}).(func())             //nolint:errcheck // nil when there is none
	before, _ := ctx.Value(beforeAgainKey{}).(func(error) error) //nolint:errcheck // nil when there is none
	var broken []TokenUsage
	reply, err := ask(ctx, turn, pass)
	for n := 1; ; n++ {
		var b *brokeOff
		if !errors.As(err, &b) {
			break
		}
		broken = append(broken, b.usage)
		// A reply that took this long to break off leaves no time for others: callers count on a call ending
		if n > maxAskAgain || b.lasting || UnreadableCall(err) || passed && takeBack == nil || time.Since(started) > modelRequestTimeout || !wait(ctx, time.Duration(n)*askAgainWait) {
			break
		}
		if before != nil {
			if stop := before(err); stop != nil {
				err = stop
				break
			}
		}
		if passed {
			takeBack()
			passed = false
		}
		if n == maxAskAgain {
			turn.Text = replyLost + turn.Text
		}
		reply, err = ask(context.WithValue(ctx, retriesKey{}, modelMaxRetries-n), turn, pass)
	}
	if len(broken) == 0 {
		return reply, err
	}
	event := log.Warn().Str("model", model).Int("broke_off", len(broken)).Bool("answered", err == nil)
	if err != nil {
		kind, status := failureKind(err)
		event = event.Str("last_error", kind)
		if status != 0 {
			event = event.Int("status", status)
		}
	}
	event.Msg("The model's server broke its reply off")
	if err != nil {
		return nil, &brokenError{broken: broken, err: err}
	}
	reply.Broken = broken
	return reply, nil
}

// failureKind is what kind of error err is and the status it came with, 0 when there was none, for a log. It leaves out the server's own words, which can repeat what the server was sent.
func failureKind(err error) (string, int) {
	status := 0
	var answered *StatusError
	var claude *anthropic.Error
	if errors.As(err, &answered) {
		status = answered.StatusCode
	} else if errors.As(err, &claude) {
		status = claude.StatusCode
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "stopped", status
	case errors.Is(err, context.DeadlineExceeded):
		return "out of time", status
	case errors.Is(err, ErrContextOverflow):
		return "too long for the model", status
	case errors.Is(err, ErrRateLimited):
		return "busy", status
	case UnreadableCall(err):
		return "unreadable tool call", status
	case errors.Is(err, io.ErrUnexpectedEOF):
		return "cut off", status
	case status != 0:
		return "error from the server", status
	}
	return "connection failed or reply unreadable", status
}

// wait waits for d and reports whether ctx is still good.
func wait(ctx context.Context, d time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(d):
		return ctx.Err() == nil
	}
}

// Send implements Conversation.
func (c *openAIConversation) Send(ctx context.Context, turn Turn) (*Reply, error) {
	return askAgain(ctx, c.model.cfg.Model, turn, nil, func(ctx context.Context, turn Turn, _ func(string)) (*Reply, error) {
		return c.sendOnce(ctx, turn)
	})
}

// SendStream implements Chat.
func (c *openAIConversation) SendStream(ctx context.Context, turn Turn, onText func(string)) (*Reply, error) {
	return askAgain(ctx, c.model.cfg.Model, turn, onText, c.streamOnce)
}

// cutShort is err, the failure to read a reply to its end, as a reply that broke off when the same request may well be answered whole.
func cutShort(err error, usage TokenUsage) error {
	var mismatch *json.UnmarshalTypeError
	// A reply that ran out of time would most likely do so again
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) || errors.Is(err, bufio.ErrTooLong) || errors.As(err, &mismatch) {
		return err
	}
	return &brokeOff{usage: usage, err: err}
}

var errNoEnd = fmt.Errorf("the reply broke off before its end: %w", io.ErrUnexpectedEOF)

// lastingNames are the types and codes of errors that say the request itself is at fault, or will not be served.
var lastingNames = regexp.MustCompile(`(?i)validation|access_?denied|invalid_?(?:request|api_?key|prompt|argument|param|value)|bad_?request|unauthori[sz]ed|authentication|permission|forbidden|not_?found|too_?large|billing|quota|unsupported|content_?filter|policy|safety|refus`)

// lastingError reports whether body, an error sent in the middle of a reply, would come again.
func lastingError(body []byte) bool {
	var e struct {
		Error json.RawMessage `json:"error"`
	}
	var is struct {
		Type any `json:"type"`
		Code any `json:"code"`
	}
	if json.Unmarshal(body, &e) != nil || json.Unmarshal(e.Error, &is) != nil {
		return false
	}
	return slices.ContainsFunc([]any{is.Type, is.Code}, func(v any) bool {
		name := fmt.Sprint(v)
		if code, err := strconv.Atoi(name); err == nil {
			return code >= 400 && code < 500 && code != 408 && code != 409 && code != 425 && code != 429
		}
		return lastingNames.MatchString(name)
	})
}
