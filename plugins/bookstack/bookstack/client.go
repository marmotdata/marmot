package bookstack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

const (
	// maxRetries bounds the retries of a rate-limited or overloaded request.
	maxRetries = 5
	// maxRetryWait caps one wait, whatever Retry-After asks for.
	maxRetryWait = 60 * time.Second
	// maxBody bounds a response: a page with its HTML and Markdown, or a page of a listing.
	maxBody        = 32 << 20
	requestTimeout = 2 * time.Minute
	// pageSize is how many items one listing request asks for; BookStack allows up to 500.
	pageSize = 500
	// searchPageSize is the same for a search, which allows up to 100.
	searchPageSize = 100
	userAgent      = "marmot-plugin-bookstack/1 (+https://github.com/marmotdata/marmot)"
)

// apiError is an HTTP status outside 2xx, with the message BookStack gave in its body.
type apiError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("%s %s: BookStack answered %d", e.Method, e.Path, e.Status)
	if e.Message != "" {
		msg += ": " + oneLine(capText(e.Message, 300))
	}
	return msg
}

// statusOf is the HTTP status of a BookStack error, or 0 for any other error.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// client calls the BookStack REST API with an API token.
type client struct {
	base  *url.URL
	token string
	http  *http.Client
	sleep func(ctx context.Context, d time.Duration) error
}

func newClient(base *url.URL, tokenID, tokenSecret string) *client {
	return &client{
		base:  base,
		token: tokenID + ":" + tokenSecret,
		http:  &http.Client{Timeout: requestTimeout},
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

func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, path, query, nil, out)
}

func (c *client) send(ctx context.Context, method, path string, body, out any) error {
	return c.do(ctx, method, path, nil, body, out)
}

// list pages through a listing endpoint with count and offset, calling add for each page of items, until total is reached or a page comes back short.
func list[T any](ctx context.Context, c *client, path string, query url.Values, add func([]T) error) error {
	if query == nil {
		query = url.Values{}
	}
	for offset := 0; ; {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("count", strconv.Itoa(pageSize))
		q.Set("offset", strconv.Itoa(offset))
		var page struct {
			Data  []T `json:"data"`
			Total int `json:"total"`
		}
		if err := c.get(ctx, path, q, &page); err != nil {
			return err
		}
		if err := add(page.Data); err != nil {
			return err
		}
		offset += len(page.Data)
		if len(page.Data) == 0 || offset >= page.Total {
			return nil
		}
	}
}

// encodeQuery encodes a query with its keys in order, leaving the brackets of filter[...] keys readable.
func encodeQuery(q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		for _, v := range q[k] {
			parts = append(parts, strings.NewReplacer("%5B", "[", "%5D", "]", "%3A", ":").Replace(url.QueryEscape(k))+"="+url.QueryEscape(v))
		}
	}
	return strings.Join(parts, "&")
}

// do sends one request, waiting out a 429 for as long as Retry-After asks, up to maxRetryWait, and retrying a 502, 503 or 504.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	u := *c.base
	u.Path = strings.TrimSuffix(c.base.Path, "/") + path
	u.RawPath = ""
	u.RawQuery = encodeQuery(query)
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, u.String(), reader)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent)
		req.Header.Set("Authorization", "Token "+c.token)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("%s %s: %w", method, path, err)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("%s %s: reading the answer: %w", method, path, err)
		}
		if len(raw) > maxBody {
			return fmt.Errorf("%s %s: the answer is larger than %d bytes", method, path, maxBody)
		}
		switch resp.StatusCode {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			if attempt < maxRetries {
				if err := c.sleep(ctx, retryWait(resp, attempt)); err != nil {
					return err
				}
				continue
			}
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return &apiError{Method: method, Path: path, Status: resp.StatusCode, Message: errorMessage(raw)}
		}
		if out == nil || len(bytes.TrimSpace(raw)) == 0 {
			return nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("%s %s: decoding the answer: %w", method, path, err)
		}
		return nil
	}
}

// retryWait is how long to wait before retrying: Retry-After in seconds or as a date, else a backoff.
func retryWait(resp *http.Response, attempt int) time.Duration {
	wait := time.Duration(1<<attempt) * time.Second
	if v := strings.TrimSpace(resp.Header.Get("Retry-After")); v != "" {
		if s, err := strconv.Atoi(v); err == nil {
			wait = time.Duration(s) * time.Second
		} else if t, err := http.ParseTime(v); err == nil {
			wait = time.Until(t)
		}
	}
	return min(max(wait, time.Second), maxRetryWait)
}

// errorMessage is the message of a BookStack error body, {"error": {"message": ..., "validation": {...}}}.
func errorMessage(raw []byte) string {
	var body struct {
		Error struct {
			Message    string              `json:"message"`
			Validation map[string][]string `json:"validation"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}
	msg := body.Error.Message
	keys := make([]string, 0, len(body.Error.Validation))
	for k := range body.Error.Validation {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		msg += "; " + k + ": " + strings.Join(body.Error.Validation[k], " ")
	}
	return msg
}
