package discourse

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
)

const (
	// maxRetries bounds the retries of a rate-limited or overloaded request.
	maxRetries = 5
	// maxRetryWait caps one wait, whatever Retry-After asks for.
	maxRetryWait = 60 * time.Second
	// maxBody bounds a response: a topic with its first posts, or a page of search results.
	maxBody        = 32 << 20
	requestTimeout = 2 * time.Minute
	userAgent      = "marmot-plugin-discourse/1 (+https://github.com/marmotdata/marmot)"
)

// apiError is an HTTP status outside 2xx, with the errors Discourse gave in its body.
type apiError struct {
	Method, Path string
	Status       int
	Message      string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("%s %s: Discourse answered %d", e.Method, e.Path, e.Status)
	if e.Message != "" {
		msg += ": " + oneLine(capText(e.Message, 300))
	}
	return msg
}

// statusOf is the HTTP status of a Discourse error, or 0 for any other error.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// client calls the Discourse REST API with an API key, or anonymously when none is set.
type client struct {
	base     *url.URL
	key      string
	username string
	http     *http.Client
	sleep    func(ctx context.Context, d time.Duration) error
}

func newClient(base *url.URL, key, username string) *client {
	return &client{
		base:     base,
		key:      key,
		username: username,
		http:     &http.Client{Timeout: requestTimeout},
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

// do sends one request, waiting out a 429 for as long as Retry-After asks, up to maxRetryWait, and retrying a 502, 503 or 504.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	u := *c.base
	u.Path = strings.TrimSuffix(c.base.Path, "/") + path
	u.RawQuery = query.Encode()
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
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if c.key != "" {
			req.Header.Set("Api-Key", c.key)
			if c.username != "" {
				req.Header.Set("Api-Username", c.username)
			}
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
				if err := c.sleep(ctx, retryWait(resp, raw, attempt)); err != nil {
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

// retryWait is how long to wait before retrying: Retry-After in seconds or as a date, or the wait_seconds Discourse puts in a rate-limit body, else a backoff.
func retryWait(resp *http.Response, raw []byte, attempt int) time.Duration {
	wait := time.Duration(1<<attempt) * time.Second
	if v := strings.TrimSpace(resp.Header.Get("Retry-After")); v != "" {
		if s, err := strconv.Atoi(v); err == nil {
			wait = time.Duration(s) * time.Second
		} else if t, err := http.ParseTime(v); err == nil {
			wait = time.Until(t)
		}
	} else {
		var body struct {
			Extras struct {
				WaitSeconds float64 `json:"wait_seconds"`
			} `json:"extras"`
		}
		if json.Unmarshal(raw, &body) == nil && body.Extras.WaitSeconds > 0 {
			wait = time.Duration(body.Extras.WaitSeconds * float64(time.Second))
		}
	}
	return min(max(wait, time.Second), maxRetryWait)
}

// errorMessage is the errors list or error text of a Discourse error body.
func errorMessage(raw []byte) string {
	var body struct {
		Errors []string `json:"errors"`
		Error  string   `json:"error"`
	}
	if json.Unmarshal(raw, &body) != nil {
		return ""
	}
	if len(body.Errors) > 0 {
		return strings.Join(body.Errors, "; ")
	}
	return body.Error
}
