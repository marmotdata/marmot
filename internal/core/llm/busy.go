package llm

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/anthropics/anthropic-sdk-go/v2/option"
)

// retryWaitBudget bounds how long one call waits, in all, for the server
// to be ready again before retrying. The SDK sleeps for whatever
// Retry-After says, and an LLM gateway that rate limits by the hour asks
// for up to an hour, so a person would watch the assistant think until
// its turn timed out. Past the budget the call fails at once and says how
// long the server asked to wait.
const retryWaitBudget = 10 * time.Second

// maxRetryWait is the longest a single retry may wait, so that every
// retry together stays within retryWaitBudget.
const maxRetryWait = retryWaitBudget / modelMaxRetries

// ErrRateLimited means the model, or the gateway in front of it, is too
// busy to answer now: it answered 429 or 529 and no retry got through.
// The error is a *RateLimitError, which says how long the server asked to
// wait.
var ErrRateLimited = errors.New("the model is busy")

// RateLimitError is a call the model turned away as too busy.
type RateLimitError struct {
	// StatusCode is the HTTP status: 429 (rate limited) or 529
	// (overloaded).
	StatusCode int
	// RetryAfter is the wait the server suggested, from retry-after-ms or
	// Retry-After. Zero means it suggested none.
	RetryAfter time.Duration
	// Err is the error the client returned.
	Err error
}

func (e *RateLimitError) Error() string {
	if e.RetryAfter > 0 {
		return fmt.Sprintf("the model is busy (status %d, retry after %s): %v", e.StatusCode, e.RetryAfter, e.Err)
	}
	return fmt.Sprintf("the model is busy (status %d): %v", e.StatusCode, e.Err)
}

func (e *RateLimitError) Unwrap() error { return e.Err }

// Is makes every RateLimitError match ErrRateLimited.
func (e *RateLimitError) Is(target error) bool { return target == ErrRateLimited }

// RetryAfter is the wait the server suggested when err is ErrRateLimited,
// and whether it suggested one.
func RetryAfter(err error) (time.Duration, bool) {
	var busy *RateLimitError
	if errors.As(err, &busy) && busy.RetryAfter > 0 {
		return busy.RetryAfter, true
	}
	return 0, false
}

func busyStatus(status int) bool {
	return status == http.StatusTooManyRequests || status == 529
}

// capRetryWait stops the SDK retrying a response that asks for a longer
// wait than maxRetryWait. The SDK takes the wait from the same headers and
// would sleep for all of it, with nothing to bound it but the caller's
// context. It obeys x-should-retry over the status, so setting it to false
// ends the call with this response as the error, its status and headers
// kept. A response with no wait, or a short one, retries as before.
func capRetryWait(req *http.Request, next option.MiddlewareNext) (*http.Response, error) {
	res, err := next(req)
	var signIn *FederationError
	if errors.As(err, &signIn) && signIn.StatusCode >= 400 && signIn.StatusCode < 500 && signIn.StatusCode != http.StatusTooManyRequests {
		// The same identity token would be refused again. The SDK reads the header beside an error too, and returns the error
		return &http.Response{StatusCode: signIn.StatusCode, Header: http.Header{"X-Should-Retry": {"false"}}, Body: http.NoBody, Request: req}, err
	}
	if err != nil || res == nil {
		return res, err
	}
	if res.StatusCode < http.StatusBadRequest {
		// A reply that began and is cut off is askAgain's to ask for, which counts it
		res.Header.Set("x-should-retry", "false")
		return res, nil
	}
	if wait, ok := suggestedWait(res.Header, time.Now()); ok && wait > maxRetryWait {
		res.Header.Set("x-should-retry", "false")
	}
	return res, err
}

// suggestedWait reads the wait a response asks for as the SDK does:
// retry-after-ms first, then Retry-After in seconds or as an HTTP date.
func suggestedWait(h http.Header, now time.Time) (time.Duration, bool) {
	if v := h.Get("retry-after-ms"); v != "" {
		if ms, err := strconv.ParseFloat(v, 64); err == nil {
			return max(0, time.Duration(ms*float64(time.Millisecond))), true
		}
	}
	v := h.Get("Retry-After")
	if v == "" {
		return 0, false
	}
	if s, err := strconv.ParseFloat(v, 64); err == nil {
		return max(0, time.Duration(s*float64(time.Second))), true
	}
	if t, err := time.Parse(time.RFC1123, v); err == nil {
		return max(0, t.Sub(now)), true
	}
	return 0, false
}
