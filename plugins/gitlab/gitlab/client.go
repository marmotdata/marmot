package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/rs/zerolog/log"
)

const (
	defaultInstanceURL = "https://gitlab.com"
	pageSize           = 100
	maxResponseBytes   = 32 << 20
	maxErrorMessage    = 300
	requestTimeout     = 60 * time.Second
	maxRetries         = 4
	// maxBackoff bounds one wait; a limit that resets later is reported,
	// not slept through.
	maxBackoff = 60 * time.Second
)

// apiError is a GitLab response outside 2xx. Its message is GitLab's
// own, never the request, so the token cannot end up in it.
type apiError struct {
	Method  string
	Status  int
	Path    string
	Message string
}

func (e *apiError) Error() string {
	method := e.Method
	if method == "" {
		method = http.MethodGet
	}
	return fmt.Sprintf("GitLab %s %s: %d %s", method, e.Path, e.Status, e.Message)
}

func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

// refused reports whether GitLab said that the token may not read something or that it isn't there, and not that it could not answer now.
func refused(err error) bool {
	return statusOf(err) == http.StatusForbidden || isNotFound(err)
}

func isNotFound(err error) bool { return statusOf(err) == http.StatusNotFound }

type client struct {
	// base is the instance's API root, such as https://gitlab.com/api/v4.
	base  *url.URL
	token string
	// userAgent names the plugin, and for tools the task run asking.
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
}

// parseInstanceURL accepts an https instance root, and plain http only
// on a loopback address, so the token never crosses a network in the
// clear. A path is kept, for an instance served under one.
func parseInstanceURL(raw string) (*url.URL, error) {
	if strings.TrimSpace(raw) == "" {
		raw = defaultInstanceURL
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("instance_url %q is not a URL", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("instance_url %q must not carry credentials, a query or a fragment", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, fmt.Errorf("instance_url %q must use https", raw)
		}
	default:
		return nil, fmt.Errorf("instance_url %q must use https", raw)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

func newClient(instance *url.URL, token string) *client {
	base := *instance
	base.Path += "/api/v4"
	return &client{
		base:      &base,
		token:     token,
		userAgent: "marmot-plugin-gitlab",
		http: &http.Client{
			Timeout:       requestTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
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

func (c *client) url(path string, query url.Values) string {
	u := c.base.Scheme + "://" + c.base.Host + c.base.Path + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

// get reads one resource into out, which may be nil for a raw body.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	_, _, err := c.getURL(ctx, c.url(path, query), path, out, false)
	return err
}

// getRaw reads one resource as text, up to limit bytes.
func (c *client) getRaw(ctx context.Context, path string, query url.Values) (string, error) {
	_, body, err := c.getURL(ctx, c.url(path, query), path, nil, true)
	return body, err
}

// do sends one request with an optional JSON body, decoding the answer
// into out unless out is nil.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding the request to %s: %w", path, err)
		}
	}
	for attempt := 0; ; attempt++ {
		_, _, wait, err := c.send(ctx, method, c.url(path, query), path, data, out, out == nil)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Str("path", path).Dur("wait", wait).Msg("GitLab rate limit, waiting before retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// getURL sends a GET, retrying a rate-limited answer after the wait
// GitLab asks for.
func (c *client) getURL(ctx context.Context, target, label string, out any, raw bool) (http.Header, string, error) {
	for attempt := 0; ; attempt++ {
		header, body, wait, err := c.send(ctx, http.MethodGet, target, label, nil, out, raw)
		if wait <= 0 || attempt == maxRetries {
			return header, body, err
		}
		log.Warn().Str("path", label).Dur("wait", wait).Msg("GitLab rate limit, waiting before retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return nil, "", err
		}
	}
}

// retryWait is how long a rate-limited request should wait: Retry-After
// when given, else until RateLimit-Reset, else a minute.
func retryWait(resp *http.Response) time.Duration {
	if resp.StatusCode != http.StatusTooManyRequests {
		return 0
	}
	wait := time.Minute
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	} else if reset, err := strconv.ParseInt(resp.Header.Get("RateLimit-Reset"), 10, 64); err == nil {
		wait = time.Until(time.Unix(reset, 0))
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

func (c *client) send(ctx context.Context, method, target, label string, payload []byte, out any, raw bool) (http.Header, string, time.Duration, error) {
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, "", 0, fmt.Errorf("building the request to %s: %w", label, err)
	}
	// GitLab takes personal, group and project access tokens as well as
	// OAuth access tokens as a Bearer token.
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.userAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, "", 0, fmt.Errorf("GitLab %s %s: %w", method, label, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		var msg struct {
			Message any    `json:"message"`
			Error   string `json:"error"`
		}
		_ = json.Unmarshal(data, &msg)
		text := http.StatusText(resp.StatusCode)
		switch m := msg.Message.(type) {
		case string:
			text = m
		case nil:
			if msg.Error != "" {
				text = msg.Error
			}
		default:
			if b, err := json.Marshal(m); err == nil {
				text = string(b)
			}
		}
		return nil, "", retryWait(resp), &apiError{Method: method, Status: resp.StatusCode, Path: label, Message: capText(stripControl(text), maxErrorMessage)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, "", 0, fmt.Errorf("reading GitLab %s %s: %w", method, label, err)
	}
	if len(data) > maxResponseBytes {
		return nil, "", 0, fmt.Errorf("GitLab %s %s: the response is over %d MiB", method, label, maxResponseBytes>>20)
	}
	if raw {
		return resp.Header, string(data), 0, nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return nil, "", 0, fmt.Errorf("decoding GitLab %s %s: %w", method, label, err)
	}
	return resp.Header, "", 0, nil
}

var nextLink = regexp.MustCompile(`<([^>]+)>;\s*rel="next"`)

// getPaged follows Link headers until limit items are read or the pages
// run out. A next link is followed only on the instance's own API, so a
// forged header cannot send the token elsewhere.
func getPaged[T any](ctx context.Context, c *client, path string, query url.Values, limit int) ([]T, error) {
	out, _, err := getPages[T](ctx, c, path, query, limit)
	return out, err
}

// getAll is getPaged for a caller that must not miss an item: a next link it cannot follow is an error.
func getAll[T any](ctx context.Context, c *client, path string, query url.Values, limit int) ([]T, error) {
	out, foreign, err := getPages[T](ctx, c, path, query, limit)
	if err == nil && foreign {
		return nil, fmt.Errorf("GitLab gives the next page of %s at another address than instance_url, so not all of it can be read; set instance_url to GitLab's external URL", path)
	}
	return out, err
}

func getPages[T any](ctx context.Context, c *client, path string, query url.Values, limit int) (out []T, foreign bool, err error) {
	if query == nil {
		query = url.Values{}
	}
	query.Set("per_page", strconv.Itoa(min(max(limit, 1), pageSize)))
	target := c.url(path, query)
	for target != "" && len(out) < limit {
		var page []T
		header, _, err := c.getURL(ctx, target, path, &page, false)
		if err != nil {
			return out, false, err
		}
		out = append(out, page...)
		target = ""
		if m := nextLink.FindStringSubmatch(header.Get("Link")); m != nil && len(page) > 0 {
			next, err := url.Parse(m[1])
			if err == nil && next.Scheme == c.base.Scheme && plainHost(next) == plainHost(c.base) && strings.HasPrefix(next.Path, c.base.Path+"/") {
				target = next.String()
			} else {
				foreign = true
			}
		}
	}
	if len(out) > limit {
		out = out[:limit]
	}
	return out, foreign, nil
}

// plainHost is a URL's host as another spelling of it compares: lower case, without the scheme's own port.
func plainHost(u *url.URL) string {
	host := strings.ToLower(u.Host)
	return strings.TrimSuffix(host, map[string]string{"https": ":443", "http": ":80"}[u.Scheme])
}

// escapeID escapes a group or project path for use as an :id, which
// GitLab takes URL-encoded, slashes included.
func escapeID(path string) string {
	return url.PathEscape(path)
}

// capText cuts s to at most n bytes without splitting a character.
func capText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// stripControl drops control characters, so text from GitLab cannot
// forge log lines.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}
