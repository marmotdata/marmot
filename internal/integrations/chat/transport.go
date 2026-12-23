package chat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

var (
	// ErrFatal marks an error that retrying soon cannot fix, such as refused credentials.
	ErrFatal = errors.New("refused by the platform")
	// ErrGone means the message or the channel is no longer there for the bot.
	ErrGone = errors.New("the message or channel is no longer there")
	// ErrNoChannelList means the platform cannot list the channels a bot is in. A ChannelWatcher learns of them as the bot is added.
	ErrNoChannelList = errors.New("the platform does not list the channels a bot is in")
	// ErrUnreachable means a request got no answer. The platform may or may not have acted on it.
	ErrUnreachable = errors.New("the platform did not answer")
	// ErrTooLong means an answer is longer than a platform's answers are read. Asking for less may help.
	ErrTooLong = errors.New("the platform's answer is too long")
)

// RateLimitedError means the platform refused a request for now and did not act on it.
type RateLimitedError struct {
	// After is how long the platform asked to wait.
	After time.Duration
}

func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("the platform asked to wait %s", e.After.Round(time.Second))
}

// RateLimited returns how long err asks to wait, when a rate limit is what it is.
func RateLimited(err error) (time.Duration, bool) {
	var e *RateLimitedError
	if errors.As(err, &e) {
		return e.After, true
	}
	return 0, false
}

// Retry calls f until it does something other than ask to wait, waiting as long as asked each time and for within in all. A wait that would take longer is not started, and the rate limit is returned.
func Retry(ctx context.Context, within time.Duration, f func(context.Context) error) error {
	for left := within; ; {
		err := f(ctx)
		after, limited := RateLimited(err)
		if !limited {
			return err
		}
		after = max(after, 100*time.Millisecond)
		if after > left {
			return err
		}
		left -= after
		if serr := Sleep(ctx, after); serr != nil {
			return serr
		}
	}
}

// Sleep waits for d or until ctx ends.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Conn is a websocket as the platforms use it, so tests can stand in a fake gateway.
type Conn interface {
	// Read returns the next text message. It fails with a *CloseError when the other end closed the connection.
	Read() ([]byte, error)
	Write(data []byte) error
	// Close closes with a status code: 1000 ends a session, and anything else keeps a Discord session resumable.
	Close(code int) error
}

// Dialer opens a websocket.
type Dialer func(ctx context.Context, url string) (Conn, error)

// CloseError is the code and reason the other end closed with.
type CloseError struct {
	Code   int
	Reason string
}

func (e *CloseError) Error() string {
	return fmt.Sprintf("connection closed with code %d: %s", e.Code, e.Reason)
}

// maxFrame bounds one message from a gateway.
const maxFrame = 4 << 20

// DialWebsocket is the real Dialer.
func DialWebsocket(ctx context.Context, url string) (Conn, error) {
	d := websocket.Dialer{HandshakeTimeout: 15 * time.Second, Proxy: http.ProxyFromEnvironment}
	c, resp, err := d.DialContext(ctx, url, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close() // the handshake response has nothing more to say
	}
	if err != nil {
		// The address can carry a ticket, so it stays out of the error.
		return nil, errors.New("opening the websocket failed")
	}
	c.SetReadLimit(maxFrame)
	return &wsConn{c: c}, nil
}

type wsConn struct {
	c  *websocket.Conn
	mu sync.Mutex
}

func (w *wsConn) Read() ([]byte, error) {
	_, data, err := w.c.ReadMessage()
	var ce *websocket.CloseError
	if errors.As(err, &ce) {
		return nil, &CloseError{Code: ce.Code, Reason: ce.Text}
	}
	return data, err
}

func (w *wsConn) Write(data []byte) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	_ = w.c.SetWriteDeadline(time.Now().Add(10 * time.Second)) // a deadline that fails to set leaves the default, no deadline
	return w.c.WriteMessage(websocket.TextMessage, data)
}

func (w *wsConn) Close(code int) error {
	// WriteControl may run beside a write, so a write that hangs does not hold up closing.
	_ = w.c.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, ""), time.Now().Add(time.Second)) // best effort: the socket closes below either way
	return w.c.Close()
}

// TokenKey is a stable key for a token that does not reveal it, for grouping connections that share a listener.
func TokenKey(provider, token string) string {
	sum := sha256.Sum256([]byte(token))
	return provider + ":" + hex.EncodeToString(sum[:8])
}

// APIError is a refusal from a platform's web API. It never carries the request, which holds the token.
type APIError struct {
	Provider string
	Status   int
	// Code is the platform's own word or sentence for it.
	Code string
}

func (e *APIError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("%s refused the request (%d): %s", e.Provider, e.Status, e.Code)
	}
	return fmt.Sprintf("%s refused the request (%d)", e.Provider, e.Status)
}

// Is makes a refusal of the credentials match ErrFatal.
func (e *APIError) Is(target error) bool { return target == ErrFatal && e.Unauthorized() }

// Unauthorized reports whether the platform refused the credentials.
func (e *APIError) Unauthorized() bool { return e.Status == http.StatusUnauthorized }

const (
	maxRetryAfter = time.Hour
	maxBody       = 2 << 20
)

// HTTPClient returns a client for a platform's web API. It follows no redirect: a redirect would carry the address it came from, which for some platforms holds the token, to wherever it leads.
func HTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// Do sends a request and returns the status and the body. A 429 is a *RateLimitedError with what its Retry-After header asks for. No error names the address, which can hold a token.
func Do(ctx context.Context, client *http.Client, req *http.Request) (int, []byte, error) {
	resp, err := client.Do(req.WithContext(ctx)) //nolint:gosec // G704: the address is the platform's own, never from a message
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, ErrUnreachable
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	_ = resp.Body.Close() // fully read; a close error changes nothing
	if err != nil {
		if ctx.Err() != nil {
			return 0, nil, ctx.Err()
		}
		return 0, nil, fmt.Errorf("%w in full", ErrUnreachable)
	}
	if len(body) > maxBody {
		return 0, nil, ErrTooLong
	}
	if resp.StatusCode == http.StatusTooManyRequests {
		return resp.StatusCode, body, &RateLimitedError{After: RetryAfter(resp.Header.Get("Retry-After"))}
	}
	return resp.StatusCode, body, nil
}

// RetryAfter reads a Retry-After header in seconds, which may be a fraction, bounded so that a misbehaving answer cannot stall anything for long.
func RetryAfter(v string) time.Duration {
	secs, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
	if err != nil || math.IsNaN(secs) || secs <= 0 {
		return time.Second
	}
	if secs > maxRetryAfter.Seconds() {
		return maxRetryAfter
	}
	return time.Duration(secs * float64(time.Second))
}

// Truncate shortens s to at most n runes, marking the cut.
func Truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	if n <= 1 {
		return string(r[:max(n, 0)])
	}
	return string(r[:n-1]) + "…"
}
