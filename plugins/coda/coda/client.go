package coda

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
	defaultBaseURL   = "https://coda.io/apis/v1"
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 5
	// maxBackoff bounds one wait for the rate limit; a longer Retry-After is reported, not slept through.
	maxBackoff = 60 * time.Second
	// firstBackoff is the first wait when Coda refuses a request without saying how long to wait; each retry doubles it.
	firstBackoff = 2 * time.Second
	// maxListPages bounds one listing, so a misbehaving page token cannot loop for ever.
	maxListPages = 1000
	// pageLimit asks for the largest page Coda gives; it returns fewer when its own maximum is lower.
	pageLimit = "100"
)

// apiError is a failed call. Its message is Coda's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Coda: %d %s", e.Status, e.Message)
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
	host      string
	token     string
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
	now       func() time.Time
}

func newClient(ctx context.Context, base, token, userAgent string) *client {
	if base == "" {
		base = defaultBaseURL
	}
	base = strings.TrimSuffix(base, "/")
	host := ""
	if u, err := url.Parse(base); err == nil {
		host = u.Host
	}
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:      base,
		host:      host,
		token:     token,
		userAgent: userAgent,
		http:      h,
		now:       time.Now,
		sleep:     sleepCtx,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// get reads path and decodes the answer into out, waiting out the rate limit or a brief outage before sending it again.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	_, err := c.do(ctx, http.MethodGet, c.base+path, query, nil, out, true)
	return err
}

// write sends a change and decodes the answer into out. It is sent again only when Coda refused it for the rate limit, which it does before queueing anything; a timeout or an outage may have hidden a change that was queued, so those are never retried.
func (c *client) write(ctx context.Context, method, path string, query url.Values, body, out any) error {
	_, err := c.do(ctx, method, c.base+path, query, body, out, false)
	return err
}

// list follows Coda's page tokens through a listing, calling each with every page's items.
func list[T any](ctx context.Context, c *client, path string, query url.Values, each func([]T) error) error {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	q.Set("limit", pageLimit)
	for range maxListPages {
		var page struct {
			Items         []T    `json:"items"`
			NextPageToken string `json:"nextPageToken"`
		}
		if err := c.get(ctx, path, q, &page); err != nil {
			return err
		}
		if err := each(page.Items); err != nil {
			return err
		}
		if page.NextPageToken == "" {
			return nil
		}
		// Coda says to pass only the page token for the next page.
		q = url.Values{"pageToken": {page.NextPageToken}}
	}
	return fmt.Errorf("listing %s: more than %d pages", path, maxListPages)
}

// download reads a link Coda handed out, such as an export's download link, up to limit bytes, and says whether there was more. The token goes only to Coda's own API host; a link anywhere else is fetched without it.
func (c *client) download(ctx context.Context, link string, limit int) ([]byte, bool, error) {
	u, err := url.Parse(link)
	if err != nil || u.Scheme != "https" && !(u.Scheme == "http" && strings.HasPrefix(c.base, "http://")) || u.Host == "" {
		return nil, false, fmt.Errorf("Coda gave a download link that is not an https URL")
	}
	raw, err := c.do(ctx, http.MethodGet, u.String(), nil, nil, nil, true, limit)
	if err != nil {
		return nil, false, err
	}
	if len(raw) > limit {
		return raw[:limit], true, nil
	}
	return raw, false, nil
}

func (c *client) do(ctx context.Context, method, rawURL string, query url.Values, body, out any, read bool, limit ...int) ([]byte, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, fmt.Errorf("encoding a Coda request: %w", err)
		}
	}
	readLimit := maxResponseBytes
	truncate := false
	if len(limit) == 1 {
		readLimit, truncate = limit[0], true
	}
	backoff := firstBackoff
	for attempt := 0; ; attempt++ {
		raw, wait, err := c.send(ctx, method, rawURL, query, payload, read, readLimit, truncate)
		if err == nil {
			if out != nil && len(bytes.TrimSpace(raw)) > 0 {
				if err := json.Unmarshal(raw, out); err != nil {
					return nil, fmt.Errorf("decoding a Coda answer: %w", err)
				}
			}
			return raw, nil
		}
		if wait < 0 || attempt == maxRetries {
			return nil, err
		}
		if wait == 0 {
			wait = backoff
			backoff = min(backoff*2, maxBackoff)
		}
		log.Warn().Dur("wait", wait).Err(err).Msg("Coda asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// send makes one request and returns its body or an error, with how long to wait before sending it again: 0 for the caller's backoff, a positive duration Coda asked for, or -1 when it must not be sent again.
func (c *client) send(ctx context.Context, method, rawURL string, query url.Values, payload []byte, read bool, readLimit int, truncate bool) ([]byte, time.Duration, error) {
	u := rawURL
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, -1, fmt.Errorf("building a Coda request: %w", err)
	}
	if req.URL.Host == c.host {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", c.userAgent)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, -1, fmt.Errorf("calling Coda: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, int64(readLimit)+1))
	if err != nil {
		return nil, -1, fmt.Errorf("reading a Coda answer: %w", err)
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if len(raw) > readLimit && !truncate {
			return nil, -1, fmt.Errorf("reading Coda: the answer is over %d MiB", readLimit>>20)
		}
		return raw, 0, nil
	}

	e := &apiError{Status: resp.StatusCode, Message: http.StatusText(resp.StatusCode)}
	var eb struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(raw, &eb) == nil && strings.TrimSpace(eb.Message) != "" {
		e.Message = capText(oneLine(eb.Message), maxErrorMessage)
	}
	switch resp.StatusCode {
	case http.StatusTooManyRequests:
		// Coda refuses a request over the limit before acting on it, so even a change is safe to send again.
		if d, ok := retryAfter(resp.Header.Get("Retry-After"), c.now()); ok {
			if d > maxBackoff {
				return nil, -1, e
			}
			return nil, max(d, time.Second), e
		}
		return nil, 0, e
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		if read {
			return nil, 0, e
		}
	}
	return nil, -1, e
}

// retryAfter reads a Retry-After header in seconds or as an HTTP date.
func retryAfter(v string, now time.Time) (time.Duration, bool) {
	v = strings.TrimSpace(v)
	if v == "" {
		return 0, false
	}
	if n, err := strconv.Atoi(v); err == nil && n >= 0 {
		return time.Duration(n) * time.Second, true
	}
	if t, err := http.ParseTime(v); err == nil {
		return t.Sub(now), true
	}
	return 0, false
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

// stripControl drops control characters, so text from Coda cannot forge log lines.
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

// timestamp normalises a Coda timestamp to RFC 3339 in UTC, or "" when it is not one.
func timestamp(s string) string {
	t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s))
	if err != nil {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func pathID(id string) string { return url.PathEscape(id) }
