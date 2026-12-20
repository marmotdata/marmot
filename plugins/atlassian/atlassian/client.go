package atlassian

import (
	"bytes"
	"context"
	"encoding/base64"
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
	// defaultGatewayURL is where an OAuth access token is used: Atlassian
	// serves each site's APIs under /ex/<product>/<cloud id> there.
	defaultGatewayURL = "https://api.atlassian.com"
	maxResponseBytes  = 32 << 20
	maxErrorMessage   = 300
	requestTimeout    = 60 * time.Second
	maxRetries        = 4
	// maxBackoff bounds one wait. A quota that resets in an hour is
	// reported, not slept through.
	maxBackoff = 60 * time.Second
)

// apiError is a response outside 2xx. Its message is Atlassian's own,
// never the request, so a credential cannot end up in it.
type apiError struct {
	Status  int
	Method  string
	Path    string
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Atlassian %s %s: %d %s", e.Method, e.Path, e.Status, e.Message)
}

// client calls Jira and Confluence. With an OAuth token it goes through
// the gateway as /ex/jira/<cloud id> and /ex/confluence/<cloud id>; with
// an email and API token it calls the site itself.
type client struct {
	auth string
	// jira and confluence are the API roots each product's paths hang
	// off, without a trailing slash.
	jira       string
	confluence string
	// site is the site's web root, such as https://acme.atlassian.net,
	// which links point at.
	site  string
	http  *http.Client
	sleep func(context.Context, time.Duration) error
	// userAgent replaces the default User-Agent, so a change a tool makes
	// names the task run in Atlassian's audit log.
	userAgent string
}

func newHTTPClient() *http.Client {
	return &http.Client{
		Timeout: requestTimeout,
		// Nothing the plugin calls should redirect, and a redirect to
		// another host must not carry the credential on.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// basicAuth is the Authorization header for an email and API token.
func basicAuth(email, token string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(email+":"+token))
}

// parseSiteURL accepts an https site root, and plain http only on a
// loopback address, and returns it as scheme://host.
func parseSiteURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("site_url %q is not a URL", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("site_url %q must not carry credentials, a query or a fragment", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return "", fmt.Errorf("site_url %q must use https", raw)
		}
	default:
		return "", fmt.Errorf("site_url %q must use https", raw)
	}
	return u.Scheme + "://" + u.Host, nil
}

// resource is one site an OAuth token can reach.
type resource struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	URL    string   `json:"url"`
	Scopes []string `json:"scopes"`
}

// gatewayClient builds a client for an OAuth access token: it finds the
// site's cloud id among the sites the token was granted. With no site
// configured, a token granted exactly one site uses that one.
func gatewayClient(ctx context.Context, gateway, token, site string) (*client, error) {
	if gateway == "" {
		gateway = defaultGatewayURL
	}
	c := &client{auth: "Bearer " + token, http: newHTTPClient(), sleep: sleepContext}
	var resources []resource
	if err := c.get(ctx, gateway, "/oauth/token/accessible-resources", nil, &resources); err != nil {
		return nil, fmt.Errorf("listing the Atlassian sites the token can reach: %w", err)
	}
	var chosen *resource
	var seen []string
	for i := range resources {
		r := &resources[i]
		root, err := parseSiteURL(r.URL)
		if err != nil {
			continue
		}
		if !contains(seen, root) {
			seen = append(seen, root)
		}
		if site == "" || strings.EqualFold(root, site) {
			if chosen != nil && chosen.ID != r.ID {
				return nil, fmt.Errorf("the token reaches several Atlassian sites (%s); set the site to catalogue", strings.Join(seen, ", "))
			}
			if chosen == nil {
				chosen = r
			}
		}
	}
	if chosen == nil {
		if site == "" {
			return nil, errors.New("the token does not reach any Atlassian site")
		}
		return nil, fmt.Errorf("the token cannot reach %s; it reaches %s", site, strings.Join(seen, ", "))
	}
	if site == "" && len(seen) > 1 {
		return nil, fmt.Errorf("the token reaches several Atlassian sites (%s); set the site to catalogue", strings.Join(seen, ", "))
	}
	c.site, _ = parseSiteURL(chosen.URL)
	id := url.PathEscape(chosen.ID)
	c.jira = strings.TrimRight(gateway, "/") + "/ex/jira/" + id
	c.confluence = strings.TrimRight(gateway, "/") + "/ex/confluence/" + id
	return c, nil
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// get reads one JSON resource. Every call discovery makes is a read, so
// a rate-limited answer is retried after the wait Atlassian asks for.
func (c *client) get(ctx context.Context, base, path string, query url.Values, out any) error {
	return c.do(ctx, http.MethodGet, base, path, query, nil, out)
}

// post sends a read that takes a body, such as looking up users in bulk.
func (c *client) post(ctx context.Context, base, path string, body, out any) error {
	return c.do(ctx, http.MethodPost, base, path, nil, body, out)
}

// write sends a change a tool makes. A rate-limited answer is retried like
// a read's, since Atlassian has not acted on a request it turned away.
func (c *client) write(ctx context.Context, method, base, path string, query url.Values, body, out any) error {
	return c.do(ctx, method, base, path, query, body, out)
}

// statusOf returns the HTTP status of an Atlassian error, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

func (c *client) do(ctx context.Context, method, base, path string, query url.Values, body, out any) error {
	target := strings.TrimRight(base, "/") + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding the request to %s: %w", path, err)
		}
	}
	for attempt := 0; ; attempt++ {
		wait, err := c.send(ctx, method, target, path, data, out)
		if wait <= 0 || attempt == maxRetries {
			return err
		}
		log.Warn().Str("path", path).Dur("wait", wait).Msg("Atlassian rate limit, waiting before retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

// retryWait is how long a turned-away request should wait, or zero when
// it should not be retried: 429 is a rate limit, and a 503 that says how
// long to wait is treated the same.
func retryWait(resp *http.Response) time.Duration {
	header := strings.TrimSpace(resp.Header.Get("Retry-After"))
	switch {
	case resp.StatusCode == http.StatusTooManyRequests:
	case resp.StatusCode == http.StatusServiceUnavailable && header != "":
	default:
		return 0
	}
	wait := 5 * time.Second
	if s, err := strconv.Atoi(header); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

func (c *client) send(ctx context.Context, method, target, label string, data []byte, out any) (time.Duration, error) {
	var reader io.Reader
	if data != nil {
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return 0, fmt.Errorf("building the request to %s: %w", label, err)
	}
	req.Header.Set("Authorization", c.auth)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", firstNonEmpty(c.userAgent, "marmot-plugin-atlassian"))
	if data != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("calling Atlassian %s %s: %w", method, label, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<10))
		return retryWait(resp), &apiError{Status: resp.StatusCode, Method: method, Path: label, Message: capText(stripControl(errorMessage(raw, resp.StatusCode)), maxErrorMessage)}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, fmt.Errorf("reading Atlassian %s %s: %w", method, label, err)
	}
	if len(raw) > maxResponseBytes {
		return 0, fmt.Errorf("reading Atlassian %s %s: the response is over %d MiB", method, label, maxResponseBytes>>20)
	}
	// A write that answers with no content, such as a transition, is
	// asked for with no out.
	if out == nil {
		return 0, nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return 0, fmt.Errorf("decoding Atlassian %s %s: %w", method, label, err)
	}
	return 0, nil
}

// errorMessage pulls the message out of the error shapes Jira and
// Confluence use.
func errorMessage(raw []byte, status int) string {
	var e struct {
		Message       string   `json:"message"`
		ErrorMessages []string `json:"errorMessages"`
		Errors        []struct {
			Title  string `json:"title"`
			Detail string `json:"detail"`
		} `json:"errors"`
	}
	_ = json.Unmarshal(raw, &e)
	switch {
	case len(e.ErrorMessages) > 0:
		return strings.Join(e.ErrorMessages, "; ")
	case len(e.Errors) > 0:
		return strings.TrimSpace(e.Errors[0].Title + " " + e.Errors[0].Detail)
	case e.Message != "":
		return e.Message
	}
	return http.StatusText(status)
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

// stripControl drops control characters, so text from Atlassian cannot
// forge log lines.
func stripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
}
