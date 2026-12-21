package alation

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

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// pageSize is the number of objects asked for per page, the default of every Alation list endpoint, so a server that caps the page lower never shortens it.
	pageSize = 100
	// peopleBatch is the number of user or group IDs looked up per request.
	peopleBatch = 50
	// maxResponseBytes caps one response body; a larger one fails the run rather than being cut short.
	maxResponseBytes = 64 << 20
	// maxAttempts bounds the tries of a request the server throttles.
	maxAttempts = 4
	// maxPages stops a server whose X-Next-Page never ends.
	maxPages = 100000
)

// apiError is an error answer from Alation. The body is not kept: it can echo the request.
type apiError struct {
	Status int
	Path   string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s: HTTP %d %s", e.Path, e.Status, http.StatusText(e.Status))
}

func isStatus(err error, status int) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == status
}

// client is a small typed client for the Alation REST APIs the plugin reads. It signs in once per run, with a refresh token exchanged for an API access token sent in the TOKEN header, or with OAuth client credentials exchanged for a JWT sent as a bearer token.
type client struct {
	http    *http.Client
	base    *url.URL
	cfg     *Config
	header  string
	token   string
	timeout time.Duration
	sleep   func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, cfg *Config) (*client, error) {
	base, err := url.Parse(cfg.URL)
	if err != nil || base.Host == "" {
		return nil, fieldError("url", "url must be the address of the Alation instance, such as https://example.alationcloud.com")
	}
	return &client{
		http:    &http.Client{Transport: pluginsdk.HTTPTransport(ctx)},
		base:    base,
		cfg:     cfg,
		timeout: time.Duration(cfg.TimeoutSeconds) * time.Second,
		sleep:   sleepCtx,
	}, nil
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

// signIn gets the token every later request carries.
func (c *client) signIn(ctx context.Context) error {
	if c.cfg.AuthMethod == authOAuth {
		form := url.Values{"grant_type": {"client_credentials"}}
		req := request{method: http.MethodPost, path: "/oauth/v2/token", body: []byte(form.Encode()), contentType: "application/x-www-form-urlencoded", basicUser: c.cfg.ClientID, basicPass: c.cfg.ClientSecret}
		var out struct {
			AccessToken string `json:"access_token"`
		}
		if _, err := c.do(ctx, req, &out); err != nil || out.AccessToken == "" {
			// The error's text can echo the request, so it is not passed on.
			return errors.New("signing in to Alation with OAuth client credentials failed; check client_id and client_secret")
		}
		c.header, c.token = "Authorization", "Bearer "+out.AccessToken
		return nil
	}

	userID, _ := strconv.Atoi(c.cfg.UserID)
	payload, _ := json.Marshal(map[string]any{"refresh_token": c.cfg.RefreshToken, "user_id": userID})
	var out struct {
		APIAccessToken string `json:"api_access_token"`
	}
	if _, err := c.do(ctx, request{method: http.MethodPost, path: "/integration/v1/createAPIAccessToken/", body: payload, contentType: "application/json"}, &out); err != nil || out.APIAccessToken == "" {
		return errors.New("signing in to Alation with the refresh token failed; check user_id and refresh_token, and that the refresh token is active")
	}
	c.header, c.token = "TOKEN", out.APIAccessToken
	return nil
}

type request struct {
	method      string
	path        string
	query       url.Values
	body        []byte
	contentType string
	basicUser   string
	basicPass   string
	// next is a whole URL from an X-Next-Page header, already checked to be on the instance.
	next *url.URL
}

func (c *client) url(r request) *url.URL {
	if r.next != nil {
		return r.next
	}
	u := *c.base
	u.Path = strings.TrimSuffix(c.base.Path, "/") + r.path
	u.RawQuery = r.query.Encode()
	return &u
}

// do sends one request and decodes a JSON answer into out. A 429 or 503 is retried as long as the server asks, up to maxAttempts.
func (c *client) do(ctx context.Context, r request, out any) (http.Header, error) {
	for attempt := 1; ; attempt++ {
		h, status, wait, err := c.once(ctx, r, out)
		if err == nil {
			return h, nil
		}
		if (status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable) || attempt == maxAttempts {
			return nil, err
		}
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func (c *client) once(ctx context.Context, r request, out any) (http.Header, int, time.Duration, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	u := c.url(r)
	var body io.Reader
	if r.body != nil {
		body = bytes.NewReader(r.body)
	}
	req, err := http.NewRequestWithContext(ctx, r.method, u.String(), body)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("building the request to %s: %w", u.Path, err)
	}
	req.Header.Set("Accept", "application/json")
	if r.contentType != "" {
		req.Header.Set("Content-Type", r.contentType)
	}
	if r.basicUser != "" {
		req.SetBasicAuth(r.basicUser, r.basicPass)
	} else if c.token != "" {
		req.Header.Set(c.header, c.token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("%s: %w", u.Path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, resp.StatusCode, 0, fmt.Errorf("%s: reading the response: %w", u.Path, err)
	}
	if len(raw) > maxResponseBytes {
		return nil, resp.StatusCode, 0, fmt.Errorf("%s: response larger than %d MiB", u.Path, maxResponseBytes>>20)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, resp.StatusCode, retryAfter(resp.Header.Get("Retry-After")), &apiError{Status: resp.StatusCode, Path: u.Path}
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return nil, resp.StatusCode, 0, fmt.Errorf("%s: decoding the response: %w", u.Path, err)
		}
	}
	return resp.Header, resp.StatusCode, 0, nil
}

// retryAfter reads a Retry-After header in seconds, defaulting to two seconds and capping at a minute.
func retryAfter(h string) time.Duration {
	secs, err := strconv.Atoi(strings.TrimSpace(h))
	if err != nil || secs <= 0 {
		return 2 * time.Second
	}
	return min(time.Duration(secs)*time.Second, time.Minute)
}

func (c *client) get(ctx context.Context, path string, query url.Values, out any) (http.Header, error) {
	return c.do(ctx, request{method: http.MethodGet, path: path, query: query}, out)
}

// nextPage resolves an X-Next-Page header against the instance. A page on another host or scheme fails the run rather than being followed with the token.
func (c *client) nextPage(h http.Header) (*url.URL, error) {
	v := strings.TrimSpace(h.Get("X-Next-Page"))
	if v == "" {
		return nil, nil
	}
	ref, err := url.Parse(v)
	if err != nil {
		return nil, fmt.Errorf("the X-Next-Page header %q does not parse: %w", v, err)
	}
	next := c.base.ResolveReference(ref)
	if !strings.EqualFold(next.Host, c.base.Host) || next.Scheme != c.base.Scheme {
		return nil, fmt.Errorf("the X-Next-Page header points away from the Alation instance, to %s", next.Host)
	}
	if ref.Path != "" && !strings.HasPrefix(ref.Path, "/") {
		return nil, fmt.Errorf("the X-Next-Page header %q is not a path on the instance", v)
	}
	return next, nil
}

// listNextPage reads every page of an endpoint that pages with limit, skip and an X-Next-Page header, calling each for every page's items.
func listNextPage[T any](ctx context.Context, c *client, path string, query url.Values, each func([]T)) error {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	q.Set("limit", strconv.Itoa(pageSize))
	q.Set("skip", "0")
	r := request{method: http.MethodGet, path: path, query: q}
	for range maxPages {
		var page []T
		h, err := c.do(ctx, r, &page)
		if err != nil {
			return err
		}
		each(page)
		next, err := c.nextPage(h)
		if err != nil {
			return err
		}
		if next == nil || len(page) == 0 {
			return nil
		}
		r = request{method: http.MethodGet, next: next}
	}
	return fmt.Errorf("%s: more than %d pages", path, maxPages)
}

// listOffset reads every page of an endpoint that pages with limit and an offset parameter but documents no X-Next-Page header, until a page comes back short.
func listOffset[T any](ctx context.Context, c *client, path, offsetParam string, query url.Values, each func([]T)) error {
	for p := range maxPages {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("limit", strconv.Itoa(pageSize))
		q.Set(offsetParam, strconv.Itoa(p*pageSize))
		var page []T
		if _, err := c.get(ctx, path, q, &page); err != nil {
			return err
		}
		each(page)
		if len(page) < pageSize {
			return nil
		}
	}
	return fmt.Errorf("%s: more than %d pages", path, maxPages)
}

func (c *client) datasources(ctx context.Context) ([]datasource, error) {
	var native []datasource
	if _, err := c.get(ctx, "/integration/v1/datasource/", nil, &native); err != nil {
		return nil, fmt.Errorf("listing data sources: %w", err)
	}
	// Open Connector Framework sources are listed by the v2 endpoint. An instance too old to serve it answers 404 and has none.
	var ocf []datasource
	if _, err := c.get(ctx, "/integration/v2/datasource/", nil, &ocf); err != nil && !isStatus(err, http.StatusNotFound) {
		return nil, fmt.Errorf("listing OCF data sources: %w", err)
	}
	seen := map[int]bool{}
	var out []datasource
	for _, d := range append(native, ocf...) {
		if d.ID != 0 && !seen[d.ID] {
			seen[d.ID] = true
			out = append(out, d)
		}
	}
	return out, nil
}

func dsQuery(dsID int) url.Values {
	return url.Values{"ds_id": {strconv.Itoa(dsID)}}
}

func (c *client) schemas(ctx context.Context, dsID int) ([]schemaObject, error) {
	var out []schemaObject
	err := listNextPage(ctx, c, "/integration/v2/schema/", dsQuery(dsID), func(p []schemaObject) { out = append(out, p...) })
	return out, err
}

func (c *client) tables(ctx context.Context, dsID int) ([]tableObject, error) {
	var out []tableObject
	err := listNextPage(ctx, c, "/integration/v2/table/", dsQuery(dsID), func(p []tableObject) { out = append(out, p...) })
	return out, err
}

func (c *client) columns(ctx context.Context, dsID int) ([]columnObject, error) {
	var out []columnObject
	err := listNextPage(ctx, c, "/integration/v2/column/", dsQuery(dsID), func(p []columnObject) { out = append(out, p...) })
	return out, err
}

func (c *client) terms(ctx context.Context) ([]term, error) {
	var out []term
	err := listNextPage(ctx, c, "/integration/v2/term/", nil, func(p []term) { out = append(out, p...) })
	return out, err
}

func (c *client) documents(ctx context.Context) ([]document, error) {
	var out []document
	err := listNextPage(ctx, c, "/integration/v2/document/", nil, func(p []document) { out = append(out, p...) })
	return out, err
}

func (c *client) folders(ctx context.Context) ([]folder, error) {
	var out []folder
	err := listNextPage(ctx, c, "/integration/v2/folder/", nil, func(p []folder) { out = append(out, p...) })
	return out, err
}

// glossaries lists the term glossaries, otype glossary_v3, through the search API, the way Alation's own recipe finds them.
func (c *client) glossaries(ctx context.Context) (map[int]glossaryInfo, error) {
	out := map[int]glossaryInfo{}
	filters := `{"otypes":["glossary_v3"]}`
	for offset := 0; offset < maxPages*pageSize; offset += pageSize {
		var page searchResults
		q := url.Values{"filters": {filters}, "limit": {strconv.Itoa(pageSize)}, "offset": {strconv.Itoa(offset)}}
		if _, err := c.get(ctx, "/integration/v1/search/", q, &page); err != nil {
			return nil, fmt.Errorf("listing glossaries: %w", err)
		}
		for _, r := range page.Results {
			if r.OType == "glossary_v3" {
				out[r.ID] = glossaryInfo{title: oneLine(firstNonEmpty(r.Title, r.Name)), text: r.Text}
			}
		}
		if len(page.Results) < pageSize || offset+len(page.Results) >= page.Total {
			return out, nil
		}
	}
	return out, nil
}

func (c *client) flags(ctx context.Context) ([]flag, error) {
	var out []flag
	err := listOffset(ctx, c, "/integration/flag/", "skip", nil, func(p []flag) { out = append(out, p...) })
	return out, err
}

// people looks up the display names of users or groups by ID, asking only for id and display_name.
func (c *client) people(ctx context.Context, path string, ids []int) ([]person, error) {
	var out []person
	for start := 0; start < len(ids); start += peopleBatch {
		batch := ids[start:min(start+peopleBatch, len(ids))]
		q := url.Values{"values": {"id,display_name"}, "limit": {strconv.Itoa(pageSize)}}
		for _, id := range batch {
			q.Add("id", strconv.Itoa(id))
		}
		var page []person
		if _, err := c.get(ctx, path, q, &page); err != nil {
			return nil, err
		}
		out = append(out, page...)
	}
	return out, nil
}

func (c *client) dataflows(ctx context.Context) ([]dataflow, [][][]lineageObject, error) {
	q := url.Values{"limit": {strconv.Itoa(pageSize)}, "skip": {"0"}}
	r := request{method: http.MethodGet, path: "/integration/v2/dataflow/", query: q}
	var flows []dataflow
	var paths [][][]lineageObject
	for range maxPages {
		var page dataflowPage
		h, err := c.do(ctx, r, &page)
		if err != nil {
			return nil, nil, fmt.Errorf("listing dataflows: %w", err)
		}
		flows = append(flows, page.DataflowObjects...)
		paths = append(paths, page.Paths...)
		next, err := c.nextPage(h)
		if err != nil {
			return nil, nil, err
		}
		if next == nil || len(page.DataflowObjects) == 0 {
			return flows, paths, nil
		}
		r = request{method: http.MethodGet, next: next}
	}
	return nil, nil, fmt.Errorf("listing dataflows: more than %d pages", maxPages)
}

func (c *client) biServers(ctx context.Context) ([]biServer, error) {
	var out []biServer
	err := listOffset(ctx, c, "/integration/v2/bi/server/", "offset", nil, func(p []biServer) { out = append(out, p...) })
	return out, err
}

func (c *client) biReports(ctx context.Context, serverID int) ([]biReport, error) {
	var out []biReport
	err := listOffset(ctx, c, "/integration/v2/bi/server/"+strconv.Itoa(serverID)+"/report/", "offset", nil, func(p []biReport) { out = append(out, p...) })
	return out, err
}
