package wikijs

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

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// maxRetries bounds the retries of a rate-limited or overloaded read.
	maxRetries = 4
	// maxRetryWait caps one wait, whatever Retry-After asks for.
	maxRetryWait = 60 * time.Second
	// maxBody bounds one response: a batch of pages with their text.
	maxBody        = 32 << 20
	requestTimeout = 2 * time.Minute
	userAgentBase  = "marmot-plugin-wikijs/1"
)

// Wiki.js error codes the plugin acts on, from server/helpers/error.js.
const (
	codeAuthRequired = 1019
	codePageNotFound = 6003
	codeDuplicate    = 6002
	codeIllegalPath  = 6005
)

// httpError is an HTTP status outside 2xx from the GraphQL endpoint.
type httpError struct {
	Status  int
	Message string
}

func (e *httpError) Error() string {
	msg := fmt.Sprintf("Wiki.js answered %d", e.Status)
	if e.Message != "" {
		msg += ": " + e.Message
	}
	return msg
}

// gqlError is one entry of a GraphQL errors list. Only the message and Wiki.js's own error code are kept; the stack trace Wiki.js adds is dropped.
type gqlError struct {
	Message    string `json:"message"`
	Extensions struct {
		Exception struct {
			Code int `json:"code"`
		} `json:"exception"`
	} `json:"extensions"`
}

// graphQLErrors is a GraphQL answer that carried errors.
type graphQLErrors []gqlError

func (e graphQLErrors) Error() string {
	var parts []string
	for _, x := range e {
		parts = append(parts, capText(oneLine(x.Message), 300))
	}
	return "Wiki.js refused the request: " + strings.Join(parts, "; ")
}

// resultError is a mutation whose responseResult did not succeed.
type resultError struct {
	Code    int
	Message string
}

func (e *resultError) Error() string {
	return fmt.Sprintf("Wiki.js refused the change: %s (%d)", capText(oneLine(e.Message), 300), e.Code)
}

// errorCode is the Wiki.js error code an error carries, or 0.
func errorCode(err error) int {
	var r *resultError
	if errors.As(err, &r) {
		return r.Code
	}
	var g graphQLErrors
	if errors.As(err, &g) {
		for _, x := range g {
			if x.Extensions.Exception.Code != 0 {
				return x.Extensions.Exception.Code
			}
		}
	}
	return 0
}

// forbidden says whether Wiki.js refused for want of a permission: its auth directive answers Forbidden or Unauthorized, and page checks with a *Forbidden error code from 6007 to 6013.
func forbidden(err error) bool {
	var h *httpError
	if errors.As(err, &h) && (h.Status == http.StatusUnauthorized || h.Status == http.StatusForbidden) {
		return true
	}
	if c := errorCode(err); c == codeAuthRequired || (c >= 6007 && c <= 6013) {
		return true
	}
	var g graphQLErrors
	if errors.As(err, &g) {
		for _, x := range g {
			if x.Message == "Forbidden" || x.Message == "Unauthorized" {
				return true
			}
		}
	}
	return false
}

func notFound(err error) bool { return errorCode(err) == codePageNotFound }

// response is the outcome a mutation reports.
type response struct {
	Succeeded bool   `json:"succeeded"`
	ErrorCode int    `json:"errorCode"`
	Message   string `json:"message"`
}

func (r response) err() error {
	if r.Succeeded {
		return nil
	}
	return &resultError{Code: r.ErrorCode, Message: r.Message}
}

// client is a small typed client for the Wiki.js 2 GraphQL API. Wiki.js publishes no Go SDK.
type client struct {
	endpoint  string
	token     string
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, base, token, userAgent string) *client {
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{endpoint: strings.TrimRight(base, "/") + "/graphql", token: token, userAgent: userAgent, http: h, sleep: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// query runs a read, retrying after a rate limit or a brief outage. Any GraphQL error fails it, so a page Wiki.js refuses is never read as missing.
func (c *client) query(ctx context.Context, q string, vars map[string]any, out any) error {
	return c.do(ctx, q, vars, out, true)
}

// mutate runs a change. It is retried only after a 429, which Wiki.js answers before doing anything; a timeout may hide a change that happened.
func (c *client) mutate(ctx context.Context, q string, vars map[string]any, out any) error {
	return c.do(ctx, q, vars, out, false)
}

func (c *client) do(ctx context.Context, q string, vars map[string]any, out any, read bool) error {
	payload, err := json.Marshal(map[string]any{"query": q, "variables": vars})
	if err != nil {
		return err
	}
	for attempt := 0; ; attempt++ {
		status, raw, wait, err := c.send(ctx, payload)
		if err != nil {
			return err
		}
		if status >= 200 && status < 300 {
			var env struct {
				Data   json.RawMessage `json:"data"`
				Errors graphQLErrors   `json:"errors"`
			}
			if err := json.Unmarshal(raw, &env); err != nil {
				return fmt.Errorf("decoding a Wiki.js answer: %w", err)
			}
			if len(env.Errors) > 0 {
				return env.Errors
			}
			if out == nil || len(env.Data) == 0 {
				return nil
			}
			if err := json.Unmarshal(env.Data, out); err != nil {
				return fmt.Errorf("decoding a Wiki.js answer: %w", err)
			}
			return nil
		}
		herr := &httpError{Status: status, Message: errorText(raw)}
		if !read && status != http.StatusTooManyRequests {
			wait = 0
		}
		if wait <= 0 || attempt == maxRetries {
			return herr
		}
		log.Warn().Dur("wait", wait).Int("status", status).Msg("Wiki.js asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (c *client) send(ctx context.Context, payload []byte) (int, []byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return 0, nil, 0, fmt.Errorf("building a Wiki.js request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("calling Wiki.js: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return 0, nil, 0, fmt.Errorf("reading a Wiki.js answer: %w", err)
	}
	if len(raw) > maxBody {
		return 0, nil, 0, fmt.Errorf("the Wiki.js answer is over %d MiB", maxBody>>20)
	}
	return resp.StatusCode, raw, retryWait(resp), nil
}

// retryWait is how long to wait before retrying, or zero when the answer should not be retried.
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
	return min(max(wait, time.Second), maxRetryWait)
}

// errorText is the message of a non-2xx answer: the first GraphQL error, or nothing for a body that is not JSON, so a proxy's HTML page never ends up in an error.
func errorText(raw []byte) string {
	var env struct {
		Errors graphQLErrors `json:"errors"`
	}
	if json.Unmarshal(raw, &env) == nil && len(env.Errors) > 0 {
		return capText(oneLine(env.Errors[0].Message), 300)
	}
	return ""
}

// checkSignIn makes sure Wiki.js accepted the API key. Wiki.js treats a key it does not accept as the guest account, which may still read pages, so without this check a wrong key would quietly catalogue only what guests see and withdraw the rest. It asks only for the key's account ID.
func (c *client) checkSignIn(ctx context.Context) error {
	var out struct {
		Users struct {
			Profile struct {
				ID int64 `json:"id"`
			} `json:"profile"`
		} `json:"users"`
	}
	if err := c.query(ctx, `{ users { profile { id } } }`, nil, &out); err != nil {
		if errorCode(err) == codeAuthRequired {
			return fmt.Errorf("Wiki.js did not accept the API key: check it is current and that API access is turned on under Administration, API access")
		}
		return fmt.Errorf("checking the API key: %w", err)
	}
	return nil
}
