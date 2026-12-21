package mattermost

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

// The plugin calls a handful of REST API v4 endpoints, so it has its own small typed client: Mattermost's Go client, the model package, brings in more than two hundred modules, among them a second copy of go-plugin, for the ten calls made here.

const (
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 16 << 20
	maxErrorMessage  = 300
	requestTimeout   = 30 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer rate limit is reported, not slept through.
	maxBackoff = 60 * time.Second
	userAgent  = "marmot-plugin-mattermost"
)

// apiError is a failed Mattermost call. Its message is Mattermost's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	ID      string
	Message string
}

func (e *apiError) Error() string {
	if e.ID != "" {
		return fmt.Sprintf("Mattermost: %d (%s) %s", e.Status, e.ID, e.Message)
	}
	return fmt.Sprintf("Mattermost: %d %s", e.Status, e.Message)
}

func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

type client struct {
	base  string
	token string
	http  *http.Client
	sleep func(context.Context, time.Duration) error
}

func newClient(base, token string) *client {
	return &client{
		base:  strings.TrimRight(base, "/") + "/api/v4",
		token: token,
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
	return c.call(ctx, http.MethodGet, path, nil, out)
}

// call sends one request, retrying a rate-limited answer after the wait Mattermost asks for. A rate-limited write was not applied, so retrying it cannot post twice.
func (c *client) call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return fmt.Errorf("encoding a Mattermost request: %w", err)
		}
	}
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, method, path, body, out)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Msg("Mattermost rate limit, waiting before retrying")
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
		return 0, fmt.Errorf("building a Mattermost request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", userAgent)
	// Mattermost refuses a token-authenticated write without it, as a CSRF guard.
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Mattermost: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading a Mattermost response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Mattermost: the response is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var e struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &e) // a body that is not JSON leaves the status text
		ae := &apiError{Status: resp.StatusCode, ID: oneLine(capText(e.ID, 100)), Message: http.StatusText(resp.StatusCode)}
		if e.Message != "" {
			ae.Message = capText(oneLine(e.Message), maxErrorMessage)
		}
		return retryWait(resp), ae
	}
	if out == nil || len(raw) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("decoding a Mattermost response: %w", err)
	}
	return 0, nil
}

// retryWait is how long to wait before retrying a rate-limited request, or zero when it should not be retried. Mattermost's limiter sends X-Ratelimit-Reset in seconds, and Retry-After behind some proxies.
func retryWait(resp *http.Response) time.Duration {
	if resp.StatusCode != http.StatusTooManyRequests {
		return 0
	}
	var wait time.Duration
	for _, h := range []string{"Retry-After", "X-Ratelimit-Reset"} {
		if s, err := strconv.ParseFloat(strings.TrimSpace(resp.Header.Get(h)), 64); err == nil && s > 0 {
			wait = time.Duration(s * float64(time.Second))
			break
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

// stripControl drops control characters, so text from Mattermost cannot forge log lines.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// oneLine keeps a name, purpose or header on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}
