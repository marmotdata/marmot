package productboard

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
	defaultBaseURL   = "https://api.productboard.com/v2"
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 5
	// maxBackoff bounds one wait for the rate limit; a longer wait is reported, not slept through.
	maxBackoff = 60 * time.Second
	// defaultBackoff is the wait when Productboard refuses a request without saying when to send it again.
	defaultBackoff = 2 * time.Second
	// maxPages bounds one listing, so a cursor that never ends cannot keep a run going for ever.
	maxPages = 10000
)

// apiError is a failed call. Its message is Productboard's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("Productboard: %d %s: %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("Productboard: %d %s", e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

type client struct {
	base      string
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
		base:      strings.TrimSuffix(base, "/"),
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

// page is one page of a Productboard listing.
type page struct {
	Data  []json.RawMessage `json:"data"`
	Links struct {
		Next *string `json:"next"`
	} `json:"links"`
}

// nextURL checks a links.next value and returns it, or "" at the end of a listing. Only a link on the API's own address is followed, so a forged link can never send the token elsewhere.
func (c *client) nextURL(next *string) (string, error) {
	if next == nil || strings.TrimSpace(*next) == "" {
		return "", nil
	}
	u, err := url.Parse(*next)
	if err != nil {
		return "", fmt.Errorf("Productboard sent a next page link that is not a URL")
	}
	base, err := url.Parse(c.base)
	if err != nil {
		return "", err
	}
	if u.Scheme != base.Scheme || u.Host != base.Host || !strings.HasPrefix(u.Path, base.Path+"/") {
		return "", fmt.Errorf("Productboard sent a next page link outside its API, which the plugin does not follow")
	}
	return u.String(), nil
}

// list reads every page of a listing, from path with query or, for a search, by posting body, and hands each item to fn.
func (c *client) list(ctx context.Context, path string, query url.Values, body any, fn func(json.RawMessage) error) error {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return c.listFrom(ctx, u, body, fn)
}

// listFrom reads every page of a listing starting at the full URL u, which is the API's own.
func (c *client) listFrom(ctx context.Context, u string, body any, fn func(json.RawMessage) error) error {
	path := strings.TrimPrefix(strings.SplitN(u, "?", 2)[0], c.base)
	seen := map[string]bool{}
	for n := 0; ; n++ {
		if n == maxPages {
			return fmt.Errorf("listing %s: more than %d pages", path, maxPages)
		}
		var p page
		var err error
		if body != nil {
			err = c.do(ctx, http.MethodPost, u, body, &p, true)
		} else {
			err = c.do(ctx, http.MethodGet, u, nil, &p, true)
		}
		if err != nil {
			return err
		}
		for _, item := range p.Data {
			if err := fn(item); err != nil {
				return err
			}
		}
		next, err := c.nextURL(p.Links.Next)
		if err != nil {
			return err
		}
		if next == "" {
			return nil
		}
		if seen[next] {
			return fmt.Errorf("listing %s: Productboard sent the same next page twice", path)
		}
		seen[next] = true
		u = next
	}
}

// get reads path and decodes the answer into out, waiting out the rate limit or a brief outage before sending it again.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return c.do(ctx, http.MethodGet, u, nil, out, true)
}

// write sends a change and decodes the answer into out. It is sent again only when Productboard refused it for the rate limit, which it does before running anything; a timeout or an outage may have hidden a change that happened, so those are never retried.
func (c *client) write(ctx context.Context, method, path string, body, out any) error {
	return c.do(ctx, method, c.base+path, body, out, false)
}

func (c *client) do(ctx context.Context, method, u string, body, out any, read bool) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding a Productboard request: %w", err)
		}
	}
	for attempt := 0; ; attempt++ {
		raw, wait, err := c.send(ctx, method, u, payload, read)
		if err == nil {
			if out == nil || len(bytes.TrimSpace(raw)) == 0 {
				return nil
			}
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("decoding a Productboard answer: %w", err)
			}
			return nil
		}
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Err(err).Msg("Productboard asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// send makes one request and returns its body or an error, with how long to wait before sending it again when it may be retried.
func (c *client) send(ctx context.Context, method, u string, payload []byte, read bool) ([]byte, time.Duration, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, 0, fmt.Errorf("building a Productboard request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("calling Productboard: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("reading a Productboard answer: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return nil, 0, fmt.Errorf("reading Productboard: the answer is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return raw, 0, nil
	}

	e := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	var problem struct {
		Errors []struct {
			Code   string `json:"code"`
			Title  string `json:"title"`
			Detail string `json:"detail"`
		} `json:"errors"`
	}
	if json.Unmarshal(raw, &problem) == nil && len(problem.Errors) > 0 {
		first := problem.Errors[0]
		msg := first.Detail
		if msg == "" {
			msg = first.Title
		}
		if m := capText(oneLine(msg), maxErrorMessage); m != "" {
			e.Message = m
		}
		e.Code = capText(oneLine(first.Code), 64)
	}
	var wait time.Duration
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		// Productboard refuses a request over the limit before running it, so even a change is safe to send again.
		wait = defaultBackoff
		if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
			wait = time.Duration(s) * time.Second
		}
		if wait > maxBackoff {
			wait = 0
		} else {
			wait = max(wait, time.Second)
		}
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		if read {
			wait = defaultBackoff
		}
	}
	return nil, wait, e
}
