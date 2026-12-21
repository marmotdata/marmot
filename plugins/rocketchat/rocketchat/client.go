package rocketchat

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

	"github.com/rs/zerolog/log"
)

// Rocket.Chat publishes no Go client, so the plugin has its own small typed client for the handful of REST API endpoints it calls.

const (
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 16 << 20
	maxErrorMessage  = 300
	requestTimeout   = 30 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer rate limit is reported, not slept through.
	maxBackoff = 60 * time.Second
	userAgent  = "marmot-plugin-rocketchat"
)

// apiError is a failed Rocket.Chat call. Its message is Rocket.Chat's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Type    string
	Message string
}

func (e *apiError) Error() string {
	if e.Type != "" {
		return fmt.Sprintf("Rocket.Chat: %d (%s) %s", e.Status, e.Type, e.Message)
	}
	return fmt.Sprintf("Rocket.Chat: %d %s", e.Status, e.Message)
}

func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

type client struct {
	// base is the workspace address followed by /api.
	base   string
	userID string
	token  string
	http   *http.Client
	sleep  func(context.Context, time.Duration) error
	now    func() time.Time
}

func newClient(base, userID, token string) *client {
	return &client{
		base:   strings.TrimRight(base, "/") + "/api",
		userID: userID,
		token:  token,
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
		now: time.Now,
	}
}

// get calls a REST API v1 endpoint, such as /v1/me.
func (c *client) get(ctx context.Context, path string, q url.Values, out any) error {
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	return c.call(ctx, http.MethodGet, path, nil, out)
}

// call sends one request, retrying a rate-limited answer after the wait Rocket.Chat asks for. A rate-limited write was not applied, so retrying it cannot post twice.
func (c *client) call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return fmt.Errorf("encoding a Rocket.Chat request: %w", err)
		}
	}
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, method, path, body, out)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Msg("Rocket.Chat rate limit, waiting before retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (c *client) send(ctx context.Context, method, path string, body []byte, out any) (time.Duration, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return 0, fmt.Errorf("building a Rocket.Chat request: %w", err)
	}
	req.Header.Set("X-User-Id", c.userID)
	req.Header.Set("X-Auth-Token", c.token)
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Rocket.Chat: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading a Rocket.Chat response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Rocket.Chat: the response is over %d MiB", maxResponseBytes>>20)
	}
	var envelope struct {
		Success   *bool  `json:"success"`
		Error     string `json:"error"`
		ErrorType string `json:"errorType"`
		Message   string `json:"message"`
	}
	_ = json.Unmarshal(raw, &envelope) // a body that is not JSON leaves the status text
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || (envelope.Success != nil && !*envelope.Success) {
		status := resp.StatusCode
		if status < 300 {
			// A 200 that says it failed is treated as a bad request.
			status = http.StatusBadRequest
		}
		ae := &apiError{Status: status, Type: oneLine(capText(envelope.ErrorType, 100)), Message: http.StatusText(status)}
		for _, m := range []string{envelope.Error, envelope.Message} {
			if m = capText(oneLine(m), maxErrorMessage); m != "" {
				ae.Message = m
				break
			}
		}
		return c.retryWait(resp), ae
	}
	if out == nil || len(raw) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("decoding a Rocket.Chat response: %w", err)
	}
	return 0, nil
}

// retryWait is how long to wait before retrying a rate-limited request, or zero when it should not be retried. Rocket.Chat's limiter sends X-RateLimit-Reset as the time the window ends, in milliseconds since the epoch; Retry-After in seconds comes from proxies in front of it.
func (c *client) retryWait(resp *http.Response) time.Duration {
	if resp.StatusCode != http.StatusTooManyRequests {
		return 0
	}
	var wait time.Duration
	if s, err := strconv.ParseFloat(strings.TrimSpace(resp.Header.Get("Retry-After")), 64); err == nil && s > 0 {
		wait = time.Duration(s * float64(time.Second))
	} else if r, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")), 10, 64); err == nil && r > 0 {
		switch {
		case r > 1e12: // milliseconds since the epoch
			wait = time.UnixMilli(r).Sub(c.now())
		case r > 1e9: // seconds since the epoch
			wait = time.Unix(r, 0).Sub(c.now())
		default: // seconds from now
			wait = time.Duration(r) * time.Second
		}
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

// stripControl drops control characters, so text from Rocket.Chat cannot forge log lines.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// oneLine keeps a name, topic or description on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}
