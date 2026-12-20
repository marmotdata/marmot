package figma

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
	defaultBaseURL   = "https://api.figma.com"
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait for a rate limit or an unavailable API; a longer wait is reported, not slept through.
	maxBackoff = 60 * time.Second
)

// apiError is a failed REST call. Its message is Figma's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Figma: %d %s", e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// client is a small typed client for the Figma REST API. Figma publishes no Go SDK.
type client struct {
	base      string
	token     string
	oauth     bool
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, base, token string, oauth bool, userAgent string) *client {
	if base == "" {
		base = defaultBaseURL
	}
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:      strings.TrimRight(base, "/"),
		token:     token,
		oauth:     oauth,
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

// get reads one resource into out, retrying after a rate limit or a brief outage.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	for attempt := 0; ; attempt++ {
		status, raw, wait, err := c.send(ctx, http.MethodGet, path, query, nil)
		if err == nil {
			err = errorFor(status, raw)
		}
		if err == nil {
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("decoding a Figma response from %s: %w", path, err)
			}
			return nil
		}
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Str("path", path).Msg("Figma asked to wait, retrying")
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
		return fmt.Errorf("decoding a Figma response from %s: %w", path, err)
	}
	return nil
}

// errorFor turns a non-2xx answer into an apiError carrying Figma's message, which comes as err or as message depending on the endpoint.
func errorFor(status int, raw []byte) error {
	if status >= 200 && status < 300 {
		return nil
	}
	e := &apiError{Status: status, Message: http.StatusText(status)}
	var env struct {
		Err     string `json:"err"`
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &env) == nil {
		msg := env.Err
		if msg == "" {
			msg = env.Message
		}
		if msg = oneLine(msg); msg != "" {
			e.Message = capText(msg, maxErrorMessage)
		}
	}
	return e
}

// send makes one request and returns the status, the body and, for a read Figma asks to retry, how long to wait.
func (c *client) send(ctx context.Context, method, path string, query url.Values, body any) (int, []byte, time.Duration, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, 0, fmt.Errorf("encoding a Figma request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("building a Figma request: %w", err)
	}
	// A personal access token goes in X-Figma-Token; an OAuth access token goes as a bearer token.
	if c.oauth {
		req.Header.Set("Authorization", "Bearer "+c.token)
	} else {
		req.Header.Set("X-Figma-Token", c.token)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("calling Figma: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, nil, 0, fmt.Errorf("reading a Figma response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, nil, 0, fmt.Errorf("reading Figma: the response is over %d MiB", maxResponseBytes>>20)
	}
	return resp.StatusCode, raw, retryWait(resp), nil
}

// retryWait is how long to wait before retrying a read, or zero when it should not be retried. Figma sends Retry-After, in seconds, with a 429.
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

// stripControl drops control characters, so text from Figma cannot forge log lines.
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
