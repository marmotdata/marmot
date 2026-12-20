package gitea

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
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/rs/zerolog/log"
)

const (
	// pageSize is Gitea's default MAX_RESPONSE_ITEMS. A server set lower answers with fewer per page, which paging copes with.
	pageSize         = 50
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a limit that resets later is reported, not slept through.
	maxBackoff = 60 * time.Second
)

// apiError is a Gitea response outside 2xx. Its message is Gitea's own, never the request, so the token cannot end up in it.
type apiError struct {
	Method  string
	Status  int
	Path    string
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Gitea %s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

func isNotFound(err error) bool { return statusOf(err) == http.StatusNotFound }

// errTooMany is returned when a list is longer than the plugin reads, so the run fails rather than leave the rest out, which would read as removed.
var errTooMany = errors.New("more items than the plugin reads in one run")

type client struct {
	// web is the server's root, such as https://git.example.com, and base its API root under it.
	web       *url.URL
	base      *url.URL
	token     string
	userAgent string
	http      *http.Client
	sleep     func(context.Context, time.Duration) error
}

// parseServerURL accepts an https server root, and plain http only on a loopback address, so the token never crosses a network in the clear. A path is kept, for a server served under one.
func parseServerURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("url is required: the address of the Gitea or Forgejo server")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return nil, fmt.Errorf("url %q is not a URL", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("url %q must not carry credentials, a query or a fragment", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, fmt.Errorf("url %q must use https", raw)
		}
	default:
		return nil, fmt.Errorf("url %q must use https", raw)
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/api/v1")
	u.RawPath = ""
	return u, nil
}

func newClient(server *url.URL, token, userAgent string) *client {
	web := *server
	base := *server
	base.Path += "/api/v1"
	return &client{
		web:       &web,
		base:      &base,
		token:     token,
		userAgent: userAgent,
		http: &http.Client{
			Timeout: requestTimeout,
			// A redirect could carry the token to another host.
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

// webURL is a page on the server, for links where Gitea does not send one.
func (c *client) webURL(path string) string {
	return c.web.Scheme + "://" + c.web.Host + c.web.Path + path
}

func (c *client) url(path string, query url.Values) string {
	u := c.base.Scheme + "://" + c.base.Host + c.base.Path + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

// get reads one resource into out.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	_, err := c.do(ctx, http.MethodGet, path, query, nil, out)
	return err
}

// do sends one request with a JSON body when body is not nil, decoding the answer into out when out is not nil. A rate-limited request is retried after the wait Gitea asks for: Gitea answers 429 before it acts, so retrying a write cannot apply it twice.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any) (http.Header, error) {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, fmt.Errorf("encoding the request to %s: %w", path, err)
		}
	}
	for attempt := 0; ; attempt++ {
		header, wait, err := c.send(ctx, method, path, c.url(path, query), payload, out)
		if wait <= 0 || attempt == maxRetries {
			return header, err
		}
		log.Warn().Str("path", path).Dur("wait", wait).Msg("Gitea rate limit, waiting before retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

// retryWait is how long a rate-limited request should wait: Retry-After when given, else a minute.
func retryWait(resp *http.Response) time.Duration {
	if resp.StatusCode != http.StatusTooManyRequests {
		return 0
	}
	wait := time.Minute
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

func (c *client) send(ctx context.Context, method, label, target string, payload []byte, out any) (http.Header, time.Duration, error) {
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, 0, fmt.Errorf("building the request to %s: %w", label, err)
	}
	// Gitea and Forgejo take access tokens and OAuth access tokens alike in this header.
	if c.token != "" {
		req.Header.Set("Authorization", "token "+c.token)
	}
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("User-Agent", c.userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, fmt.Errorf("Gitea %s %s: %w", method, label, err) //nolint:staticcheck // ST1005: Gitea is a name
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		var msg struct {
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &msg)
		text := msg.Message
		if text == "" {
			text = http.StatusText(resp.StatusCode)
		}
		return nil, retryWait(resp), &apiError{Method: method, Status: resp.StatusCode, Path: label, Message: capText(oneLine(text), maxErrorMessage)}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, 0, fmt.Errorf("reading Gitea %s %s: %w", method, label, err)
	}
	if len(data) > maxResponseBytes {
		return nil, 0, fmt.Errorf("Gitea %s %s: the response is over %d MiB", method, label, maxResponseBytes>>20) //nolint:staticcheck // ST1005: Gitea is a name
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return nil, 0, fmt.Errorf("decoding Gitea %s %s: %w", method, label, err)
		}
	}
	return resp.Header, 0, nil
}

// getPaged reads every page of a list, up to limit items; a longer list is errTooMany. A server may answer with fewer items than asked for, so pages are read until X-Total-Count is reached, or while a Link header names a next page; an answer with neither is the whole list, as some endpoints ignore paging.
func getPaged[T any](ctx context.Context, c *client, path string, query url.Values, limit int) ([]T, error) {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	q.Set("limit", strconv.Itoa(pageSize))
	var out []T
	for page := 1; ; page++ {
		q.Set("page", strconv.Itoa(page))
		var items []T
		header, err := c.do(ctx, http.MethodGet, path, q, nil, &items)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if len(out) > limit {
			return nil, fmt.Errorf("%s lists %w (%d)", path, errTooMany, limit)
		}
		if len(items) == 0 {
			return out, nil
		}
		if total, err := strconv.Atoi(header.Get("X-Total-Count")); err == nil {
			if len(out) >= total {
				return out, nil
			}
			continue
		}
		if !hasNext(header) {
			return out, nil
		}
	}
}

// hasNext reports whether a Link header names a next page.
func hasNext(header http.Header) bool {
	for _, link := range header.Values("Link") {
		if strings.Contains(link, `rel="next"`) {
			return true
		}
	}
	return false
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

// stripControl drops control characters other than newlines and tabs, so text from Gitea cannot forge log lines or hide layout.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if (unicode.IsControl(r) && r != '\n' && r != '\t') || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// oneLine is stripControl with line breaks and tabs turned into spaces, for titles and messages.
func oneLine(s string) string {
	return strings.TrimSpace(strings.Join(strings.Fields(stripControl(s)), " "))
}

// repoPath is the API path of a repository.
func repoPath(owner, repo string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

// escapePath escapes each segment of a file path or branch name, keeping the slashes between them.
func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}
