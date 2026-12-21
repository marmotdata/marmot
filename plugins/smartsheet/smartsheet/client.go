package smartsheet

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
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 5
	// maxBackoff bounds one wait; a longer Retry-After is reported, not slept through.
	maxBackoff = 60 * time.Second
	// firstBackoff is the first wait when Smartsheet refuses a request without saying how long to wait; each retry doubles it, as Smartsheet's rate limiting guide asks.
	firstBackoff = 2 * time.Second
)

// Smartsheet error codes the client acts on, from https://developers.smartsheet.com/api/smartsheet/error-codes.
const (
	errCodeMaintenance = 4001
	errCodeTimeout     = 4002
	errCodeRateLimit   = 4003
	errCodeUnexpected  = 4004
)

// apiError is a failed call. Its message is Smartsheet's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Code    int
	Message string
}

func (e *apiError) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("Smartsheet: %d (error %d): %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("Smartsheet: %d %s", e.Status, e.Message)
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
}

func newClient(ctx context.Context, base, token, userAgent string) *client {
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:      strings.TrimSuffix(base, "/"),
		token:     token,
		userAgent: userAgent,
		http:      h,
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

// get reads path and decodes the answer into out, waiting out the rate limit or a brief outage before sending it again.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, nil, out, true)
}

// write sends a change and decodes the answer into out. It is sent again only when Smartsheet refused it for the rate limit, which it does before running anything; a timeout or an outage may have hidden a change that happened, so those are never retried.
func (c *client) write(ctx context.Context, method, path string, query url.Values, body, out any) error {
	return c.do(ctx, method, path, query, body, out, false)
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any, read bool) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding a Smartsheet request: %w", err)
		}
	}
	backoff := firstBackoff
	for attempt := 0; ; attempt++ {
		raw, wait, err := c.send(ctx, method, path, query, payload, read)
		if err == nil {
			if out == nil || len(bytes.TrimSpace(raw)) == 0 {
				return nil
			}
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("decoding a Smartsheet answer: %w", err)
			}
			return nil
		}
		if wait < 0 || attempt == maxRetries {
			return err
		}
		if wait == 0 {
			wait = backoff
			backoff = min(backoff*2, maxBackoff)
		}
		log.Warn().Dur("wait", wait).Err(err).Msg("Smartsheet asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// send makes one request and returns its body or an error. The duration says whether it may be sent again: negative for never, zero for after the next backoff step and positive for after that long.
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
		return nil, -1, fmt.Errorf("building a Smartsheet request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, -1, fmt.Errorf("calling Smartsheet: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, -1, fmt.Errorf("reading a Smartsheet answer: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return nil, -1, fmt.Errorf("reading Smartsheet: the answer is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return raw, 0, nil
	}

	e := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	var body2 struct {
		ErrorCode int    `json:"errorCode"`
		Message   string `json:"message"`
	}
	if json.Unmarshal(raw, &body2) == nil && (body2.Message != "" || body2.ErrorCode != 0) {
		e.Code = body2.ErrorCode
		if m := capText(oneLine(body2.Message), maxErrorMessage); m != "" {
			e.Message = m
		}
	}
	switch {
	case resp.StatusCode == http.StatusTooManyRequests || e.Code == errCodeRateLimit:
		// Smartsheet refuses a request over the limit before running it, so even a change is safe to send again.
		if d, ok := retryAfter(resp); ok {
			if d > maxBackoff {
				return nil, -1, e
			}
			return nil, max(d, time.Second), e
		}
		return nil, 0, e
	case read && (e.Code == errCodeMaintenance || e.Code == errCodeTimeout || e.Code == errCodeUnexpected ||
		resp.StatusCode == http.StatusBadGateway || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout):
		return nil, 0, e
	}
	return nil, -1, e
}

// retryAfter reads a Retry-After header given in seconds.
func retryAfter(resp *http.Response) (time.Duration, bool) {
	v := strings.TrimSpace(resp.Header.Get("Retry-After"))
	if v == "" {
		return 0, false
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, false
	}
	return time.Duration(n) * time.Second, true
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

// stripControl drops control characters, so text from Smartsheet cannot forge log lines.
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

// id decodes a Smartsheet object ID, sent as a JSON number that may not fit a float64 exactly, or as a string. It keeps the digits as sent.
type id string

func (f *id) UnmarshalJSON(raw []byte) error {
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
		*f = id(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return err
	}
	*f = id(n.String())
	return nil
}

// valid reports whether the ID has the shape of a Smartsheet ID.
func (f id) valid() bool { return idPattern.MatchString(string(f)) }

// number turns an ID into a JSON number for a request body, keeping every digit.
func number(s string) json.Number { return json.Number(s) }

// timestamp decodes a Smartsheet time, sent as an ISO 8601 string or, with numericDates, as Unix milliseconds.
type timestamp struct {
	t  time.Time
	ok bool
}

func (ts *timestamp) UnmarshalJSON(raw []byte) error {
	raw = bytes.TrimSpace(raw)
	*ts = timestamp{}
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return err
		}
		for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05Z0700"} {
			if t, err := time.Parse(layout, s); err == nil {
				*ts = timestamp{t: t.UTC(), ok: true}
				return nil
			}
		}
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil
	}
	if ms, err := n.Int64(); err == nil && ms > 0 {
		*ts = timestamp{t: time.UnixMilli(ms).UTC(), ok: true}
	}
	return nil
}

// rfc3339 formats a time for metadata, or "" when it is not set.
func (ts timestamp) rfc3339() string {
	if !ts.ok {
		return ""
	}
	return ts.t.Format(time.RFC3339)
}
