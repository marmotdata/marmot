package collibra

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// pageSize is the page size asked for; the Core API allows up to 1000.
	pageSize = 1000
	// batchSize is the number of resource IDs sent in one responsibilities request, small enough to keep the URL short.
	batchSize = 50
	// maxResponseBytes caps one response body; a larger one fails the run rather than being cut short.
	maxResponseBytes = 64 << 20
	// maxAttempts bounds the tries of a request the server throttles.
	maxAttempts = 4
	// maxPages stops a server that keeps returning a cursor from paging forever.
	maxPages = 100000
)

// apiError is an error answer from Collibra. The body is not kept: it can echo the request.
type apiError struct {
	Status int
	Path   string
}

func (e *apiError) Error() string {
	if e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden {
		return fmt.Sprintf("%s: HTTP %d %s; check the credentials and that the user can read this resource", e.Path, e.Status, http.StatusText(e.Status))
	}
	return fmt.Sprintf("%s: HTTP %d %s", e.Path, e.Status, http.StatusText(e.Status))
}

// client is a small typed client for the parts of the Collibra Core API 2.0 the plugin reads.
type client struct {
	http     *http.Client
	base     string // .../rest/2.0
	username string
	password string
	token    string
	timeout  time.Duration
	sleep    func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, cfg *Config) *client {
	transport := pluginsdk.HTTPTransport(ctx)
	if cfg.InsecureSkipVerify {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in for self-signed servers
	}
	return &client{
		http:     &http.Client{Transport: transport},
		base:     cfg.URL + "/rest/2.0",
		username: cfg.Username,
		password: cfg.Password,
		token:    cfg.Token,
		timeout:  time.Duration(cfg.TimeoutSeconds) * time.Second,
		sleep:    sleepCtx,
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

// get sends one GET and decodes the JSON answer into out. A 429 or 503 is retried as long as the server asks, up to maxAttempts.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	rawURL := c.base + path
	if len(query) > 0 {
		rawURL += "?" + query.Encode()
	}
	for attempt := 1; ; attempt++ {
		status, wait, err := c.once(ctx, rawURL, path, out)
		if err == nil {
			return nil
		}
		if (status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable) || attempt == maxAttempts {
			return err
		}
		if err := c.sleep(ctx, wait); err != nil {
			return err
		}
	}
}

func (c *client) once(ctx context.Context, rawURL, path string, out any) (int, time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("building the request to %s: %w", path, err)
	}
	req.Header.Set("Accept", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	} else {
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, 0, fmt.Errorf("%s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return resp.StatusCode, 0, fmt.Errorf("%s: reading the response: %w", path, err)
	}
	if len(raw) > maxResponseBytes {
		return resp.StatusCode, 0, fmt.Errorf("%s: response larger than %d MiB", path, maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp.StatusCode, retryAfter(resp.Header.Get("Retry-After")), &apiError{Status: resp.StatusCode, Path: path}
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return resp.StatusCode, 0, fmt.Errorf("%s: decoding the response: %w", path, err)
	}
	return resp.StatusCode, 0, nil
}

// retryAfter reads a Retry-After header in seconds, defaulting to two seconds and capping at a minute.
func retryAfter(h string) time.Duration {
	secs, err := strconv.Atoi(strings.TrimSpace(h))
	if err != nil || secs <= 0 {
		return 2 * time.Second
	}
	return min(time.Duration(secs)*time.Second, time.Minute)
}

// cursorAll pages through a list endpoint with cursor paging: the first request sends an empty cursor and each next one the nextCursor of the last answer, until an answer has none.
func cursorAll[T any](ctx context.Context, c *client, path string, query url.Values) ([]T, error) {
	q := cloneValues(query)
	q.Set("limit", strconv.Itoa(pageSize))
	q.Set("cursor", "")
	var out []T
	for range maxPages {
		var p page[T]
		if err := c.get(ctx, path, q, &p); err != nil {
			return nil, err
		}
		out = append(out, p.Results...)
		if p.NextCursor == "" || len(p.Results) == 0 {
			return out, nil
		}
		q.Set("cursor", p.NextCursor)
	}
	return nil, fmt.Errorf("%s: more than %d pages", path, maxPages)
}

// offsetAll pages through a list endpoint that only offers offset paging, until a page comes back short.
func offsetAll[T any](ctx context.Context, c *client, path string, query url.Values) ([]T, error) {
	q := cloneValues(query)
	q.Set("limit", strconv.Itoa(pageSize))
	var out []T
	for n := range maxPages {
		q.Set("offset", strconv.Itoa(n*pageSize))
		var p page[T]
		if err := c.get(ctx, path, q, &p); err != nil {
			return nil, err
		}
		out = append(out, p.Results...)
		if len(p.Results) < pageSize {
			return out, nil
		}
	}
	return nil, fmt.Errorf("%s: more than %d pages", path, maxPages)
}

func cloneValues(v url.Values) url.Values {
	out := url.Values{}
	for k, vs := range v {
		out[k] = append([]string(nil), vs...)
	}
	return out
}

func (c *client) assetTypes(ctx context.Context) ([]assetType, error) {
	return offsetAll[assetType](ctx, c, "/assetTypes", nil)
}

func (c *client) communities(ctx context.Context) ([]community, error) {
	return cursorAll[community](ctx, c, "/communities", nil)
}

func (c *client) domains(ctx context.Context) ([]domain, error) {
	return cursorAll[domain](ctx, c, "/domains", nil)
}

// assets lists the assets of one domain, of the given asset types and their subtypes when types is not empty.
func (c *client) assets(ctx context.Context, domainID string, types []string) ([]asset, error) {
	q := url.Values{"domainId": {domainID}}
	if len(types) > 0 {
		q["typePublicIds"] = types
		q.Set("typeInheritance", "true")
	}
	return cursorAll[asset](ctx, c, "/assets", q)
}

func (c *client) attributes(ctx context.Context, assetID string) ([]attribute, error) {
	return cursorAll[attribute](ctx, c, "/attributes", url.Values{"assetId": {assetID}})
}

func (c *client) tags(ctx context.Context) ([]tag, error) {
	return offsetAll[tag](ctx, c, "/tags", nil)
}

// taggedAssets lists every asset carrying one tag.
func (c *client) taggedAssets(ctx context.Context, name string) ([]asset, error) {
	return cursorAll[asset](ctx, c, "/assets", url.Values{"tagNames": {name}})
}

func (c *client) relationTypes(ctx context.Context) ([]relationType, error) {
	return offsetAll[relationType](ctx, c, "/relationTypes", nil)
}

func (c *client) relations(ctx context.Context, relationTypeID string) ([]relation, error) {
	return cursorAll[relation](ctx, c, "/relations", url.Values{"relationTypeId": {relationTypeID}})
}

// responsibilities lists the responsibilities assigned directly to the given resources, inherited ones left out.
func (c *client) responsibilities(ctx context.Context, resourceIDs []string) ([]responsibility, error) {
	return offsetAll[responsibility](ctx, c, "/responsibilities", url.Values{
		"resourceIds":      resourceIDs,
		"includeInherited": {"false"},
		"type":             {"RESOURCE"},
	})
}

func (c *client) user(ctx context.Context, id string) (user, error) {
	var u user
	err := c.get(ctx, "/users/"+url.PathEscape(id), nil, &u)
	return u, err
}

func (c *client) userGroup(ctx context.Context, id string) (userGroup, error) {
	var g userGroup
	err := c.get(ctx, "/userGroups/"+url.PathEscape(id), nil, &g)
	return g, err
}
