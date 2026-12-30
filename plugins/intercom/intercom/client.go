package intercom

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
	usBaseURL = "https://api.intercom.io"
	euBaseURL = "https://api.eu.intercom.io"
	auBaseURL = "https://api.au.intercom.io"
	// apiVersion pins the Intercom REST API version every request asks for, so a workspace's default version cannot change what the plugin reads.
	apiVersion = "2.14"
	// audienceVersion is the first version that says who may see an article. It is asked for only where articles are listed, since it changes other answers too.
	audienceVersion = "2.16"
	// searchVersion is the first version whose article search takes a page and its size.
	searchVersion = "2.17"
	// maxArticlePages bounds how far an article search reads on.
	maxArticlePages = 5
	// pageSize is how many records one page of a paged list asks for.
	pageSize = 50
	// maxPages bounds one list, so a page count that never ends cannot keep a run going for ever.
	maxPages         = 2000
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait for a rate limit or an unavailable API.
	maxBackoff = 60 * time.Second
)

// apiError is a failed REST call. Its message is Intercom's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("Intercom: %d (%s) %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("Intercom: %d %s", e.Status, e.Message)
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
	version   string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
	now       func() time.Time
}

func newClient(ctx context.Context, base, token, userAgent string) *client {
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	// A redirect could carry the token to another host, so none is followed.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:      strings.TrimRight(base, "/"),
		token:     token,
		userAgent: userAgent,
		version:   apiVersion,
		http:      h,
		now:       time.Now,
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

// at returns a client that asks for another version of the API.
func (c *client) at(version string) *client {
	other := *c
	other.version = version
	return &other
}

// get reads one object. Reads are retried after a rate limit or a brief outage.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.retried(ctx, http.MethodGet, path, query, nil, out)
}

// search posts a search query, which only reads, so it is retried like a read.
func (c *client) search(ctx context.Context, path string, body, out any) error {
	return c.retried(ctx, http.MethodPost, path, nil, body, out)
}

func (c *client) retried(ctx context.Context, method, path string, query url.Values, body, out any) error {
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, method, path, query, body, out)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Str("path", path).Msg("Intercom asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// write sends one change. Writes are never retried: a timeout may have hidden a change that happened.
func (c *client) write(ctx context.Context, method, path string, body, out any) error {
	_, err := c.send(ctx, method, path, nil, body, out)
	return err
}

// pages is Intercom's page envelope for the lists that page by number.
type pages struct {
	Page       int `json:"page"`
	TotalPages int `json:"total_pages"`
}

// list reads every page of a list that pages by number (page and per_page), calling each for every record under data. It stops at the last page the envelope names, or at the first empty page.
func (c *client) list(ctx context.Context, path string, query url.Values, each func(json.RawMessage) error) error {
	for page := 1; ; page++ {
		if page > maxPages {
			return fmt.Errorf("listing %s: more than %d pages", path, maxPages)
		}
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("page", strconv.Itoa(page))
		q.Set("per_page", strconv.Itoa(pageSize))
		var out struct {
			Data  []json.RawMessage `json:"data"`
			Pages *pages            `json:"pages"`
		}
		if err := c.get(ctx, path, q, &out); err != nil {
			return err
		}
		for _, item := range out.Data {
			if err := each(item); err != nil {
				return err
			}
		}
		if len(out.Data) == 0 || out.Pages == nil || page >= out.Pages.TotalPages {
			return nil
		}
	}
}

// listAll decodes every record of a paged list.
func listAll[T any](ctx context.Context, c *client, path string, query url.Values) ([]T, error) {
	var out []T
	err := c.list(ctx, path, query, func(raw json.RawMessage) error {
		var item T
		if err := json.Unmarshal(raw, &item); err != nil {
			return fmt.Errorf("decoding %s: %w", path, err)
		}
		out = append(out, item)
		return nil
	})
	return out, err
}

type errorEnvelope struct {
	Errors []struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
}

func (c *client) send(ctx context.Context, method, path string, query url.Values, body, out any) (time.Duration, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("encoding an Intercom request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return 0, fmt.Errorf("building an Intercom request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Intercom-Version", c.version)
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Intercom: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading an Intercom response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Intercom: the response is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
		var env errorEnvelope
		if json.Unmarshal(raw, &env) == nil && len(env.Errors) > 0 {
			e.Code = capText(oneLine(env.Errors[0].Code), 64)
			if m := env.Errors[0].Message; m != "" {
				e.Message = capText(oneLine(m), maxErrorMessage)
			}
		}
		return c.retryWait(resp), e
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("decoding an Intercom response: %w", err)
	}
	return 0, nil
}

// retryWait is how long to wait before retrying a read, or zero when it should not be retried. Intercom sends X-RateLimit-Reset, a Unix time in seconds, with a 429.
func (c *client) retryWait(resp *http.Response) time.Duration {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0
	}
	wait := 5 * time.Second
	if s, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")), 10, 64); err == nil && s > 0 {
		wait = time.Until(time.Unix(s, 0))
		if c.now != nil {
			wait = time.Unix(s, 0).Sub(c.now())
		}
	} else if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}
