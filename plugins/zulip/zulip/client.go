package zulip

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
	"time"
	"unicode"

	"github.com/rs/zerolog/log"
)

// Zulip publishes official clients for Python and JavaScript only, so the plugin has its own small typed client for the handful of REST API v1 endpoints it calls.

const (
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 16 << 20
	maxErrorMessage  = 300
	requestTimeout   = 30 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer rate limit is reported, not slept through.
	maxBackoff = 60 * time.Second
	userAgent  = "marmot-plugin-zulip"
)

// apiError is a failed Zulip call. Its message is Zulip's own, never the request, so the API key cannot end up in it.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("Zulip: %d (%s) %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("Zulip: %d %s", e.Status, e.Message)
}

func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

func apiErrorOf(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	return nil
}

type client struct {
	base   string
	email  string
	apiKey string
	http   *http.Client
	sleep  func(context.Context, time.Duration) error
}

func newClient(base, email, apiKey string) *client {
	return &client{
		base:   strings.TrimRight(base, "/") + "/api/v1",
		email:  email,
		apiKey: apiKey,
		http: &http.Client{
			Timeout:       requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		sleep: func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		},
	}
}

func (c *client) get(ctx context.Context, path string, q url.Values, out any) error {
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return c.call(ctx, http.MethodGet, path, nil, nil, out)
}

// call sends one request, retrying a rate-limited answer after the wait Zulip asks for. A rate-limited write was not applied, so retrying it cannot post twice, and posts also carry an Idempotency-Key in headers.
func (c *client) call(ctx context.Context, method, path string, form url.Values, headers map[string]string, out any) error {
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, method, path, form, headers, out)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Msg("Zulip rate limit, waiting before retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (c *client) send(ctx context.Context, method, path string, form url.Values, headers map[string]string, out any) (time.Duration, error) {
	var reader io.Reader
	if form != nil {
		reader = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return 0, fmt.Errorf("building a Zulip request: %w", err)
	}
	req.SetBasicAuth(c.email, c.apiKey)
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Zulip: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading a Zulip response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Zulip: the response is over %d MiB", maxResponseBytes>>20)
	}
	var e struct {
		Result     string   `json:"result"`
		Msg        string   `json:"msg"`
		Code       string   `json:"code"`
		RetryAfter *float64 `json:"retry-after"`
	}
	_ = json.Unmarshal(raw, &e) // a body that is not JSON leaves the status text
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || e.Result == "error" {
		ae := &apiError{Status: resp.StatusCode, Code: oneLine(capText(e.Code, 100)), Message: http.StatusText(resp.StatusCode)}
		if e.Msg != "" {
			ae.Message = capText(oneLine(e.Msg), maxErrorMessage)
		}
		return retryWait(resp, e.RetryAfter), ae
	}
	if out == nil || len(raw) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("decoding a Zulip response: %w", err)
	}
	return 0, nil
}

// retryWait is how long to wait before retrying a rate-limited request, or zero when it should not be retried. Zulip sends the wait in seconds in the Retry-After header and in the body's retry-after.
func retryWait(resp *http.Response, body *float64) time.Duration {
	if resp.StatusCode != http.StatusTooManyRequests {
		return 0
	}
	var wait time.Duration
	if s, err := strconv.ParseFloat(strings.TrimSpace(resp.Header.Get("Retry-After")), 64); err == nil && s > 0 {
		wait = time.Duration(s * float64(time.Second))
	} else if body != nil && *body > 0 {
		wait = time.Duration(*body * float64(time.Second))
	}
	if wait <= 0 {
		wait = time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return wait
}

// capText cuts s to at most n bytes without splitting a character.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// stripControl drops control characters, so text from Zulip cannot forge log lines.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// oneLine keeps a name or description on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}
