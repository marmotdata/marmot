package outline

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
)

const (
	// maxRetries bounds the retries of a rate-limited or overloaded request.
	maxRetries   = 4
	maxRetryWait = 60 * time.Second
	// maxBody bounds a response: a page of 100 documents with their Markdown.
	maxBody = 64 << 20
	// pageSize is the most Outline returns in one page of a list.
	pageSize = 100
	// maxPages bounds one listing, so a server that never stops paging cannot keep a run going.
	maxPages       = 10000
	requestTimeout = 2 * time.Minute
)

// apiError is an answer Outline gave with a status outside 2xx.
type apiError struct {
	Method  string
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("%s: Outline answered %d", e.Method, e.Status)
	if e.Code != "" {
		msg += " " + oneLine(capText(e.Code, 100))
	}
	if e.Message != "" {
		msg += ": " + oneLine(capText(e.Message, 300))
	}
	return msg
}

// statusOf is the HTTP status of an Outline error, or 0 for any other error.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// client calls Outline's RPC-style API: every method is a POST to /api/<method> with a JSON body.
type client struct {
	http      *http.Client
	base      string
	token     string
	userAgent string
	// sleep waits out a retry; tests replace it.
	sleep func(context.Context, time.Duration) error
}

func newClient(base, token, userAgent string) *client {
	return &client{
		http:      &http.Client{Timeout: requestTimeout},
		base:      strings.TrimRight(base, "/"),
		token:     token,
		userAgent: userAgent,
		sleep:     sleepCtx,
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

func retryAfter(header string, attempt int) time.Duration {
	if n, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && n >= 0 {
		return min(time.Duration(n)*time.Second, maxRetryWait)
	}
	return min(time.Duration(1<<attempt)*time.Second, maxRetryWait)
}

// envelope is the shape of every Outline answer.
type envelope struct {
	Data       json.RawMessage `json:"data"`
	Pagination *struct {
		Offset int `json:"offset"`
		Limit  int `json:"limit"`
	} `json:"pagination"`
	OK      *bool  `json:"ok"`
	Error   string `json:"error"`
	Message string `json:"message"`
}

// call posts body to method and decodes the answer's data into out when out is not nil.
func (c *client) call(ctx context.Context, method string, body, out any) error {
	_, err := c.page(ctx, method, body, out)
	return err
}

// page posts body to method, decodes the data into out and returns how many items the answer said it held, when the data is a list.
func (c *client) page(ctx context.Context, method string, body, out any) (int, error) {
	if body == nil {
		body = map[string]any{}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, fmt.Errorf("%s: encoding the request: %w", method, err)
	}
	endpoint := c.base + "/api/" + method
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return 0, fmt.Errorf("%s: building the request: %w", method, err)
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		if c.userAgent != "" {
			req.Header.Set("User-Agent", c.userAgent)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return 0, fmt.Errorf("%s: %w", method, err)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		resp.Body.Close()
		if err != nil {
			return 0, fmt.Errorf("%s: reading the response: %w", method, err)
		}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout
		if retryable && attempt < maxRetries {
			if err := c.sleep(ctx, retryAfter(resp.Header.Get("Retry-After"), attempt)); err != nil {
				return 0, err
			}
			continue
		}
		var env envelope
		decodeErr := json.Unmarshal(raw, &env)
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return 0, &apiError{Method: method, Status: resp.StatusCode, Code: env.Error, Message: env.Message}
		}
		if decodeErr != nil {
			return 0, fmt.Errorf("%s: decoding the response: %w", method, decodeErr)
		}
		if env.OK != nil && !*env.OK {
			return 0, &apiError{Method: method, Status: http.StatusBadGateway, Code: env.Error, Message: env.Message}
		}
		n := -1
		if len(env.Data) > 0 && env.Data[0] == '[' {
			var items []json.RawMessage
			if err := json.Unmarshal(env.Data, &items); err == nil {
				n = len(items)
			}
		}
		if out != nil && len(env.Data) > 0 {
			if err := json.Unmarshal(env.Data, out); err != nil {
				return 0, fmt.Errorf("%s: decoding the response: %w", method, err)
			}
		}
		return n, nil
	}
}

// list reads every page of a list method. Outline pages with offset and limit, and a page shorter than the limit is the last.
func list[T any](ctx context.Context, c *client, method string, body map[string]any) ([]T, error) {
	var all []T
	for page := 0; ; page++ {
		if page >= maxPages {
			return nil, fmt.Errorf("%s: more than %d pages", method, maxPages)
		}
		req := map[string]any{}
		for k, v := range body {
			req[k] = v
		}
		req["offset"] = page * pageSize
		req["limit"] = pageSize
		var items []T
		if _, err := c.page(ctx, method, req, &items); err != nil {
			return nil, err
		}
		all = append(all, items...)
		if len(items) < pageSize {
			return all, nil
		}
	}
}
