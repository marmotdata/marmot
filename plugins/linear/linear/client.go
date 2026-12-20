package linear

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
	defaultEndpoint = "https://api.linear.app/graphql"
	// pageSize is the items asked for per connection. Linear caps the
	// complexity of one query, and an issue with its labels costs more
	// than a team, so pages stay modest.
	pageSize = 50
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait: Linear's limits reset hourly, and a
	// wait that long is reported, not slept through.
	maxBackoff = 60 * time.Second
	// apiKeyPrefix starts every Linear personal API key, which is sent
	// without the Bearer scheme; OAuth access tokens are sent with it.
	apiKeyPrefix = "lin_api_"
)

// apiError is a failed GraphQL call. Its message is Linear's own, never
// the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("Linear: %d %s %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("Linear: %d %s", e.Status, e.Message)
}

type client struct {
	endpoint string
	token    string
	// userAgent names the plugin and, for tools, the task run.
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
}

func newClient(endpoint, token string) *client {
	if endpoint == "" {
		endpoint = defaultEndpoint
	}
	return &client{
		endpoint:  endpoint,
		token:     token,
		userAgent: "marmot-plugin-linear",
		http: &http.Client{
			Timeout:       requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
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

// authorization is the Authorization header: a personal API key goes as
// it is, an OAuth access token with the Bearer scheme.
func (c *client) authorization() string {
	if strings.HasPrefix(c.token, apiKeyPrefix) {
		return c.token
	}
	return "Bearer " + c.token
}

// query runs one GraphQL query and decodes its data into out. Discovery
// only ever queries, so a rate-limited answer is retried after the wait
// Linear asks for.
func (c *client) query(ctx context.Context, query string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": query, "variables": vars})
	if err != nil {
		return fmt.Errorf("encoding a Linear query: %w", err)
	}
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, body, out)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Msg("Linear rate limit, waiting before retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// mutate runs one GraphQL mutation and decodes its data into out. It is sent once and never retried, so a change is never made twice.
func (c *client) mutate(ctx context.Context, mutation string, vars map[string]any, out any) error {
	body, err := json.Marshal(map[string]any{"query": mutation, "variables": vars})
	if err != nil {
		return fmt.Errorf("encoding a Linear mutation: %w", err)
	}
	_, err = c.send(ctx, body, out)
	return err
}

type gqlError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code string `json:"code"`
	} `json:"extensions"`
}

func (c *client) send(ctx context.Context, body []byte, out any) (time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, fmt.Errorf("building a Linear request: %w", err)
	}
	req.Header.Set("Authorization", c.authorization())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Linear: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading a Linear response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Linear: the response is over %d MiB", maxResponseBytes>>20)
	}
	var envelope struct {
		Data   json.RawMessage `json:"data"`
		Errors []gqlError      `json:"errors"`
	}
	_ = json.Unmarshal(raw, &envelope)

	if len(envelope.Errors) > 0 || resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
		if len(envelope.Errors) > 0 {
			e.Code = stripControl(envelope.Errors[0].Extensions.Code)
			e.Message = capText(stripControl(envelope.Errors[0].Message), maxErrorMessage)
		}
		return retryWait(resp, e.Code), e
	}
	if err := json.Unmarshal(envelope.Data, out); err != nil {
		return 0, fmt.Errorf("decoding a Linear response: %w", err)
	}
	return 0, nil
}

// retryWait is how long to wait before retrying a rate-limited query, or
// zero when it should not be retried.
func retryWait(resp *http.Response, code string) time.Duration {
	if resp.StatusCode != http.StatusTooManyRequests && code != "RATELIMITED" {
		return 0
	}
	wait := 10 * time.Second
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
	for n > 0 && !utf8RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// stripControl drops control characters, so text from Linear cannot
// forge log lines.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}
