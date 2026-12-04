package notion

import (
	"bytes"
	"context"
	"encoding/json"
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
	defaultBaseURL = "https://api.notion.com"
	// apiVersion is the Notion-Version every request sends. 2026-12-01
	// returns only the title of a page from search, which is all discovery
	// reads, and serves page content as markdown.
	apiVersion = "2026-12-01"
	pageSize   = 100
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	// maxRetries and maxBackoff bound how long a request waits out a rate
	// limit: Notion asks for a wait in seconds, and one over a minute is
	// reported rather than slept through.
	maxRetries = 4
	maxBackoff = 60 * time.Second
)

// apiError is a Notion response outside 2xx. Its message is Notion's own,
// never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Method  string
	Path    string
	Code    string
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Notion %s %s: %d %s %s", e.Method, e.Path, e.Status, e.Code, e.Message)
}

// client is a small typed wrapper over the Notion REST API.
type client struct {
	base  string
	token string
	http  *http.Client
	// sleep waits between retries; tests replace it.
	sleep func(context.Context, time.Duration) error
}

func newClient(base, token string) *client {
	if base == "" {
		base = defaultBaseURL
	}
	return &client{
		base:  strings.TrimRight(base, "/"),
		token: token,
		http: &http.Client{
			Timeout: requestTimeout,
			// Nothing the plugin calls should redirect, and following one
			// to another host would be pointless without the token.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		sleep: sleepContext,
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// do sends one request and decodes the JSON response into out. Every
// call the plugin makes is a read (search is a POST, but changes
// nothing), so a rate-limited or overloaded answer is retried after the
// wait Notion asks for.
func (c *client) do(ctx context.Context, method, path string, body, out any) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding the request to %s: %w", path, err)
		}
	}
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, method, path, data, out)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Str("path", path).Dur("wait", wait).Msg("Notion rate limit, waiting before retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// retryWait is how long a turned-away request should wait, or zero when
// it should not be retried. 429 is a rate limit and 529 an overload;
// Notion handles both with Retry-After in seconds.
func retryWait(resp *http.Response) time.Duration {
	if resp.StatusCode != http.StatusTooManyRequests && resp.StatusCode != 529 {
		return 0
	}
	wait := 2 * time.Second
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

func (c *client) send(ctx context.Context, method, path string, data []byte, out any) (time.Duration, error) {
	var reader io.Reader
	if data != nil {
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return 0, fmt.Errorf("building the request to %s: %w", path, err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Notion-Version", apiVersion)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "marmot-plugin-notion")
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Notion %s %s: %w", method, path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		var msg struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(raw, &msg)
		if msg.Message == "" {
			msg.Message = http.StatusText(resp.StatusCode)
		}
		return retryWait(resp), &apiError{
			Status: resp.StatusCode, Method: method, Path: path,
			Code: stripControl(msg.Code), Message: capText(stripControl(msg.Message), maxErrorMessage),
		}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading Notion %s %s: %w", method, path, err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Notion %s %s: the response is over %d MiB", method, path, maxResponseBytes>>20)
	}
	if out == nil {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("decoding Notion %s %s: %w", method, path, err)
	}
	return 0, nil
}

// capText cuts s to at most n bytes without splitting a character.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// stripControl drops control characters, so text from Notion cannot
// forge log lines.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}
