package monday

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	defaultBaseURL = "https://api.monday.com/v2"
	// apiVersion pins the GraphQL schema the plugin was written against, so a new monday.com release cannot change a field under it.
	apiVersion       = "2026-10"
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 5
	// maxBackoff bounds one wait for the complexity budget or a rate limit; a longer wait is reported, not slept through.
	maxBackoff = 60 * time.Second
	// defaultBackoff is the wait when monday.com asks for one without saying how long.
	defaultBackoff = 10 * time.Second
)

// missingPermissions is the code of a query that asks for something the token has no scope for.
const missingPermissions = "missingRequiredPermissions"

// apiError is a failed GraphQL call. Its message is monday.com's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Code    string
	Message string
	// Scopes are the permissions monday.com says the token lacks.
	Scopes []string
}

func (e *apiError) Error() string {
	if e.Code == missingPermissions {
		scopes := strings.Join(e.Scopes, " and ")
		if scopes == "" {
			scopes = "boards:read and workspaces:read"
		}
		return "monday.com refused the request. The connection may lack a permission: it needs " + scopes
	}
	if e.Code != "" {
		return fmt.Sprintf("monday.com: %s: %s", e.Code, e.Message)
	}
	return fmt.Sprintf("monday.com: %d %s", e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// budgetCodes are the error codes monday.com answers with when a query was refused before it ran, for the complexity budget or a rate limit, so it is safe to send again after the wait.
var budgetCodes = map[string]bool{
	"ComplexityException":         true,
	"COMPLEXITY_BUDGET_EXHAUSTED": true,
	"RATE_LIMIT_EXCEEDED":         true,
	"Rate Limit Exceeded":         true,
	"IP_RATE_LIMIT_EXCEEDED":      true,
	"maxConcurrencyExceeded":      true,
}

// resetPattern reads the wait out of a complexity message such as "budget remaining 18 out of 1000000 reset in 30 seconds".
var resetPattern = regexp.MustCompile(`reset in (\d+) seconds?`)

type client struct {
	url       string
	token     string
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, base, token, userAgent string) *client {
	if base == "" {
		base = defaultBaseURL
	}
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		url:       base,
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

// gqlError is one entry of a GraphQL errors list.
type gqlError struct {
	Message    string `json:"message"`
	Extensions struct {
		Code           string   `json:"code"`
		RetryInSeconds *int     `json:"retry_in_seconds"`
		RequiredScopes []string `json:"requiredScopes"`
	} `json:"extensions"`
}

// envelope is a GraphQL answer. monday.com sends query errors in errors and older ones, such as ComplexityException, at the top level.
type envelope struct {
	Data         json.RawMessage `json:"data"`
	Errors       []gqlError      `json:"errors"`
	ErrorCode    string          `json:"error_code"`
	ErrorMessage string          `json:"error_message"`
}

// query runs a read and decodes its data into out, waiting out the complexity budget or a rate limit, or a brief outage, before sending it again.
func (c *client) query(ctx context.Context, q string, vars map[string]any, out any) error {
	return c.do(ctx, q, vars, out, true)
}

// mutate runs a change and decodes its data into out. It is sent again only when monday.com refused it for the complexity budget or a rate limit, which it does before running anything; a timeout or an outage may have hidden a change that happened, so those are never retried.
func (c *client) mutate(ctx context.Context, q string, vars map[string]any, out any) error {
	return c.do(ctx, q, vars, out, false)
}

func (c *client) do(ctx context.Context, q string, vars map[string]any, out any, read bool) error {
	for attempt := 0; ; attempt++ {
		data, wait, err := c.send(ctx, q, vars, read)
		if err == nil {
			if out == nil {
				return nil
			}
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("decoding a monday.com answer: %w", err)
			}
			return nil
		}
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Err(err).Msg("monday.com asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// send makes one request and returns its data or an error, with how long to wait before sending it again when it may be retried.
func (c *client) send(ctx context.Context, q string, vars map[string]any, read bool) (json.RawMessage, time.Duration, error) {
	body, err := json.Marshal(map[string]any{"query": q, "variables": vars})
	if err != nil {
		return nil, 0, fmt.Errorf("encoding a monday.com request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("building a monday.com request: %w", err)
	}
	// Personal API tokens and OAuth access tokens both go as the bare Authorization header.
	req.Header.Set("Authorization", c.token)
	req.Header.Set("API-Version", apiVersion)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("calling monday.com: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("reading a monday.com answer: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return nil, 0, fmt.Errorf("reading monday.com: the answer is over %d MiB", maxResponseBytes>>20)
	}

	var env envelope
	decodeErr := json.Unmarshal(raw, &env)
	if decodeErr == nil {
		if wait, e := budgetError(&env, resp); e != nil {
			return nil, wait, e
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
		if decodeErr == nil {
			if m, code := firstMessage(&env); m != "" {
				e.Message, e.Code, e.Scopes = m, code, env.scopes()
			}
		}
		var wait time.Duration
		if read {
			switch resp.StatusCode {
			case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
				wait = waitFor(nil, "", resp)
			}
		}
		return nil, wait, e
	}
	if decodeErr != nil {
		return nil, 0, fmt.Errorf("decoding a monday.com answer: %w", decodeErr)
	}
	// Partial data with errors is still a failure: a field that failed would otherwise arrive empty.
	if m, code := firstMessage(&env); m != "" {
		return nil, 0, &apiError{Status: resp.StatusCode, Code: code, Message: m, Scopes: env.scopes()}
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return nil, 0, errors.New("monday.com answered with no data")
	}
	return env.Data, 0, nil
}

// budgetError returns the error for an answer refused for the complexity budget or a rate limit, with the wait monday.com asked for, or nil.
func budgetError(env *envelope, resp *http.Response) (time.Duration, error) {
	if budgetCodes[env.ErrorCode] {
		msg := capText(oneLine(env.ErrorMessage), maxErrorMessage)
		return waitFor(nil, env.ErrorMessage, resp), &apiError{Status: http.StatusTooManyRequests, Code: env.ErrorCode, Message: msg}
	}
	for _, e := range env.Errors {
		if budgetCodes[e.Extensions.Code] {
			msg := capText(oneLine(e.Message), maxErrorMessage)
			return waitFor(e.Extensions.RetryInSeconds, e.Message, resp), &apiError{Status: http.StatusTooManyRequests, Code: e.Extensions.Code, Message: msg}
		}
	}
	return 0, nil
}

// waitFor is how long to wait before sending again: monday.com's retry_in_seconds, else its Retry-After header, else the reset time in the message, else a default. A wait over maxBackoff is zero, meaning do not retry.
func waitFor(retryIn *int, message string, resp *http.Response) time.Duration {
	wait := defaultBackoff
	switch {
	case retryIn != nil && *retryIn >= 0:
		wait = time.Duration(*retryIn) * time.Second
	case resp != nil && strings.TrimSpace(resp.Header.Get("Retry-After")) != "":
		if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
			wait = time.Duration(s) * time.Second
		}
	default:
		if m := resetPattern.FindStringSubmatch(message); m != nil {
			if s, err := strconv.Atoi(m[1]); err == nil {
				wait = time.Duration(s) * time.Second
			}
		}
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

// scopes are the permissions monday.com says a refused query needs.
func (env *envelope) scopes() []string {
	var out []string
	for _, e := range env.Errors {
		for _, s := range e.Extensions.RequiredScopes {
			if s = capText(oneLine(s), 60); s != "" && !slices.Contains(out, s) && len(out) < 10 {
				out = append(out, s)
			}
		}
	}
	return out
}

func firstMessage(env *envelope) (string, string) {
	if len(env.Errors) > 0 {
		m := capText(oneLine(env.Errors[0].Message), maxErrorMessage)
		if m == "" {
			m = "the query failed"
		}
		return m, env.Errors[0].Extensions.Code
	}
	if env.ErrorMessage != "" || env.ErrorCode != "" {
		m := capText(oneLine(env.ErrorMessage), maxErrorMessage)
		if m == "" {
			m = "the query failed"
		}
		return m, env.ErrorCode
	}
	return "", ""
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

// stripControl drops control characters, so text from monday.com cannot forge log lines.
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
