package clickup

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
	"time"
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	defaultBaseURL   = "https://api.clickup.com/api/v2"
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 5
	// maxBackoff bounds one wait for the rate limit; a longer wait is reported, not slept through.
	maxBackoff = 60 * time.Second
	// defaultBackoff is the wait when ClickUp refuses a request without saying when to send it again.
	defaultBackoff = 10 * time.Second
)

// apiError is a failed call. Its message is ClickUp's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("ClickUp: %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("ClickUp: %d %s", e.Status, e.Message)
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
	token     string
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
	now       func() time.Time
	// resume is when the rate limit window resets after a response said none of it was left; the next request waits for it.
	resume time.Time
}

func newClient(ctx context.Context, base, token, userAgent string) *client {
	if base == "" {
		base = defaultBaseURL
	}
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:      strings.TrimSuffix(base, "/"),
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

// authorization is the Authorization header: a personal token goes bare, as ClickUp asks, and an OAuth access token goes as a bearer token.
func (c *client) authorization() string {
	if strings.HasPrefix(c.token, "pk_") {
		return c.token
	}
	return "Bearer " + c.token
}

// get reads path and decodes the answer into out, waiting out the rate limit or a brief outage before sending it again.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, nil, out, true)
}

// getV3 reads path from version 3 of the API, which alone says who may see a folder or list.
func (c *client) getV3(ctx context.Context, path string, out any) error {
	v3 := *c
	v3.base = strings.TrimSuffix(c.base, "/v2") + "/v3"
	err := v3.get(ctx, path, nil, out)
	c.resume = v3.resume
	return err
}

// write sends a change and decodes the answer into out. It is sent again only when ClickUp refused it for the rate limit, which it does before running anything; a timeout or an outage may have hidden a change that happened, so those are never retried.
func (c *client) write(ctx context.Context, method, path string, body, out any) error {
	return c.do(ctx, method, path, nil, body, out, false)
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any, read bool) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding a ClickUp request: %w", err)
		}
	}
	for attempt := 0; ; attempt++ {
		if wait := c.resume.Sub(c.now()); wait > 0 {
			if wait > maxBackoff {
				return &apiError{Status: http.StatusTooManyRequests, Message: "the rate limit resets in more than a minute"}
			}
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}
		}
		raw, wait, err := c.send(ctx, method, path, query, payload, read)
		if err == nil {
			if out == nil || len(bytes.TrimSpace(raw)) == 0 {
				return nil
			}
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("decoding a ClickUp answer: %w", err)
			}
			return nil
		}
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Err(err).Msg("ClickUp asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// send makes one request and returns its body or an error, with how long to wait before sending it again when it may be retried.
func (c *client) send(ctx context.Context, method, path string, query url.Values, payload []byte, read bool) ([]byte, time.Duration, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, 0, fmt.Errorf("building a ClickUp request: %w", err)
	}
	req.Header.Set("Authorization", c.authorization())
	req.Header.Set("Accept", "application/json")
	// ClickUp's reference marks Content-Type as required on some reads too, so every request carries it.
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("calling ClickUp: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("reading a ClickUp answer: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return nil, 0, fmt.Errorf("reading ClickUp: the answer is over %d MiB", maxResponseBytes>>20)
	}
	reset, hasReset := c.resetAt(resp)
	if hasReset && strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")) == "0" {
		c.resume = reset
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return raw, 0, nil
	}

	e := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	var body2 struct {
		Err   string `json:"err"`
		ECode string `json:"ECODE"`
	}
	if json.Unmarshal(raw, &body2) == nil && body2.Err != "" {
		e.Message, e.Code = capText(oneLine(body2.Err), maxErrorMessage), capText(oneLine(body2.ECode), 64)
	}
	var wait time.Duration
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		// ClickUp refuses a request over the limit before running it, so even a change is safe to send again.
		wait = defaultBackoff
		if hasReset {
			wait = reset.Sub(c.now())
		}
		if wait > maxBackoff {
			wait = 0
		} else {
			wait = max(wait, time.Second)
		}
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		if read {
			wait = defaultBackoff
		}
	}
	return nil, wait, e
}

// resetAt reads X-RateLimit-Reset, the Unix time the rate limit window resets. ClickUp sends seconds; a value in milliseconds is read as such.
func (c *client) resetAt(resp *http.Response) (time.Time, bool) {
	v := strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset"))
	if v == "" {
		return time.Time{}, false
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return time.Time{}, false
	}
	if n > 1e12 {
		return time.UnixMilli(n), true
	}
	return time.Unix(n, 0), true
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

// stripControl drops control characters, so text from ClickUp cannot forge log lines.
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

// flexString decodes a value ClickUp sends as a string or a number, such as an ID or a Unix time in milliseconds.
type flexString string

func (f *flexString) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0 || string(raw) == "null":
		*f = ""
		return nil
	case raw[0] == '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return err
	}
	*f = flexString(n.String())
	return nil
}

// millisDate turns a Unix time in milliseconds into an RFC 3339 date and time in UTC, or "" when it is not one.
func millisDate(s flexString) string {
	n, err := strconv.ParseInt(string(s), 10, 64)
	if err != nil || n <= 0 {
		return ""
	}
	return time.UnixMilli(n).UTC().Format(time.RFC3339)
}
