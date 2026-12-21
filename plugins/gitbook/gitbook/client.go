package gitbook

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

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	defaultBaseURL = "https://api.gitbook.com/v1"
	// maxResponseBytes bounds one response: a page document or a list of up to 100 objects.
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait for a rate limit or an unavailable API; a longer wait is reported, not slept through.
	maxBackoff = 60 * time.Second
	// pageSize is how many objects a list asks for at once.
	pageSize = 100
	// maxListPages bounds one listing, so a server that never stops paging cannot keep a run going.
	maxListPages = 10000
)

// apiError is a failed REST call. Its message is GitBook's own, never the request, so the token cannot end up in it.
type apiError struct {
	Path    string
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("GitBook %s: %d %s", e.Path, e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// client is a small typed client for the GitBook REST API. GitBook publishes no Go SDK.
type client struct {
	base      string
	token     string
	userAgent string
	http      *http.Client
	// sleep waits out a retry; tests replace it.
	sleep func(context.Context, time.Duration) error
	// now is the clock for X-RateLimit-Reset; tests replace it.
	now func() time.Time
}

func newClient(ctx context.Context, base, token, userAgent string) *client {
	if base == "" {
		base = defaultBaseURL
	}
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:      strings.TrimRight(base, "/"),
		token:     token,
		userAgent: userAgent,
		http:      h,
		sleep:     sleepCtx,
		now:       time.Now,
	}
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

// get reads one resource into out, retrying after a rate limit or a brief outage.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, nil, out)
}

// write sends one change. A write is retried only after a 429, which GitBook answers before doing anything; a timeout may have hidden a change that happened, so it is never retried.
func (c *client) write(ctx context.Context, method, path string, body, out any) error {
	return c.do(ctx, method, path, nil, body, out)
}

func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	for attempt := 0; ; attempt++ {
		status, raw, wait, err := c.send(ctx, method, path, query, body)
		if err != nil {
			return err
		}
		if status >= 200 && status < 300 {
			if out == nil || len(bytes.TrimSpace(raw)) == 0 {
				return nil
			}
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("decoding a GitBook response from %s: %w", path, err)
			}
			return nil
		}
		apiErr := errorFor(path, status, raw)
		if method != http.MethodGet && status != http.StatusTooManyRequests {
			wait = 0
		}
		if wait <= 0 || attempt == maxRetries {
			return apiErr
		}
		log.Warn().Dur("wait", wait).Str("path", path).Int("status", status).Msg("GitBook asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// errorFor turns a non-2xx answer into an apiError carrying GitBook's message, which comes as {"error": {"code", "message"}}.
func errorFor(path string, status int, raw []byte) error {
	e := &apiError{Path: path, Status: status, Message: http.StatusText(status)}
	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &env) == nil {
		if msg := oneLine(env.Error.Message); msg != "" {
			e.Message = capText(msg, maxErrorMessage)
		}
	}
	return e
}

// send makes one request and returns the status, the body and, for an answer GitBook asks to retry, how long to wait.
func (c *client) send(ctx context.Context, method, path string, query url.Values, body any) (int, []byte, time.Duration, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, 0, fmt.Errorf("encoding a GitBook request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("building a GitBook request: %w", err)
	}
	// A personal access token and an OAuth access token are both sent as a bearer token.
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("calling GitBook: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, nil, 0, fmt.Errorf("reading a GitBook response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, nil, 0, fmt.Errorf("reading GitBook %s: the response is over %d MiB", path, maxResponseBytes>>20)
	}
	return resp.StatusCode, raw, c.retryWait(resp), nil
}

// retryWait is how long to wait before retrying, or zero when the answer should not be retried. GitBook sends Retry-After or X-RateLimit-Reset, an epoch time in seconds, with a 429.
func (c *client) retryWait(resp *http.Response) time.Duration {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0
	}
	wait := 5 * time.Second
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	} else if reset, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")), 10, 64); err == nil && reset > 0 {
		wait = time.Unix(reset, 0).Sub(c.now())
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

// list reads every page of a GitBook list, following next.page until there is none.
func list[T any](ctx context.Context, c *client, path string, query url.Values) ([]T, error) {
	var all []T
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	q.Set("limit", strconv.Itoa(pageSize))
	for page := 0; ; page++ {
		if page >= maxListPages {
			return nil, fmt.Errorf("GitBook %s: more than %d pages", path, maxListPages)
		}
		var out struct {
			Items []T `json:"items"`
			Next  *struct {
				Page string `json:"page"`
			} `json:"next"`
		}
		if err := c.get(ctx, path, q, &out); err != nil {
			return nil, err
		}
		all = append(all, out.Items...)
		if out.Next == nil || out.Next.Page == "" {
			return all, nil
		}
		q.Set("page", out.Next.Page)
	}
}

// pathID escapes one ID for a URL path. IDs are checked against idPattern before they get here, so this only guards against a value GitBook itself sent.
func pathID(id string) string {
	return url.PathEscape(id)
}
