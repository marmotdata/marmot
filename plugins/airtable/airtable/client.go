package airtable

import (
	"bytes"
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
	defaultBaseURL   = "https://api.airtable.com"
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// minInterval spaces requests out so the plugin stays under Airtable's limit of five requests a second per base.
	minInterval = 200 * time.Millisecond
	// rateLimitWait is how long Airtable asks a client to back off after a 429 when it sends no Retry-After.
	rateLimitWait = 30 * time.Second
	// maxBackoff bounds one wait for a rate limit or an unavailable API; a longer wait is reported, not slept through.
	maxBackoff = 60 * time.Second
	// maxPages bounds how many pages one list may take, so a server that keeps sending an offset cannot loop forever.
	maxPages = 1000
)

// apiError is a failed REST call. Its message is Airtable's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Type    string
	Message string
}

func (e *apiError) Error() string {
	if e.Type != "" && e.Type != e.Message {
		return fmt.Sprintf("Airtable: %d %s: %s", e.Status, e.Type, e.Message)
	}
	return fmt.Sprintf("Airtable: %d %s", e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// client is a small typed client for the Airtable Web API. Airtable publishes no Go SDK.
type client struct {
	base      string
	token     string
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error

	mu   sync.Mutex
	last time.Time
	// interval is minInterval; tests set it to zero.
	interval time.Duration
}

func newClient(ctx context.Context, base, token, userAgent string) *client {
	if base == "" {
		base = defaultBaseURL
	}
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:      strings.TrimRight(base, "/"),
		token:     token,
		userAgent: userAgent,
		http:      h,
		interval:  minInterval,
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

// pace waits until the next request may go, keeping requests at least interval apart.
func (c *client) pace(ctx context.Context) error {
	c.mu.Lock()
	wait := time.Until(c.last.Add(c.interval))
	if wait < 0 {
		wait = 0
	}
	c.last = time.Now().Add(wait)
	c.mu.Unlock()
	if wait == 0 {
		return nil
	}
	return c.sleep(ctx, wait)
}

// get reads one resource into out, retrying after a rate limit or a brief outage.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	for attempt := 0; ; attempt++ {
		status, raw, wait, err := c.send(ctx, http.MethodGet, path, query, nil)
		if err == nil {
			err = errorFor(status, raw)
		}
		if err == nil {
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("decoding an Airtable response from %s: %w", path, err)
			}
			return nil
		}
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Str("path", path).Msg("Airtable asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// write sends one change. Writes are never retried: a timeout may have hidden a change that happened.
func (c *client) write(ctx context.Context, method, path string, body, out any) error {
	status, raw, _, err := c.send(ctx, method, path, nil, body)
	if err != nil {
		return err
	}
	if err := errorFor(status, raw); err != nil {
		return err
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("decoding an Airtable response from %s: %w", path, err)
	}
	return nil
}

// errorFor turns a non-2xx answer into an apiError carrying Airtable's message. Airtable sends the error either as an object with a type and a message or as a bare string.
func errorFor(status int, raw []byte) error {
	if status >= 200 && status < 300 {
		return nil
	}
	e := &apiError{Status: status, Message: http.StatusText(status)}
	var env struct {
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(raw, &env) == nil && len(env.Error) > 0 {
		var obj struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		}
		var s string
		switch {
		case json.Unmarshal(env.Error, &obj) == nil:
			e.Type = capText(oneLine(obj.Type), 100)
			if msg := oneLine(obj.Message); msg != "" {
				e.Message = capText(msg, maxErrorMessage)
			} else if e.Type != "" {
				e.Message = e.Type
			}
		case json.Unmarshal(env.Error, &s) == nil && oneLine(s) != "":
			e.Type = capText(oneLine(s), 100)
			e.Message = e.Type
		}
	}
	return e
}

// send makes one request and returns the status, the body and, for a read Airtable asks to retry, how long to wait.
func (c *client) send(ctx context.Context, method, path string, query url.Values, body any) (int, []byte, time.Duration, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, 0, fmt.Errorf("encoding an Airtable request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("building an Airtable request: %w", err)
	}
	// Personal access tokens and OAuth access tokens are both sent as bearer tokens.
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if err := c.pace(ctx); err != nil {
		return 0, nil, 0, err
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("calling Airtable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, nil, 0, fmt.Errorf("reading an Airtable response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, nil, 0, fmt.Errorf("reading Airtable: the response is over %d MiB", maxResponseBytes>>20)
	}
	return resp.StatusCode, raw, retryWait(resp), nil
}

// retryWait is how long to wait before retrying a read, or zero when it should not be retried. Airtable answers a 429 when a base gets more than five requests a second and asks for 30 seconds of quiet; Retry-After, in seconds, wins when it is sent.
func retryWait(resp *http.Response) time.Duration {
	wait := 5 * time.Second
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		wait = rateLimitWait
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0
	}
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

// stripControl drops control characters, so text from Airtable cannot forge log lines.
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
