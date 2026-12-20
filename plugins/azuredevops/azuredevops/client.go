package azuredevops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	// apiVersion is the Azure DevOps Services REST API version every request asks for.
	apiVersion = "7.1"
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer Retry-After is reported rather than slept through.
	maxBackoff = 60 * time.Second
	// maxPages bounds one paginated list, so a server that keeps handing out continuation tokens cannot page forever.
	maxPages = 1000
	// continuationHeader carries the token of the next page on the lists that page that way.
	continuationHeader = "X-Ms-Continuationtoken"
)

// endpoints are the hosts the plugin talks to. Azure DevOps Services serves releases and feeds from their own hosts, and Entra ID issues service principal tokens. There is no setting to change them, so a credential is only ever sent to Microsoft; tests point them at a fake.
type endpoints struct {
	core    string
	release string
	feeds   string
	login   string
}

func defaultEndpoints() endpoints {
	return endpoints{
		core:    "https://dev.azure.com",
		release: "https://vsrm.dev.azure.com",
		feeds:   "https://feeds.dev.azure.com",
		login:   "https://login.microsoftonline.com",
	}
}

// apiError is a failed Azure DevOps call. Its message is the service's own, never the request, so the credential cannot end up in it.
type apiError struct {
	Status  int
	TypeKey string
	Message string
}

func (e *apiError) Error() string {
	if e.TypeKey != "" {
		return fmt.Sprintf("Azure DevOps: %d %s: %s", e.Status, e.TypeKey, e.Message)
	}
	return fmt.Sprintf("Azure DevOps: %d %s", e.Status, e.Message)
}

func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

func isNotFound(err error) bool { return statusOf(err) == http.StatusNotFound }

// authorizer returns the Authorization header value for the next request.
type authorizer func(ctx context.Context) (string, error)

type client struct {
	ep        endpoints
	org       string
	auth      authorizer
	http      *http.Client
	userAgent string
	sleep     func(context.Context, time.Duration) error
}

func newClient(httpClient *http.Client, ep endpoints, org string, auth authorizer, userAgent string) *client {
	httpClient.Timeout = requestTimeout
	// Azure DevOps answers a request it cannot authenticate with a redirect to its sign-in page, and a redirect would carry the credential to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{ep: ep, org: org, auth: auth, http: httpClient, userAgent: userAgent, sleep: sleepCtx}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// coreURL is a URL on dev.azure.com under the organisation, with each segment escaped. A project of "" leaves it out, for organisation-wide calls.
func (c *client) coreURL(project string, segments ...string) string {
	return joinURL(c.ep.core, c.org, project, segments...)
}

func (c *client) releaseURL(project string, segments ...string) string {
	return joinURL(c.ep.release, c.org, project, segments...)
}

func (c *client) feedsURL(project string, segments ...string) string {
	return joinURL(c.ep.feeds, c.org, project, segments...)
}

func joinURL(base, org, project string, segments ...string) string {
	var b strings.Builder
	b.WriteString(strings.TrimRight(base, "/"))
	b.WriteString("/")
	b.WriteString(url.PathEscape(org))
	if project != "" {
		b.WriteString("/")
		b.WriteString(url.PathEscape(project))
	}
	for _, s := range segments {
		b.WriteString("/")
		b.WriteString(url.PathEscape(s))
	}
	return b.String()
}

// request is one call. contentType defaults to JSON when there is a body.
type request struct {
	method      string
	url         string
	query       url.Values
	body        any
	contentType string
}

// do sends one request and decodes a JSON answer into out. Reads and 429s are retried; a write that reached Azure DevOps and failed with a 5xx is not, since it may have been applied.
func (c *client) do(ctx context.Context, r request, out any) (http.Header, error) {
	var payload []byte
	if r.body != nil {
		var err error
		if payload, err = json.Marshal(r.body); err != nil {
			return nil, fmt.Errorf("encoding request: %w", err)
		}
	}
	q := url.Values{}
	for k, v := range r.query {
		q[k] = v
	}
	q.Set("api-version", apiVersion)
	u := r.url + "?" + q.Encode()

	for attempt := 0; ; attempt++ {
		header, err := c.auth(ctx)
		if err != nil {
			return nil, err
		}
		req, err := http.NewRequestWithContext(ctx, r.method, u, bytes.NewReader(payload))
		if err != nil {
			return nil, fmt.Errorf("building request: %w", err)
		}
		req.Header.Set("Authorization", header)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.userAgent)
		if r.body != nil {
			ct := r.contentType
			if ct == "" {
				ct = "application/json"
			}
			req.Header.Set("Content-Type", ct)
		}

		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if r.method == http.MethodGet && attempt < maxRetries {
				if err := c.sleep(ctx, backoff(attempt)); err != nil {
					return nil, err
				}
				continue
			}
			return nil, fmt.Errorf("calling Azure DevOps: %w", err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		resp.Body.Close()
		if readErr != nil {
			return nil, fmt.Errorf("reading Azure DevOps response: %w", readErr)
		}
		if len(raw) > maxResponseBytes {
			return nil, fmt.Errorf("Azure DevOps response is larger than %d bytes", maxResponseBytes)
		}

		retryable := resp.StatusCode == http.StatusTooManyRequests || (r.method == http.MethodGet && resp.StatusCode >= 500)
		if retryable && attempt < maxRetries {
			wait := backoff(attempt)
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if secs, err := strconv.Atoi(ra); err == nil {
					wait = time.Duration(secs) * time.Second
				}
			}
			if wait > maxBackoff {
				return nil, &apiError{Status: resp.StatusCode, Message: fmt.Sprintf("rate limited; Azure DevOps asks to wait %s", wait)}
			}
			if err := c.sleep(ctx, wait); err != nil {
				return nil, err
			}
			continue
		}

		// A credential Azure DevOps does not accept is answered with its sign-in page: a redirect, or a 203 with HTML.
		if resp.StatusCode == http.StatusNonAuthoritativeInfo || (resp.StatusCode >= 300 && resp.StatusCode < 400) {
			return nil, &apiError{Status: http.StatusUnauthorized, Message: "Azure DevOps did not accept the credential and answered with its sign-in page"}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			var e struct {
				Message string `json:"message"`
				TypeKey string `json:"typeKey"`
			}
			_ = json.Unmarshal(raw, &e)
			msg := e.Message
			if msg == "" {
				msg = http.StatusText(resp.StatusCode)
			}
			return nil, &apiError{Status: resp.StatusCode, TypeKey: clean(e.TypeKey), Message: clean(msg)}
		}
		if out == nil || resp.StatusCode == http.StatusNoContent {
			return resp.Header, nil
		}
		if mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type")); mt != "application/json" {
			return nil, &apiError{Status: http.StatusUnauthorized, Message: fmt.Sprintf("Azure DevOps answered with %q rather than JSON, which it does when it does not accept the credential", mt)}
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, fmt.Errorf("decoding Azure DevOps %s %s: %w", r.method, redact(r.url), err)
		}
		return resp.Header, nil
	}
}

// get is a GET decoding into out.
func (c *client) get(ctx context.Context, u string, query url.Values, out any) error {
	_, err := c.do(ctx, request{method: http.MethodGet, url: u, query: query}, out)
	return err
}

func backoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * 500 * time.Millisecond
}

// redact keeps only the path of a URL for an error message.
func redact(u string) string {
	if p, err := url.Parse(u); err == nil {
		return p.Path
	}
	return ""
}

// clean bounds a message from Azure DevOps and strips control characters, so it can go into an error and a log line.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if len(s) > maxErrorMessage {
		s = s[:maxErrorMessage] + "..."
	}
	return strings.TrimSpace(s)
}

// listResponse is the wrapper of every Azure DevOps list.
type listResponse[T any] struct {
	Count int `json:"count"`
	Value []T `json:"value"`
}

// listAll reads every page of a list that pages with a continuation token, which Azure DevOps returns in a header and takes back as the continuationToken parameter. top is the page size, or 0 for a list that takes none.
func listAll[T any](ctx context.Context, c *client, u string, query url.Values, top int) ([]T, error) {
	var all []T
	token := ""
	seen := map[string]bool{}
	for page := 0; page < maxPages; page++ {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		if top > 0 {
			q.Set("$top", strconv.Itoa(top))
		}
		if token != "" {
			q.Set("continuationToken", token)
		}
		var resp listResponse[T]
		header, err := c.do(ctx, request{method: http.MethodGet, url: u, query: q}, &resp)
		if err != nil {
			return nil, err
		}
		all = append(all, resp.Value...)
		token = header.Get(continuationHeader)
		if token == "" {
			return all, nil
		}
		if seen[token] {
			return nil, fmt.Errorf("Azure DevOps returned the continuation token of %s twice", redact(u))
		}
		seen[token] = true
	}
	return nil, fmt.Errorf("%s has more than %d pages", redact(u), maxPages)
}

// listSkip reads every page of a list that pages with $top and $skip, such as teams and pull requests.
func listSkip[T any](ctx context.Context, c *client, u string, query url.Values, top int) ([]T, error) {
	var all []T
	for page := 0; page < maxPages; page++ {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("$top", strconv.Itoa(top))
		if page > 0 {
			q.Set("$skip", strconv.Itoa(page*top))
		}
		var resp listResponse[T]
		if err := c.get(ctx, u, q, &resp); err != nil {
			return nil, err
		}
		all = append(all, resp.Value...)
		if len(resp.Value) < top {
			return all, nil
		}
	}
	return nil, fmt.Errorf("%s has more than %d pages", redact(u), maxPages)
}
