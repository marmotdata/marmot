package atlan

import (
	"bytes"
	"context"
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

// Atlan publishes an official Go SDK (github.com/atlanhq/atlan-go), but it keeps its client in a package-level variable shared by every caller, has no lineage or process models and decodes search results into a fixed set of asset structs, so the plugin speaks the few endpoints it needs itself: index search and the typedefs.

const (
	// pageSize is the number of assets asked for per search page.
	pageSize = 100
	// guidBatch is the number of GUIDs looked up per search, to keep each query small.
	guidBatch = 100
	// maxResponseBytes caps one response body; a larger one fails the run rather than being cut short.
	maxResponseBytes = 64 << 20
	// maxAttempts bounds the tries of a request the tenant throttles.
	maxAttempts = 4
)

// apiError is an error answer from Atlan. The body is not kept: it can echo the request.
type apiError struct {
	Status int
	Path   string
}

func (e *apiError) Error() string {
	switch e.Status {
	case http.StatusUnauthorized:
		return fmt.Sprintf("%s: HTTP 401: the API token was refused", e.Path)
	case http.StatusForbidden:
		return fmt.Sprintf("%s: HTTP 403: the API token may not read this", e.Path)
	}
	return fmt.Sprintf("%s: HTTP %d %s", e.Path, e.Status, http.StatusText(e.Status))
}

// client is a small typed client for the parts of Atlan's metadata API the plugin reads.
type client struct {
	http    *http.Client
	base    string // https://<tenant>.atlan.com/api/meta
	token   string
	timeout time.Duration
	sleep   func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, cfg *Config) *client {
	return &client{
		http:    &http.Client{Transport: pluginsdk.HTTPTransport(ctx)},
		base:    cfg.BaseURL + "/api/meta",
		token:   cfg.APIToken,
		timeout: time.Duration(cfg.TimeoutSeconds) * time.Second,
		sleep:   sleepCtx,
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

// do sends one request and decodes a JSON answer into out. A 429 or 503 is retried as long as the tenant asks, up to maxAttempts.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding the request: %w", err)
		}
	}
	rawURL := c.base + path
	if len(query) > 0 {
		rawURL += "?" + query.Encode()
	}
	for attempt := 1; ; attempt++ {
		status, wait, err := c.once(ctx, method, rawURL, "/api/meta"+path, payload, out)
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

func (c *client) once(ctx context.Context, method, rawURL, path string, payload []byte, out any) (int, time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return 0, 0, fmt.Errorf("building the request to %s: %w", path, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.token)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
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

// searchRequest is an IndexSearchRequest: an Elasticsearch query under dsl, with the attributes to return for each asset and for the assets its relationships point at.
type searchRequest struct {
	DSL                    searchDSL `json:"dsl"`
	Attributes             []string  `json:"attributes"`
	RelationAttributes     []string  `json:"relationAttributes"`
	SuppressLogs           bool      `json:"suppressLogs"`
	ShowSearchScore        bool      `json:"showSearchScore"`
	ExcludeMeanings        bool      `json:"excludeMeanings"`
	ExcludeClassifications bool      `json:"excludeClassifications"`
}

type searchDSL struct {
	From           int              `json:"from"`
	Size           int              `json:"size"`
	TrackTotalHits bool             `json:"track_total_hits"`
	Sort           []map[string]any `json:"sort"`
	Query          map[string]any   `json:"query"`
}

// relationAttributes are what the plugin needs of a related asset to name it.
var relationAttributes = []string{"name", "qualifiedName", "connectorName"}

// search pages through every asset matching a query, sorted by GUID so pages do not shift, until the count is reached or a page comes back empty. The next page starts after what came back, in case the tenant returns fewer than asked for.
func (c *client) search(ctx context.Context, query map[string]any, attributes []string) ([]entity, error) {
	var out []entity
	for from := 0; ; {
		req := searchRequest{
			DSL: searchDSL{
				From: from, Size: pageSize, TrackTotalHits: true,
				Sort:  []map[string]any{{"__guid": map[string]any{"order": "asc"}}},
				Query: query,
			},
			Attributes:         attributes,
			RelationAttributes: relationAttributes,
			SuppressLogs:       true,
		}
		var resp searchResponse
		if err := c.do(ctx, http.MethodPost, "/search/indexsearch", nil, req, &resp); err != nil {
			return nil, err
		}
		out = append(out, resp.Entities...)
		from += len(resp.Entities)
		if len(resp.Entities) == 0 || int64(from) >= resp.ApproximateCount {
			return out, nil
		}
	}
}

// typedefs reads the definitions of one type category, CLASSIFICATION or BUSINESS_METADATA.
func (c *client) typedefs(ctx context.Context, category string) (*typedefResponse, error) {
	var out typedefResponse
	if err := c.do(ctx, http.MethodGet, "/types/typedefs/", url.Values{"type": {category}}, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
