package asana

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
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	defaultBaseURL = "https://app.asana.com/api/1.0"
	// pageSize is the most Asana returns per page.
	pageSize = 100
	// maxListItems bounds one list, so a pagination loop that never ends fails rather than running forever.
	maxListItems     = 200000
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait for a rate limit or an unavailable API; a longer wait is reported, not slept through.
	maxBackoff = 60 * time.Second
)

// apiError is a failed REST call. Its message is Asana's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Asana: %d %s", e.Status, e.Message)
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
		base:      strings.TrimRight(base, "/"),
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

// get reads one object and decodes the response's data into out. Reads are retried after a rate limit or a brief outage.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	raw, err := c.read(ctx, path, query)
	if err != nil {
		return err
	}
	return decodeData(raw, out)
}

// read returns the whole body of a successful GET, retrying after a rate limit or a brief outage.
func (c *client) read(ctx context.Context, path string, query url.Values) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		status, raw, wait, err := c.send(ctx, http.MethodGet, path, query, nil)
		if err == nil {
			err = errorFor(status, raw)
		}
		if err == nil {
			return raw, nil
		}
		if wait <= 0 || attempt == maxRetries {
			return nil, err
		}
		log.Warn().Dur("wait", wait).Str("path", path).Msg("Asana asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// write sends one change, wrapping body in Asana's data envelope. Writes are never retried: a timeout may have hidden a change that happened.
func (c *client) write(ctx context.Context, method, path string, body, out any) error {
	var payload any
	if body != nil {
		payload = map[string]any{"data": body}
	}
	status, raw, _, err := c.send(ctx, method, path, nil, payload)
	if err != nil {
		return err
	}
	if err := errorFor(status, raw); err != nil {
		return err
	}
	if out == nil {
		return nil
	}
	return decodeData(raw, out)
}

// list reads every page of a list, calling each for every item. Asana pages with limit and an opaque offset token from next_page.
func (c *client) list(ctx context.Context, path string, query url.Values, each func(json.RawMessage) (bool, error)) error {
	offset := ""
	seen := 0
	for {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("limit", strconv.Itoa(pageSize))
		if offset != "" {
			q.Set("offset", offset)
		}
		raw, err := c.read(ctx, path, q)
		if err != nil {
			return err
		}
		var page struct {
			Data     []json.RawMessage `json:"data"`
			NextPage *struct {
				Offset string `json:"offset"`
			} `json:"next_page"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return fmt.Errorf("decoding an Asana list: %w", err)
		}
		for _, item := range page.Data {
			more, err := each(item)
			if err != nil {
				return err
			}
			if !more {
				return nil
			}
		}
		seen += len(page.Data)
		if page.NextPage == nil || page.NextPage.Offset == "" {
			return nil
		}
		if page.NextPage.Offset == offset || len(page.Data) == 0 {
			return fmt.Errorf("listing %s: Asana sent a next page that does not move on", path)
		}
		if seen >= maxListItems {
			return fmt.Errorf("listing %s: more than %d items", path, maxListItems)
		}
		offset = page.NextPage.Offset
	}
}

// listAll reads every item of a list into a slice.
func listAll[T any](ctx context.Context, c *client, path string, query url.Values) ([]T, error) {
	var out []T
	err := c.list(ctx, path, query, func(raw json.RawMessage) (bool, error) {
		var v T
		if err := json.Unmarshal(raw, &v); err != nil {
			return false, fmt.Errorf("decoding an Asana list item: %w", err)
		}
		out = append(out, v)
		return true, nil
	})
	return out, err
}

func decodeData(raw []byte, out any) error {
	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("decoding an Asana response: %w", err)
	}
	if len(env.Data) == 0 || string(env.Data) == "null" {
		return errors.New("decoding an Asana response: it has no data")
	}
	if err := json.Unmarshal(env.Data, out); err != nil {
		return fmt.Errorf("decoding an Asana response: %w", err)
	}
	return nil
}

type errorEnvelope struct {
	Errors []struct {
		Message string `json:"message"`
	} `json:"errors"`
}

// errorFor turns a non-2xx answer into an apiError carrying Asana's first error message.
func errorFor(status int, raw []byte) error {
	if status >= 200 && status < 300 {
		return nil
	}
	e := &apiError{Status: status, Message: http.StatusText(status)}
	var env errorEnvelope
	if json.Unmarshal(raw, &env) == nil && len(env.Errors) > 0 && env.Errors[0].Message != "" {
		e.Message = capText(oneLine(env.Errors[0].Message), maxErrorMessage)
	}
	return e
}

// send makes one request and returns the status, the body and, for a read Asana asks to retry, how long to wait.
func (c *client) send(ctx context.Context, method, path string, query url.Values, body any) (int, []byte, time.Duration, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return 0, nil, 0, fmt.Errorf("encoding an Asana request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("building an Asana request: %w", err)
	}
	// Personal access tokens, service account tokens and OAuth access tokens all go as bearer tokens.
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("calling Asana: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, nil, 0, fmt.Errorf("reading an Asana response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, nil, 0, fmt.Errorf("reading Asana: the response is over %d MiB", maxResponseBytes>>20)
	}
	return resp.StatusCode, raw, retryWait(resp), nil
}

// retryWait is how long to wait before retrying a read, or zero when it should not be retried. Asana sends Retry-After, in seconds, with a 429.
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

// stripControl drops control characters, so text from Asana cannot forge log lines.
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
