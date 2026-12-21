package guru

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
	defaultBaseURL = "https://api.getguru.com/api/v1"
	// maxResponseBytes bounds one response: a page of up to 110 folders or 50 cards with their content.
	maxResponseBytes = 64 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait for a rate limit or an unavailable API; a longer wait is reported, not slept through.
	maxBackoff = 60 * time.Second
	// maxListPages bounds one listing, so a server that never stops paging cannot keep a run going.
	maxListPages = 10000
)

// apiError is a failed REST call. Its message is Guru's own, never the request, so the token cannot end up in it.
type apiError struct {
	Path    string
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Guru %s: %d %s", e.Path, e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// client is a small typed client for the Guru REST API v1. Guru publishes no Go SDK.
type client struct {
	base      *url.URL
	username  string
	token     string
	userAgent string
	http      *http.Client
	// sleep waits out a retry; tests replace it.
	sleep func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, base, username, token, userAgent string) *client {
	if base == "" {
		base = defaultBaseURL
	}
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil {
		u, _ = url.Parse(defaultBaseURL)
	}
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{base: u, username: username, token: token, userAgent: userAgent, http: h, sleep: sleepCtx}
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

// response is one answer: its status, body, Link header and, for an answer Guru asks to retry, how long to wait.
type response struct {
	status int
	body   []byte
	link   string
	wait   time.Duration
}

// get reads one resource into out, retrying after a rate limit or a brief outage.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	_, err := c.do(ctx, http.MethodGet, c.endpoint(path, query), nil, out)
	return err
}

// write sends one change. A write is retried only after a 429, which Guru answers before doing anything; a timeout may have hidden a change that happened, so it is never retried.
func (c *client) write(ctx context.Context, method, path string, body, out any) error {
	_, err := c.do(ctx, method, c.endpoint(path, nil), body, out)
	return err
}

func (c *client) endpoint(path string, query url.Values) *url.URL {
	u := *c.base
	u.Path = c.base.Path + path
	u.RawPath = ""
	if len(query) > 0 {
		u.RawQuery = query.Encode()
	}
	return &u
}

func (c *client) do(ctx context.Context, method string, u *url.URL, body, out any) (*response, error) {
	path := strings.TrimPrefix(u.Path, c.base.Path)
	for attempt := 0; ; attempt++ {
		resp, err := c.send(ctx, method, u, path, body)
		if err != nil {
			return nil, err
		}
		if resp.status >= 200 && resp.status < 300 {
			if out != nil && len(bytes.TrimSpace(resp.body)) > 0 {
				if err := json.Unmarshal(resp.body, out); err != nil {
					return nil, fmt.Errorf("decoding a Guru response from %s: %w", path, err)
				}
			}
			return resp, nil
		}
		apiErr := errorFor(path, resp.status, resp.body)
		wait := resp.wait
		if method != http.MethodGet && resp.status != http.StatusTooManyRequests {
			wait = 0
		}
		if wait <= 0 || attempt == maxRetries {
			return nil, apiErr
		}
		log.Warn().Dur("wait", wait).Str("path", path).Int("status", resp.status).Msg("Guru asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// errorFor turns a non-2xx answer into an apiError carrying Guru's message, which comes as {"description": ...} or {"message": ...}.
func errorFor(path string, status int, raw []byte) error {
	e := &apiError{Path: path, Status: status, Message: http.StatusText(status)}
	var env struct {
		Description string `json:"description"`
		Message     string `json:"message"`
	}
	if json.Unmarshal(raw, &env) == nil {
		msg := oneLine(env.Description)
		if msg == "" {
			msg = oneLine(env.Message)
		}
		if msg != "" {
			e.Message = capText(msg, maxErrorMessage)
		}
	}
	return e
}

func (c *client) send(ctx context.Context, method string, u *url.URL, path string, body any) (*response, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, fmt.Errorf("encoding a Guru request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
	if err != nil {
		return nil, fmt.Errorf("building a Guru request: %w", err)
	}
	// A user token goes with the user's email address and a collection token with its collection's ID, both as basic auth.
	req.SetBasicAuth(c.username, c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling Guru: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading a Guru response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return nil, fmt.Errorf("reading Guru %s: the response is over %d MiB", path, maxResponseBytes>>20)
	}
	return &response{status: resp.StatusCode, body: raw, link: resp.Header.Get("Link"), wait: retryWait(resp)}, nil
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
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

// nextPage reads the rel="next-page" address out of a Link header, as Guru's paging guide gives it: `< https://api.getguru.com/api/v1/...?token=... >; rel="next-page"`. It accepts only an address on the API's own host and under its path, so a forged header cannot send the credentials elsewhere.
func (c *client) nextPage(link string) (*url.URL, error) {
	for _, part := range strings.Split(link, ",") {
		target, params, ok := strings.Cut(part, ";")
		if !ok {
			continue
		}
		rel := false
		for _, p := range strings.Split(params, ";") {
			k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
			if strings.EqualFold(strings.TrimSpace(k), "rel") {
				for _, r := range strings.Fields(strings.Trim(strings.TrimSpace(v), `"`)) {
					if r == "next-page" || r == "next" {
						rel = true
					}
				}
			}
		}
		if !rel {
			continue
		}
		raw := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(target), "<"), ">"))
		u, err := c.base.Parse(raw)
		if err != nil {
			return nil, fmt.Errorf("reading Guru's next page address: %w", err)
		}
		if u.Scheme != c.base.Scheme || u.Host != c.base.Host || !strings.HasPrefix(u.Path, c.base.Path+"/") || u.User != nil {
			return nil, fmt.Errorf("guru's next page address is not on %s", c.base.Host)
		}
		u.Fragment = ""
		return u, nil
	}
	return nil, nil
}

// list reads every page of a Guru list, following the Link header until a page has none.
func list[T any](ctx context.Context, c *client, path string, query url.Values) ([]T, error) {
	var all []T
	u := c.endpoint(path, query)
	for page := 0; ; page++ {
		if page >= maxListPages {
			return nil, fmt.Errorf("guru %s: more than %d pages", path, maxListPages)
		}
		var items []T
		resp, err := c.do(ctx, http.MethodGet, u, nil, &items)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		next, err := c.nextPage(resp.link)
		if err != nil {
			return nil, err
		}
		if next == nil || len(items) == 0 {
			return all, nil
		}
		u = next
	}
}

// pathID escapes one ID for a URL path. IDs are checked against idPattern before they get here, so this only guards against a value Guru itself sent.
func pathID(id string) string {
	return url.PathEscape(id)
}
