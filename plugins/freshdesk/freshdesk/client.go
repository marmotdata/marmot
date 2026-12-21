package freshdesk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// pageSize is how many records one page asks for, the most Freshdesk allows.
	pageSize = 100
	// maxPages bounds one list, so a link header that never ends cannot keep a run going for ever.
	maxPages         = 2000
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait for a rate limit or an unavailable account; a longer Retry-After fails the call.
	maxBackoff = 60 * time.Second
	// windowPause is how long to hold off when Freshdesk says the minute's calls are used up and gives no window end.
	windowPause = 60 * time.Second
)

// apiError is a failed REST call. Its message is Freshdesk's own, never the request, so the API key cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Freshdesk: %d %s", e.Status, e.Message)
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
	apiKey    string
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
	now       func() time.Time
	// pauseUntil is when the next call may go, after Freshdesk said the rate limit window is used up.
	pauseUntil time.Time
}

func newClient(ctx context.Context, apiKey, userAgent string) *client {
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	// A redirect could carry the API key to another host, so none is followed.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		apiKey:    apiKey,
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

func endpoint(base *url.URL, path string, q url.Values) *url.URL {
	u := *base
	u.Path = path
	u.RawQuery = ""
	if len(q) > 0 {
		u.RawQuery = q.Encode()
	}
	return &u
}

// nextLink finds the rel="next" address in a Link header, such as <https://acme.freshdesk.com/api/v2/groups?page=2&per_page=100>; rel="next".
var nextLink = regexp.MustCompile(`<\s*([^>]+?)\s*>\s*;\s*rel="?next"?`)

// list reads every page of a list endpoint, passing each record to each. The records are the response itself, an array, or the array under key when key is set. A paged list asks for pageSize records a page and follows the Link header's next page, which must stay on the same host and path.
func (c *client) list(ctx context.Context, base *url.URL, path, key string, q url.Values, paged bool, each func(json.RawMessage) error) error {
	if q == nil {
		q = url.Values{}
	}
	if paged {
		q.Set("per_page", strconv.Itoa(pageSize))
		q.Set("page", "1")
	}
	next := endpoint(base, path, q)
	for n := 0; next != nil; n++ {
		if n == maxPages {
			return fmt.Errorf("listing %s: more than %d pages", path, maxPages)
		}
		var raw json.RawMessage
		header, err := c.getWithHeader(ctx, next, &raw)
		if err != nil {
			return err
		}
		if key != "" {
			var env map[string]json.RawMessage
			if err := json.Unmarshal(raw, &env); err != nil {
				return fmt.Errorf("decoding %s: %w", path, err)
			}
			raw = env[key]
		}
		var records []json.RawMessage
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &records); err != nil {
				return fmt.Errorf("decoding %s: %w", path, err)
			}
		}
		for _, r := range records {
			if err := each(r); err != nil {
				return err
			}
		}
		next = nil
		if !paged {
			continue
		}
		if m := nextLink.FindStringSubmatch(header.Get("Link")); m != nil {
			u, err := base.Parse(m[1])
			if err != nil || u.Scheme != base.Scheme || u.Host != base.Host || u.Path != path {
				return fmt.Errorf("listing %s: Freshdesk's next page points elsewhere", path)
			}
			next = u
		}
	}
	return nil
}

// listAll decodes every record of a list into T.
func listAll[T any](ctx context.Context, c *client, base *url.URL, path, key string, q url.Values, paged bool) ([]T, error) {
	var out []T
	err := c.list(ctx, base, path, key, q, paged, func(raw json.RawMessage) error {
		var v T
		if err := json.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("decoding %s: %w", path, err)
		}
		out = append(out, v)
		return nil
	})
	return out, err
}

// get reads one resource.
func (c *client) get(ctx context.Context, u *url.URL, out any) error {
	_, err := c.getWithHeader(ctx, u, out)
	return err
}

// getWithHeader reads one resource and returns the response headers. Reads are retried after a rate limit or a brief outage.
func (c *client) getWithHeader(ctx context.Context, u *url.URL, out any) (http.Header, error) {
	for attempt := 0; ; attempt++ {
		header, wait, err := c.send(ctx, http.MethodGet, u, nil, out)
		if wait <= 0 || attempt == maxRetries {
			return header, err
		}
		log.Warn().Dur("wait", wait).Str("path", u.Path).Msg("Freshdesk asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// write sends one change. Writes are never retried: a timeout may have hidden a change that happened.
func (c *client) write(ctx context.Context, method string, u *url.URL, body, out any) error {
	_, _, err := c.send(ctx, method, u, body, out)
	return err
}

func (c *client) send(ctx context.Context, method string, u *url.URL, body, out any) (http.Header, time.Duration, error) {
	if wait := c.pauseUntil.Sub(c.now()); wait > 0 {
		log.Info().Dur("wait", wait).Msg("Freshdesk's rate limit window is used up, waiting")
		if err := c.sleep(ctx, wait); err != nil {
			return nil, 0, err
		}
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, 0, fmt.Errorf("encoding a Freshdesk request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return nil, 0, fmt.Errorf("building a Freshdesk request: %w", err)
	}
	// The API key signs in as the username; Freshdesk ignores the password, which is conventionally X.
	req.SetBasicAuth(c.apiKey, "X")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("calling Freshdesk: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	c.notePause(resp)

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("reading a Freshdesk response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return nil, 0, fmt.Errorf("reading Freshdesk: the response is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.Header, retryWait(resp), &apiError{Status: resp.StatusCode, Message: errorMessage(resp.StatusCode, raw)}
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return resp.Header, 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return nil, 0, fmt.Errorf("decoding a Freshdesk response: %w", err)
	}
	return resp.Header, 0, nil
}

// notePause reads the rate limit headers Freshdesk sends with every response. When the remaining calls of the window reach zero, the next call waits for the window to end: until X-RateLimit-Account-Window-End-At when it is sent, else a minute, Freshdesk's window.
func (c *client) notePause(resp *http.Response) {
	remaining := firstNonEmpty(resp.Header.Get("X-RateLimit-Account-Remaining"), resp.Header.Get("X-RateLimit-Remaining"))
	n, err := strconv.ParseFloat(strings.TrimSpace(remaining), 64)
	if err != nil || n > 0 {
		return
	}
	now := c.now()
	until := now.Add(windowPause)
	if end, err := time.Parse(time.RFC3339, strings.TrimSpace(resp.Header.Get("X-RateLimit-Account-Window-End-At"))); err == nil && end.After(now) && end.Sub(now) <= maxBackoff {
		until = end
	}
	c.pauseUntil = until
}

// errorMessage reads Freshdesk's error body: {"description": "...", "errors": [{"field": "...", "message": "...", "code": "..."}]}, or {"code": "...", "message": "..."} for a sign-in or access failure.
func errorMessage(status int, raw []byte) string {
	var env struct {
		Description string `json:"description"`
		Code        string `json:"code"`
		Message     string `json:"message"`
		Errors      []struct {
			Field   string `json:"field"`
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"errors"`
	}
	var parts []string
	if json.Unmarshal(raw, &env) == nil {
		parts = append(parts, env.Description, env.Message)
		for i, e := range env.Errors {
			if i == 3 {
				break
			}
			s := e.Message
			if e.Field != "" {
				s = e.Field + ": " + s
			}
			parts = append(parts, s)
		}
		if len(parts) == 2 && env.Code != "" {
			parts = append(parts, env.Code)
		}
	}
	msg := oneLine(strings.Join(parts, " "))
	if msg == "" {
		msg = http.StatusText(status)
	}
	return capText(msg, maxErrorMessage)
}

// retryWait is how long to wait before retrying a read, or zero when it should not be retried. Freshdesk sends Retry-After, in seconds, with a 429.
func retryWait(resp *http.Response) time.Duration {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0
	}
	wait := 5 * time.Second
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}
