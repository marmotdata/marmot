package sentry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// apiPath is where version 0 of the REST API lives under every Sentry address.
	apiPath = "/api/0"
	// maxPages bounds one paginated list, at Sentry's default of 100 a page; a longer list fails rather than being read in part.
	maxPages         = 200
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait for a rate limit or an unavailable API.
	maxBackoff = 60 * time.Second
)

// apiError is a failed REST call. Its message is Sentry's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Sentry: %d %s", e.Status, e.Message)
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
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	// A redirect could carry the token to another host, so none is followed.
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:      strings.TrimRight(base, "/") + apiPath,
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

// get reads one object or one page. Reads are retried after a rate limit or a brief outage.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	_, err := c.getPage(ctx, path, query, out)
	return err
}

func (c *client) getPage(ctx context.Context, path string, query url.Values, out any) (string, error) {
	for attempt := 0; ; attempt++ {
		next, wait, err := c.send(ctx, http.MethodGet, path, query, nil, out)
		if wait <= 0 || attempt == maxRetries {
			return next, err
		}
		log.Warn().Dur("wait", wait).Str("path", path).Msg("Sentry asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return "", err
		}
	}
}

// write sends one change. Writes are never retried: a timeout may have hidden a change that happened.
func (c *client) write(ctx context.Context, method, path string, body, out any) error {
	_, _, err := c.send(ctx, method, path, nil, body, out)
	return err
}

// list reads every page of a cursor-paginated list into out. A list longer than maxPages fails rather than being read in part.
func list[T any](ctx context.Context, c *client, path string, query url.Values) ([]T, error) {
	var out []T
	cursor := ""
	for page := 0; ; page++ {
		if page == maxPages {
			return nil, fmt.Errorf("listing %s: more than %d pages", path, maxPages)
		}
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var items []T
		next, err := c.getPage(ctx, path, q, &items)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if next == "" {
			return out, nil
		}
		if next == cursor {
			return nil, fmt.Errorf("listing %s: Sentry sent the same cursor twice", path)
		}
		cursor = next
	}
}

// linkPart is one entry of a Link header, such as <https://...>; rel="next"; results="true"; cursor="0:100:0".
var linkPart = regexp.MustCompile(`<[^>]*>((?:\s*;\s*[a-z]+="[^"]*")*)`)
var linkAttr = regexp.MustCompile(`([a-z]+)="([^"]*)"`)

// nextCursor returns the cursor of the next page from Sentry's Link header, or "" on the last page. Sentry always sends a next link and says with results="false" that it is empty.
func nextCursor(header string) string {
	for _, m := range linkPart.FindAllStringSubmatch(header, -1) {
		attrs := map[string]string{}
		for _, a := range linkAttr.FindAllStringSubmatch(m[1], -1) {
			attrs[a[1]] = a[2]
		}
		if attrs["rel"] == "next" && attrs["results"] == "true" {
			return attrs["cursor"]
		}
	}
	return ""
}

type errorEnvelope struct {
	Detail any `json:"detail"`
}

func (c *client) send(ctx context.Context, method, path string, query url.Values, body, out any) (string, time.Duration, error) {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return "", 0, fmt.Errorf("encoding a Sentry request: %w", err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, reader)
	if err != nil {
		return "", 0, fmt.Errorf("building a Sentry request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("calling Sentry: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return "", 0, fmt.Errorf("reading a Sentry response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return "", 0, fmt.Errorf("reading Sentry: the response is over %d MiB", maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		e := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
		var env errorEnvelope
		if json.Unmarshal(raw, &env) == nil && env.Detail != nil {
			var msg string
			switch d := env.Detail.(type) {
			case string:
				msg = d
			default:
				b, _ := json.Marshal(d)
				msg = string(b)
			}
			if msg != "" {
				e.Message = capText(stripControl(msg), maxErrorMessage)
			}
		}
		return "", retryWait(resp), e
	}
	if out == nil || len(bytes.TrimSpace(raw)) == 0 {
		return "", 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return "", 0, fmt.Errorf("decoding a Sentry response: %w", err)
	}
	return nextCursor(resp.Header.Get("Link")), 0, nil
}

// retryWait is how long to wait before retrying a read, or zero when it should not be retried. Sentry sends Retry-After, in seconds, with a 429.
func retryWait(resp *http.Response) time.Duration {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0
	}
	wait := 5 * time.Second
	if s, err := strconv.ParseFloat(strings.TrimSpace(resp.Header.Get("Retry-After")), 64); err == nil && s >= 0 {
		wait = time.Duration(s * float64(time.Second))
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

// stripControl drops control characters, so text from Sentry cannot forge log lines.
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
