package atlas

import (
	"bytes"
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

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/Azure/azure-sdk-for-go/sdk/azidentity"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// purviewScope is the token scope of the Purview data plane.
	purviewScope = "https://purview.azure.net/.default"
	// purviewAPIVersion is the stable Data Map API version the plugin speaks, which Purview's search requires.
	purviewAPIVersion = "2023-09-01"
	// defaultAtlasSearchType covers every dataset and process: Atlas's basic search needs a type, and every entity type but the internal ones is a subtype of Asset.
	defaultAtlasSearchType = "Asset"
	// pageSize is the number of entities asked for per search page and glossary page.
	pageSize = 100
	// purviewPageSize is the page size of Purview's search, which allows up to 1000.
	purviewPageSize = 1000
	// bulkSize is the number of entities read per bulk request, small enough to keep the URL short.
	bulkSize = 50
	// maxResponseBytes caps one response body; a larger one fails the run rather than being cut short.
	maxResponseBytes = 64 << 20
	// maxAttempts bounds the tries of a request the server throttles.
	maxAttempts = 4
)

// apiError is an error answer from Atlas or Purview. The body is not kept: it can echo the request.
type apiError struct {
	Status int
	Path   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s: HTTP %d %s", e.Path, e.Status, http.StatusText(e.Status))
}

// client is a small typed client for the parts of the Atlas v2 API the plugin reads, on an Atlas server or a Purview account.
type client struct {
	http    *http.Client
	flavor  string
	base    string // .../api/atlas/v2
	search  string // Purview's search query endpoint
	user    string
	pass    string
	cred    azcore.TokenCredential
	timeout time.Duration
	sleep   func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, cfg *Config, s *Source) (*client, error) {
	transport := pluginsdk.HTTPTransport(ctx)
	if cfg.Flavor == flavorAtlas && cfg.InsecureSkipVerify {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in for self-signed servers
	}
	c := &client{
		http:    &http.Client{Transport: transport},
		flavor:  cfg.Flavor,
		timeout: time.Duration(cfg.TimeoutSeconds) * time.Second,
		sleep:   sleepCtx,
	}
	if cfg.Flavor == flavorAtlas {
		c.base = cfg.URL + "/api/atlas/v2"
		c.user, c.pass = cfg.Username, cfg.Password
		return c, nil
	}

	endpoint := "https://" + strings.ToLower(cfg.Account) + ".purview.azure.com"
	if s != nil && s.purviewBase != "" {
		endpoint = s.purviewBase
	}
	c.base = endpoint + "/datamap/api/atlas/v2"
	c.search = endpoint + "/datamap/api/search/query"
	if s != nil && s.credential != nil {
		c.cred = s.credential
		return c, nil
	}
	cred, err := azidentity.NewClientSecretCredential(cfg.TenantID, cfg.ClientID, cfg.ClientSecret, &azidentity.ClientSecretCredentialOptions{
		ClientOptions: azcore.ClientOptions{Transport: &http.Client{Transport: pluginsdk.HTTPTransport(ctx), Timeout: c.timeout}},
	})
	if err != nil {
		return nil, fmt.Errorf("creating the Entra ID credential: %w", err)
	}
	c.cred = cred
	return c, nil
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

// do sends one request and decodes a JSON answer into out. A 429 or 503 is retried as long as the server asks, up to maxAttempts.
func (c *client) do(ctx context.Context, method, rawURL string, body, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding the request: %w", err)
		}
	}
	path := rawURL
	if u, err := url.Parse(rawURL); err == nil {
		path = u.Path
	}

	for attempt := 1; ; attempt++ {
		status, retryAfter, err := c.once(ctx, method, rawURL, path, payload, out)
		if err == nil {
			return nil
		}
		if (status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable) || attempt == maxAttempts {
			return err
		}
		if err := c.sleep(ctx, retryAfter); err != nil {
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
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case c.cred != nil:
		tok, err := c.cred.GetToken(ctx, policy.TokenRequestOptions{Scopes: []string{purviewScope}})
		if err != nil {
			// The error's text can echo the request, so it is not passed on.
			return 0, 0, fmt.Errorf("signing in to Entra ID for Purview failed; check the tenant ID, client ID and client secret")
		}
		req.Header.Set("Authorization", "Bearer "+tok.Token)
	case c.user != "":
		req.SetBasicAuth(c.user, c.pass)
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
	if out == nil {
		return resp.StatusCode, 0, nil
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

// atlasURL builds a URL below the Atlas v2 base. Purview gets its API version on the operations its specification declares it for.
func (c *client) atlasURL(path string, query url.Values, versioned bool) string {
	if query == nil {
		query = url.Values{}
	}
	if versioned && c.flavor == flavorPurview {
		query.Set("api-version", purviewAPIVersion)
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	return u
}

// searchAtlas pages through Atlas's basic search for one type, subtypes included.
func (c *client) searchAtlas(ctx context.Context, typeName, query string) ([]searchHeader, error) {
	var out []searchHeader
	for offset := 0; ; offset += pageSize {
		body := map[string]any{
			"typeName":               typeName,
			"excludeDeletedEntities": true,
			"includeSubTypes":        true,
			"limit":                  pageSize,
			"offset":                 offset,
		}
		if query != "" {
			body["query"] = query
		}
		var resp struct {
			Entities []struct {
				GUID     string `json:"guid"`
				TypeName string `json:"typeName"`
				Status   string `json:"status"`
			} `json:"entities"`
		}
		if err := c.do(ctx, http.MethodPost, c.atlasURL("/search/basic", nil, false), body, &resp); err != nil {
			return nil, fmt.Errorf("searching Atlas for %s entities: %w", typeName, err)
		}
		for _, e := range resp.Entities {
			out = append(out, searchHeader{GUID: e.GUID, TypeName: e.TypeName, Deleted: strings.EqualFold(e.Status, "DELETED")})
		}
		if len(resp.Entities) < pageSize {
			return out, nil
		}
	}
}

// searchPurview pages through Purview's search with a filter on entity types and collections.
func (c *client) searchPurview(ctx context.Context, typeNames, collections []string, keywords string) ([]searchHeader, error) {
	var and []any
	if f := anyOf("entityType", typeNames); f != nil {
		and = append(and, f)
	}
	if f := anyOf("collectionId", collections); f != nil {
		and = append(and, f)
	}

	var out []searchHeader
	token := ""
	for {
		body := map[string]any{"limit": purviewPageSize}
		if keywords != "" {
			body["keywords"] = keywords
		}
		if len(and) > 0 {
			body["filter"] = map[string]any{"and": and}
		}
		if token != "" {
			body["continuationToken"] = token
		}
		var resp struct {
			ContinuationToken string `json:"continuationToken"`
			Value             []struct {
				ID         string `json:"id"`
				EntityType string `json:"entityType"`
				ObjectType string `json:"objectType"`
			} `json:"value"`
		}
		u := c.search + "?" + url.Values{"api-version": {purviewAPIVersion}}.Encode()
		if err := c.do(ctx, http.MethodPost, u, body, &resp); err != nil {
			return nil, fmt.Errorf("searching Purview: %w", err)
		}
		for _, v := range resp.Value {
			if v.ID == "" {
				continue
			}
			out = append(out, searchHeader{GUID: v.ID, TypeName: v.EntityType})
		}
		if resp.ContinuationToken == "" || len(resp.Value) == 0 || resp.ContinuationToken == token {
			return out, nil
		}
		token = resp.ContinuationToken
	}
}

// anyOf builds a Purview search filter matching any of values on field, or nil for none.
func anyOf(field string, values []string) any {
	var or []any
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			or = append(or, map[string]any{field: v})
		}
	}
	switch len(or) {
	case 0:
		return nil
	case 1:
		return or[0]
	}
	return map[string]any{"or": or}
}

// bulk reads entities by GUID with their relationships and the entities they own, such as a table's columns.
func (c *client) bulk(ctx context.Context, guids []string) (*bulkResponse, error) {
	q := url.Values{"minExtInfo": {"false"}, "ignoreRelationships": {"false"}}
	for _, g := range guids {
		q.Add("guid", g)
	}
	var resp bulkResponse
	if err := c.do(ctx, http.MethodGet, c.atlasURL("/entity/bulk", q, true), nil, &resp); err != nil {
		return nil, fmt.Errorf("reading entities: %w", err)
	}
	return &resp, nil
}

// glossaries lists every glossary, a page at a time.
func (c *client) glossaries(ctx context.Context) ([]glossary, error) {
	return pages[glossary](ctx, c, "/glossary", true)
}

// categories lists a glossary's categories.
func (c *client) categories(ctx context.Context, glossaryGUID string) ([]glossaryCategory, error) {
	return pages[glossaryCategory](ctx, c, "/glossary/"+url.PathEscape(glossaryGUID)+"/categories", false)
}

// terms lists a glossary's terms, with their categories, related terms and assigned entities.
func (c *client) terms(ctx context.Context, glossaryGUID string) ([]glossaryTerm, error) {
	return pages[glossaryTerm](ctx, c, "/glossary/"+url.PathEscape(glossaryGUID)+"/terms", true)
}

// pages reads a list endpoint that pages with limit and offset until a short page.
func pages[T any](ctx context.Context, c *client, path string, versioned bool) ([]T, error) {
	var out []T
	for offset := 0; ; offset += pageSize {
		q := url.Values{"limit": {strconv.Itoa(pageSize)}, "offset": {strconv.Itoa(offset)}, "sort": {"ASC"}}
		var page []T
		if err := c.do(ctx, http.MethodGet, c.atlasURL(path, q, versioned), nil, &page); err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < pageSize {
			return out, nil
		}
	}
}
