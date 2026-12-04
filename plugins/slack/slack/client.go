package slack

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

	"github.com/rs/zerolog/log"
)

const (
	defaultAPI = "https://slack.com/api"
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 16 << 20
	maxErrorMessage  = 200
	requestTimeout   = 30 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer rate limit is reported, not
	// slept through.
	maxBackoff = 60 * time.Second
)

// apiError is a failed Slack call: an HTTP error or an answer with ok
// false. Its code is Slack's own, never the request, so the token cannot
// end up in it.
type apiError struct {
	Method string
	Status int
	Code   string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("Slack %s: %s", e.Method, e.Code)
	}
	return fmt.Sprintf("Slack %s: HTTP %d", e.Method, e.Status)
}

// codeOf is Slack's error code for err, such as not_in_channel, or "".
func codeOf(err error) string {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Code
	}
	return ""
}

type client struct {
	api   string
	token string
	http  *http.Client
	sleep func(context.Context, time.Duration) error
}

func newClient(api, token string) *client {
	if api == "" {
		api = defaultAPI
	}
	return &client{
		api:   strings.TrimRight(api, "/"),
		token: token,
		http: &http.Client{
			Timeout:       requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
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

// get calls a read method with its arguments in the query.
func (c *client) get(ctx context.Context, method string, q url.Values, out any) error {
	return c.call(ctx, method, func() (*http.Request, error) {
		return http.NewRequestWithContext(ctx, http.MethodGet, c.api+"/"+method+"?"+q.Encode(), nil)
	}, out)
}

// post calls a write method with a JSON body.
func (c *client) post(ctx context.Context, method string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return fmt.Errorf("encoding a Slack request: %w", err)
	}
	return c.call(ctx, method, func() (*http.Request, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.api+"/"+method, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		}
		return req, err
	}, out)
}

// call sends one request, retrying a rate-limited answer after the wait
// Slack asks for. A rate-limited write was not applied, so retrying it
// cannot post twice.
func (c *client) call(ctx context.Context, method string, build func() (*http.Request, error), out any) error {
	for attempt := 0; ; attempt++ {
		req, err := build()
		if err != nil {
			return fmt.Errorf("building a Slack request: %w", err)
		}
		wait, err := c.send(req, method, out)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Dur("wait", wait).Str("method", method).Msg("Slack rate limit, waiting before retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (c *client) send(req *http.Request, method string, out any) (time.Duration, error) {
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("User-Agent", "marmot-plugin-slack")
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Slack: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusTooManyRequests {
		return retryWait(resp), &apiError{Method: method, Status: resp.StatusCode, Code: "ratelimited"}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading a Slack response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Slack: the response is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return 0, &apiError{Method: method, Status: resp.StatusCode}
	}
	var envelope struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return 0, fmt.Errorf("decoding a Slack response: %w", err)
	}
	if !envelope.OK {
		return 0, &apiError{Method: method, Status: resp.StatusCode, Code: capText(oneLine(envelope.Error), maxErrorMessage)}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return 0, fmt.Errorf("decoding a Slack response: %w", err)
		}
	}
	return 0, nil
}

// retryWait is how long to wait before retrying a rate-limited request, or
// zero when the wait is too long to sit through.
func retryWait(resp *http.Response) time.Duration {
	wait := time.Second
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s > 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return wait
}

// capText cuts s to at most n bytes without splitting a character.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// oneLine keeps a name or topic on one line, without control characters,
// so text from Slack cannot forge log lines.
func oneLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}
