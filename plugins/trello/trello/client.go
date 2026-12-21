package trello

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	defaultBaseURL   = "https://api.trello.com/1"
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 5
	// maxBackoff bounds one wait for a rate limit; a longer wait is reported, not slept through.
	maxBackoff = 60 * time.Second
	// defaultBackoff is the wait after a 429 that names none: Trello counts requests over a 10-second window.
	defaultBackoff = 10 * time.Second
)

// apiError is a failed call. Its message is Trello's own answer, never the request, so neither the key nor the token can end up in it; both travel only in the Authorization header.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("trello: %d %s", e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

type client struct {
	base      string
	auth      string
	token     string
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
	now       func() time.Time

	mu sync.Mutex
	// pauseUntil holds back the next request after Trello said a rate-limit window has no requests left.
	pauseUntil time.Time
}

func newClient(ctx context.Context, base, key, token, userAgent string) *client {
	if base == "" {
		base = defaultBaseURL
	}
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base: strings.TrimRight(base, "/"),
		// The OAuth header form keeps the key and token out of every URL, so neither reaches a proxy log or an error message.
		auth:      fmt.Sprintf(`OAuth oauth_consumer_key="%s", oauth_token="%s"`, key, token),
		token:     token,
		userAgent: userAgent,
		http:      h,
		now:       time.Now,
		sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}
}

// get reads a resource into out, waiting out a rate limit or a brief outage before asking again.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, out)
}

// write makes a change and decodes the answer into out. It is sent again only after a 429, which Trello answers before doing anything; a timeout or an outage may have hidden a change that happened, so those are never retried.
func (c *client) write(ctx context.Context, method, path string, query url.Values, out any) error {
	return c.do(ctx, method, path, query, out)
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, out any) error {
	for attempt := 0; ; attempt++ {
		raw, wait, err := c.send(ctx, method, path, query)
		if err == nil {
			if out == nil {
				return nil
			}
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("decoding a Trello answer: %w", err)
			}
			return nil
		}
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Err(err).Msg("Trello asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (c *client) holdBack(ctx context.Context) error {
	c.mu.Lock()
	wait := c.pauseUntil.Sub(c.now())
	c.mu.Unlock()
	if wait <= 0 {
		return nil
	}
	return c.sleep(ctx, min(wait, maxBackoff))
}

// noteLimits reads Trello's rate-limit headers and, when a window has no requests left, holds back the next request until it resets.
func (c *client) noteLimits(h http.Header) {
	for _, scope := range []string{"Token", "Key"} {
		remaining := strings.TrimSpace(h.Get("X-Rate-Limit-Api-" + scope + "-Remaining"))
		if remaining != "0" {
			continue
		}
		interval := defaultBackoff
		if ms, err := strconv.Atoi(strings.TrimSpace(h.Get("X-Rate-Limit-Api-" + scope + "-Interval-Ms"))); err == nil && ms > 0 {
			interval = min(time.Duration(ms)*time.Millisecond, maxBackoff)
		}
		c.mu.Lock()
		if until := c.now().Add(interval); until.After(c.pauseUntil) {
			c.pauseUntil = until
		}
		c.mu.Unlock()
	}
}

// send makes one request and returns its body or an error, with how long to wait before sending it again when it may be retried.
func (c *client) send(ctx context.Context, method, path string, query url.Values) ([]byte, time.Duration, error) {
	if err := c.holdBack(ctx); err != nil {
		return nil, 0, err
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("building a Trello request: %w", err)
	}
	req.Header.Set("Authorization", c.auth)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("calling Trello: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	c.noteLimits(resp.Header)
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("reading a Trello answer: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return nil, 0, fmt.Errorf("reading Trello: the answer is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return raw, 0, nil
	}
	e := &apiError{Status: resp.StatusCode, Message: errorMessage(raw, resp.StatusCode)}
	var wait time.Duration
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		wait = waitFor(resp)
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		if method == http.MethodGet {
			wait = waitFor(resp)
		}
	}
	return nil, wait, e
}

// errorMessage reads Trello's error: a JSON object with a message, or plain text such as "invalid token".
func errorMessage(raw []byte, status int) string {
	var body struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	msg := ""
	if json.Unmarshal(raw, &body) == nil {
		msg = body.Message
		if msg == "" {
			msg = body.Error
		}
	} else if utf8.Valid(raw) {
		msg = string(raw)
	}
	msg = capText(oneLine(msg), maxErrorMessage)
	if msg == "" {
		msg = http.StatusText(status)
	}
	return msg
}

// waitFor is how long to wait before sending again: the Retry-After header, else Trello's 10-second window. A wait over maxBackoff is zero, meaning do not retry.
func waitFor(resp *http.Response) time.Duration {
	wait := defaultBackoff
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

// capText cuts s to at most n bytes without splitting a character.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// stripControl drops control characters, so text from Trello cannot forge log lines.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// oneLine keeps a name on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}

// pathID escapes an ID or name for a URL path.
func pathID(s string) string {
	return url.PathEscape(s)
}
