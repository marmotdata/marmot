package discord

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/rs/zerolog/log"
)

const (
	defaultAPI = "https://discord.com/api/v10"
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 8 << 20
	maxErrorMessage  = 300
	requestTimeout   = 30 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer rate limit is reported, not
	// slept through.
	maxBackoff = 60 * time.Second
	userAgent  = "DiscordBot (https://marmotdata.io, 1) marmot-plugin-discord"
)

// apiError is a failed Discord call. Its message is Discord's own, never
// the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Code    int
	Message string
}

func (e *apiError) Error() string {
	if e.Code != 0 {
		return fmt.Sprintf("Discord: %d (code %d) %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("Discord: %d %s", e.Status, e.Message)
}

func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

type client struct {
	api   string
	token string
	http  *http.Client
	sleep func(context.Context, time.Duration) error
}

func newClient(api, token string) *client {
	if api == "" {
		api = defaultAPI
	}
	return &client{
		api:   strings.TrimRight(api, "/"),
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

// call sends one request to the REST API, retrying a rate-limited answer
// after the wait Discord asks for. A rate-limited write was not applied, so
// retrying it cannot post twice.
func (c *client) call(ctx context.Context, method, path string, in, out any) error {
	var body []byte
	if in != nil {
		var err error
		if body, err = json.Marshal(in); err != nil {
			return fmt.Errorf("encoding a Discord request: %w", err)
		}
	}
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, method, path, body, out)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Msg("Discord rate limit, waiting before retrying")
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
	req, err := http.NewRequestWithContext(ctx, method, c.api+path, reader)
	if err != nil {
		return 0, fmt.Errorf("building a Discord request: %w", err)
	}
	req.Header.Set("Authorization", "Bot "+c.token)
	req.Header.Set("User-Agent", userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Discord: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading a Discord response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Discord: the response is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var e struct {
			Code       int     `json:"code"`
			Message    string  `json:"message"`
			RetryAfter float64 `json:"retry_after"`
		}
		_ = json.Unmarshal(raw, &e) // a body that is not JSON leaves the status text
		ae := &apiError{Status: resp.StatusCode, Code: e.Code, Message: http.StatusText(resp.StatusCode)}
		if e.Message != "" {
			ae.Message = capText(stripControl(e.Message), maxErrorMessage)
		}
		return retryWait(resp, e.RetryAfter), ae
	}
	if out == nil || len(raw) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("decoding a Discord response: %w", err)
	}
	return 0, nil
}

// retryWait is how long to wait before retrying a rate-limited request, or
// zero when it should not be retried.
func retryWait(resp *http.Response, retryAfter float64) time.Duration {
	if resp.StatusCode != http.StatusTooManyRequests {
		return 0
	}
	wait := time.Duration(retryAfter * float64(time.Second))
	if wait <= 0 {
		if s, err := strconv.ParseFloat(strings.TrimSpace(resp.Header.Get("Retry-After")), 64); err == nil && s >= 0 {
			wait = time.Duration(s * float64(time.Second))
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

// stripControl drops control characters, so text from Discord cannot forge
// log lines.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}

// oneLine keeps a name or topic on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}
