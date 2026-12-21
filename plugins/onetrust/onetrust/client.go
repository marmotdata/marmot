package onetrust

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// pageSize is the largest page OneTrust's inventory APIs serve.
	pageSize = 50
	// maxPages bounds one listing, so a server that never says it is done cannot keep a run going.
	maxPages = 20000

	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// defaultWait is the wait after a 429 without Retry-After.
	defaultWait = 10 * time.Second
	// maxBackoff bounds one wait; a longer one is reported, not slept through.
	maxBackoff = 120 * time.Second
	// tokenSlack renews a token this long before OneTrust says it expires.
	tokenSlack = time.Minute

	tokenPath = "/api/access/v1/oauth/token" //nolint:gosec // G101: the path of the token endpoint, not a credential
)

// apiError is a failed call. Its message is OneTrust's own, never the request, so the client secret cannot end up in it.
type apiError struct {
	Path    string
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("OneTrust %s: %d %s", e.Path, e.Status, e.Message)
}

// statusOf returns the HTTP status of a failed call, or 0.
func statusOf(err error) int {
	var e *apiError
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

// client is a small typed client for the parts of OneTrust's Data Mapping, Data Catalog and access APIs the plugin reads. OneTrust publishes no Go SDK.
type client struct {
	base         *url.URL
	clientID     string
	clientSecret string
	http         *http.Client
	// sleep waits out a retry; tests replace it.
	sleep func(context.Context, time.Duration) error
	now   func() time.Time

	mu      sync.Mutex
	token   string
	expires time.Time
}

func newClient(ctx context.Context, base, clientID, clientSecret string) (*client, error) {
	u, err := url.Parse(strings.TrimRight(base, "/"))
	if err != nil {
		return nil, fmt.Errorf("parsing the OneTrust address: %w", err)
	}
	h := pluginsdk.HTTPClient(ctx)
	h.Timeout = requestTimeout
	h.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{base: u, clientID: clientID, clientSecret: clientSecret, http: h, sleep: sleepCtx, now: time.Now}, nil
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

// accessToken returns a bearer token, asking OneTrust for one with the client credentials grant when there is none or it is about to expire.
func (c *client) accessToken(ctx context.Context, renew bool) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !renew && c.token != "" && c.now().Before(c.expires) {
		return c.token, nil
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for _, kv := range [][2]string{{"grant_type", "client_credentials"}, {"client_id", c.clientID}, {"client_secret", c.clientSecret}} {
		if err := w.WriteField(kv[0], kv[1]); err != nil {
			return "", fmt.Errorf("building the OneTrust token request: %w", err)
		}
	}
	if err := w.Close(); err != nil {
		return "", fmt.Errorf("building the OneTrust token request: %w", err)
	}
	u := *c.base
	u.Path = c.base.Path + tokenPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), &body)
	if err != nil {
		return "", fmt.Errorf("building the OneTrust token request: %w", err)
	}
	req.Header.Set("Content-Type", w.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "marmot-plugin-onetrust")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", fmt.Errorf("asking OneTrust for an access token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", fmt.Errorf("reading the OneTrust token response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", errorFor(tokenPath, resp.StatusCode, raw)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.AccessToken == "" {
		return "", fmt.Errorf("OneTrust %s answered without an access token", tokenPath)
	}
	life := time.Duration(tok.ExpiresIn) * time.Second
	if life <= 2*tokenSlack {
		life = 2 * tokenSlack
	}
	c.token, c.expires = tok.AccessToken, c.now().Add(life-tokenSlack)
	return c.token, nil
}

// get sends one GET and decodes its answer into out.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	_, err := c.do(ctx, http.MethodGet, path, query, nil, nil, out)
	return err
}

// do sends one read and decodes its answer into out, renewing the token once on a 401 and waiting out a rate limit or a brief outage. Every call the plugin makes is a read, the catalog search POST included, so each may be retried. It returns the response headers.
func (c *client) do(ctx context.Context, method, path string, query url.Values, headers map[string]string, body []byte, out any) (http.Header, error) {
	u := *c.base
	u.Path = c.base.Path + path
	u.RawQuery = query.Encode()
	renewed := false
	for attempt := 0; ; attempt++ {
		token, err := c.accessToken(ctx, false)
		if err != nil {
			return nil, err
		}
		status, raw, hdr, wait, err := c.send(ctx, method, &u, path, token, headers, body)
		if err != nil {
			return nil, err
		}
		if status >= 200 && status < 300 {
			if out != nil {
				if err := json.Unmarshal(raw, out); err != nil {
					return nil, fmt.Errorf("decoding a OneTrust response from %s: %w", path, err)
				}
			}
			return hdr, nil
		}
		if status == http.StatusUnauthorized && !renewed {
			renewed = true
			if _, err := c.accessToken(ctx, true); err != nil {
				return nil, err
			}
			continue
		}
		apiErr := errorFor(path, status, raw)
		if wait <= 0 || attempt >= maxRetries {
			return nil, apiErr
		}
		log.Warn().Dur("wait", wait).Str("path", path).Int("status", status).Msg("OneTrust asked to wait, retrying")
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

func (c *client) send(ctx context.Context, method string, u *url.URL, path, token string, headers map[string]string, body []byte) (int, []byte, http.Header, time.Duration, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return 0, nil, nil, 0, fmt.Errorf("building a OneTrust request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "marmot-plugin-onetrust")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, nil, nil, 0, fmt.Errorf("calling OneTrust: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return 0, nil, nil, 0, fmt.Errorf("reading a OneTrust response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return 0, nil, nil, 0, fmt.Errorf("reading OneTrust %s: the response is over %d MiB", path, maxResponseBytes>>20)
	}
	return resp.StatusCode, raw, resp.Header, retryWait(resp), nil
}

// retryWait is how long to wait before retrying, or zero when the answer should not be retried.
func retryWait(resp *http.Response) time.Duration {
	switch resp.StatusCode {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
	default:
		return 0
	}
	wait := defaultWait
	if s, err := strconv.Atoi(strings.TrimSpace(resp.Header.Get("Retry-After"))); err == nil && s >= 0 {
		wait = time.Duration(s) * time.Second
	}
	if wait > maxBackoff {
		return 0
	}
	return max(wait, time.Second)
}

// errorFor turns a non-2xx answer into an apiError carrying OneTrust's message when it gives one.
func errorFor(path string, status int, raw []byte) error {
	e := &apiError{Path: path, Status: status, Message: http.StatusText(status)}
	var env struct {
		Message          string `json:"message"`
		Error            string `json:"error"`
		ErrorDescription string `json:"error_description"`
	}
	if json.Unmarshal(raw, &env) == nil {
		msg := env.Message
		if msg == "" {
			msg = strings.TrimSpace(env.Error + " " + env.ErrorDescription)
		}
		if msg = strings.Join(strings.Fields(msg), " "); msg != "" {
			if len(msg) > maxErrorMessage {
				msg = msg[:maxErrorMessage] + "…"
			}
			e.Message = msg
		}
	}
	return e
}

// pageMeta is the paging block OneTrust's paginated answers carry.
type pageMeta struct {
	Page struct {
		Last       *bool `json:"last"`
		Number     int   `json:"number"`
		TotalPages *int  `json:"totalPages"`
	} `json:"page"`
}

// done says whether a page is the last, from the paging block when there is one and from a short page when there is not.
func (m *pageMeta) done(page, got int) bool {
	if m != nil && m.Page.Last != nil {
		return *m.Page.Last
	}
	if m != nil && m.Page.TotalPages != nil {
		return page+1 >= *m.Page.TotalPages
	}
	return got < pageSize
}

// listPaged reads every page of a page/size listing, decoding each item of data into T.
func listPaged[T any](ctx context.Context, c *client, path string) ([]T, error) {
	var out []T
	for page := 0; page < maxPages; page++ {
		var resp struct {
			Data []T      `json:"data"`
			Meta pageMeta `json:"meta"`
		}
		q := url.Values{"page": {strconv.Itoa(page)}, "size": {strconv.Itoa(pageSize)}}
		var raw json.RawMessage
		if err := c.get(ctx, path, q, &raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			return nil, fmt.Errorf("decoding a OneTrust response from %s: %w", path, err)
		}
		var hasMeta struct {
			Meta *json.RawMessage `json:"meta"`
		}
		_ = json.Unmarshal(raw, &hasMeta)
		out = append(out, resp.Data...)
		meta := &resp.Meta
		if hasMeta.Meta == nil {
			meta = nil
		}
		if meta.done(page, len(resp.Data)) || len(resp.Data) == 0 {
			return out, nil
		}
	}
	return nil, fmt.Errorf("OneTrust %s: more than %d pages", path, maxPages)
}

// Inventory schema names, as OneTrust's inventory paths spell them.
const (
	schemaProcessingActivities = "processing-activities"
	schemaAssets               = "assets"
	schemaVendors              = "vendors"
	schemaEntities             = "entities"
)

// inventorySummary is one record of a list of inventories.
type inventorySummary struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (c *client) listInventories(ctx context.Context, schema string) ([]inventorySummary, error) {
	return listPaged[inventorySummary](ctx, c, "/api/inventory/v2/inventories/"+schema)
}

// getInventory reads one record whole. Its attributes depend on the tenant's schema, so it is kept as raw fields and read through record.
func (c *client) getInventory(ctx context.Context, schema, id string) (record, error) {
	var resp struct {
		Data map[string]json.RawMessage `json:"data"`
	}
	if err := c.get(ctx, "/api/inventory/v2/inventories/"+schema+"/"+url.PathEscape(id), nil, &resp); err != nil {
		return nil, err
	}
	if resp.Data == nil {
		return nil, fmt.Errorf("OneTrust answered inventory %s/%s without data", schema, id)
	}
	return record(resp.Data), nil
}

// attribute is one attribute of an inventory schema.
type attribute struct {
	Name      string `json:"name"`
	FieldName string `json:"fieldName"`
	Status    string `json:"status"`
}

func (c *client) getSchema(ctx context.Context, schema string) ([]attribute, error) {
	var out []attribute
	if err := c.get(ctx, "/api/inventory/v2/schemas/"+schema, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// relation is one link from a record to another record.
type relation struct {
	InventoryID   string `json:"inventoryId"`
	InventoryType string `json:"inventoryType"`
	AssociationTK string `json:"inventoryAssociationTypeKey"`
	Name          string `json:"name"`
}

func (c *client) listRelations(ctx context.Context, id, inventoryType string) ([]relation, error) {
	return listPaged[relation](ctx, c, "/api/inventory/v2/inventories/"+url.PathEscape(id)+"/relations/"+inventoryType)
}

// named is a personal data item: a data element, category, subject type or classification.
type named struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Description *string `json:"description"`
}

// personalData is one link from a record to a data element, with the categories, subject type and classifications it carries there.
type personalData struct {
	DataElement     *named  `json:"dataElement"`
	DataCategories  []named `json:"dataCategories"`
	DataSubjectType *named  `json:"dataSubjectType"`
	Classifications []named `json:"dataClassifications"`
	Hidden          bool    `json:"hidden"`
}

func (c *client) listPersonalData(ctx context.Context, id string) ([]personalData, error) {
	return listPaged[personalData](ctx, c, "/api/inventory/v2/inventories/"+url.PathEscape(id)+"/personal-data")
}

// searchDocument is one hit of a Data Catalog search.
type searchDocument struct {
	ID           string `json:"id"`
	DocumentType string `json:"documentType"`
	Name         string `json:"name"`
}

const continuationHeader = "x-onetrust-continuationToken"

// searchCatalog lists every document the Data Catalog search returns, following the continuation token from page to page.
func (c *client) searchCatalog(ctx context.Context) ([]searchDocument, error) {
	const path = "/api/data-governance/v2/catalog/search"
	var out []searchDocument
	token := ""
	seen := map[string]bool{}
	for page := 0; page < maxPages; page++ {
		var resp struct {
			Documents struct {
				Data []searchDocument `json:"data"`
				Meta *pageMeta        `json:"meta"`
			} `json:"documents"`
			ContinuationToken string `json:"continuationToken"`
		}
		var headers map[string]string
		if token != "" {
			headers = map[string]string{continuationHeader: token}
		}
		if _, err := c.do(ctx, http.MethodPost, path, nil, headers, []byte(`{}`), &resp); err != nil {
			return nil, err
		}
		out = append(out, resp.Documents.Data...)
		next := strings.TrimSpace(resp.ContinuationToken)
		if len(resp.Documents.Data) == 0 || next == "" || seen[next] {
			return out, nil
		}
		if m := resp.Documents.Meta; m != nil && m.Page.Last != nil && *m.Page.Last {
			return out, nil
		}
		seen[next] = true
		token = next
	}
	return nil, fmt.Errorf("OneTrust %s: more than %d pages", path, maxPages)
}

// dataAsset is one Data Catalog asset. Owners, stewards and the people who created or changed it are not decoded.
type dataAsset struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Type     string `json:"type"`
	ParentID string `json:"parentId"`
	PII      bool   `json:"pii"`
	// OneTrustAssetID is the Data Mapping inventory asset the data asset is linked to, if any.
	OneTrustAssetID string `json:"oneTrustAssetId"`
	DataSource      struct {
		ID         string `json:"id"`
		Name       string `json:"name"`
		SystemType string `json:"systemType"`
	} `json:"dataSource"`
	Tags []struct {
		TagName string `json:"tagName"`
		Status  string `json:"status"`
		Source  string `json:"source"`
	} `json:"tags"`
}

func (c *client) getDataAsset(ctx context.Context, id string) (*dataAsset, error) {
	var out dataAsset
	if err := c.get(ctx, "/api/data-governance/v1/data-assets/"+url.PathEscape(id), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}
