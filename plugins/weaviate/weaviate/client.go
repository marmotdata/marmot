package weaviate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

const (
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 64 << 20
	maxErrorMessage  = 300
	maxRetries       = 3
	userAgent        = "marmot-plugin-weaviate"
)

// readTimeout bounds one read; writes wait as long as the caller's context allows. Tests shorten it.
var readTimeout = 60 * time.Second

// apiError is a failed Weaviate call. Its message is Weaviate's own, never the request, so a credential cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("Weaviate: %d %s", e.Status, http.StatusText(e.Status))
	}
	return fmt.Sprintf("Weaviate: %d %s", e.Status, e.Message)
}

func isStatus(err error, codes ...int) bool {
	var ae *apiError
	if !errors.As(err, &ae) {
		return false
	}
	for _, c := range codes {
		if ae.Status == c {
			return true
		}
	}
	return false
}

func isNotFound(err error) bool { return isStatus(err, http.StatusNotFound) }

// auth is how the client signs its requests: an API key, an OIDC client credentials token, or nothing for anonymous access.
type auth struct {
	apiKey       string
	clientID     string
	clientSecret string
	scopes       []string
	tokenURL     string
}

type client struct {
	baseURL string
	http    *http.Client
	auth    auth
	// tokens is set once an OIDC token source has been built from the instance's discovery document.
	tokens oauth2.TokenSource
}

// newClient builds a client for the REST API under baseURL, which is the instance's address with or without /v1.
func newClient(httpClient *http.Client, baseURL string, a auth) *client {
	// A redirect would carry the Authorization header to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	base := strings.TrimRight(baseURL, "/")
	base = strings.TrimSuffix(base, "/v1")
	return &client{baseURL: base + "/v1", http: httpClient, auth: a}
}

// authorization returns the Authorization header value, fetching an OIDC token when the client signs in that way.
func (c *client) authorization(ctx context.Context) (string, error) {
	if c.auth.apiKey != "" {
		return "Bearer " + c.auth.apiKey, nil
	}
	if c.auth.clientID == "" {
		return "", nil
	}
	if c.tokens == nil {
		ts, err := c.oidcTokenSource(ctx)
		if err != nil {
			return "", err
		}
		c.tokens = ts
	}
	tok, err := c.tokens.Token()
	if err != nil {
		// The oauth2 error may quote the token endpoint's answer, never the secret, which goes in the request body.
		return "", fmt.Errorf("getting an OIDC token: %w", err)
	}
	return "Bearer " + tok.AccessToken, nil
}

// oidcTokenSource builds a client credentials token source. Without a configured token URL it reads Weaviate's OIDC discovery document, then the issuer's.
func (c *client) oidcTokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	tokenURL := c.auth.tokenURL
	scopes := c.auth.scopes
	if tokenURL == "" {
		var wk struct {
			Href   string   `json:"href"`
			Scopes []string `json:"scopes"`
		}
		if err := c.discoveryDocument(ctx, c.baseURL+"/.well-known/openid-configuration", &wk); err != nil {
			if isNotFound(err) {
				return nil, errors.New("this Weaviate instance does not use OIDC; sign in with an API key instead")
			}
			return nil, fmt.Errorf("reading Weaviate's OIDC configuration: %w", err)
		}
		if wk.Href == "" {
			return nil, errors.New("weaviate's OIDC configuration names no issuer")
		}
		var issuer struct {
			TokenEndpoint string `json:"token_endpoint"`
		}
		if err := c.discoveryDocument(ctx, wk.Href, &issuer); err != nil {
			return nil, fmt.Errorf("reading the OIDC issuer's discovery document: %w", err)
		}
		if issuer.TokenEndpoint == "" {
			return nil, errors.New("the OIDC issuer's discovery document names no token endpoint")
		}
		tokenURL = issuer.TokenEndpoint
		if len(scopes) == 0 {
			scopes = wk.Scopes
		}
	}
	cc := clientcredentials.Config{ClientID: c.auth.clientID, ClientSecret: c.auth.clientSecret, TokenURL: tokenURL, Scopes: scopes}
	return cc.TokenSource(context.WithValue(context.Background(), oauth2.HTTPClient, c.http)), nil
}

// do sends one request to the REST API and decodes the answer into out. A read is retried on a network error, 429 or 5xx; a write is never retried, since it may have been applied.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body any, read bool, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
	}
	u := c.baseURL + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	for attempt := 0; ; attempt++ {
		err := c.once(ctx, method, u, payload, read, out)
		if err == nil || !read || attempt >= maxRetries || ctx.Err() != nil || !retryable(err) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 500 * time.Millisecond):
		}
	}
}

// discoveryDocument reads an OIDC discovery document without credentials. The issuer's address comes from Weaviate's own OIDC settings, which is how OIDC discovery works, so it is checked to be an http or https URL and never sent a credential.
func (c *client) discoveryDocument(ctx context.Context, u string, out any) error {
	parsed, err := url.Parse(u)
	if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.User != nil {
		return errors.New("the OIDC discovery address is not an http or https URL")
	}
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, parsed.String(), nil) //nolint:gosec // G704: Weaviate's advertised OIDC issuer, checked above.
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req) //nolint:gosec // G704: the address is Weaviate's advertised OIDC issuer, checked above, and the request carries no credential.
	if err != nil {
		return fmt.Errorf("calling the OIDC issuer: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return fmt.Errorf("reading the OIDC discovery document: %w", err)
	}
	if resp.StatusCode >= 300 {
		return &apiError{Status: resp.StatusCode, Message: errorMessage(data)}
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decoding the OIDC discovery document: %w", err)
	}
	return nil
}

func retryable(err error) bool {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status == http.StatusTooManyRequests || ae.Status >= 500
	}
	// A read that used up its time is not repeated, or a server that never answers would be waited for four times over.
	return !errors.Is(err, context.DeadlineExceeded)
}

func (c *client) once(ctx context.Context, method, u string, payload []byte, read bool, out any) error {
	if read {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, readTimeout)
		defer cancel()
	}
	// The address is the configured Weaviate URL followed by a fixed API path whose names are path-escaped.
	req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(payload)) //nolint:gosec // G704: see above.
	if err != nil {
		return fmt.Errorf("building request: %w", err)
	}
	authz, err := c.authorization(ctx)
	if err != nil {
		return err
	}
	if authz != "" {
		req.Header.Set("Authorization", authz)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent)
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req) //nolint:gosec // G704: the configured Weaviate address, as above.
	if err != nil {
		// The error is reworded so a proxy's message cannot carry a credential either.
		var ue *url.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("calling Weaviate: %w", ue.Err)
		}
		return fmt.Errorf("calling Weaviate: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("reading Weaviate's answer: %w", err)
	}
	if len(data) > maxResponseBytes {
		return fmt.Errorf("weaviate's answer is larger than %d bytes", maxResponseBytes)
	}
	if resp.StatusCode >= 300 {
		return &apiError{Status: resp.StatusCode, Message: errorMessage(data)}
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decoding Weaviate's answer: %w", err)
	}
	return nil
}

// errorMessage takes Weaviate's {"error": [{"message": "..."}]} answer, cut short and without control characters.
func errorMessage(data []byte) string {
	var body struct {
		Error []struct {
			Message string `json:"message"`
		} `json:"error"`
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &body) != nil {
		return ""
	}
	var parts []string
	for _, e := range body.Error {
		parts = append(parts, e.Message)
	}
	if body.Message != "" {
		parts = append(parts, body.Message)
	}
	return clean(strings.Join(parts, "; "), maxErrorMessage)
}

func clean(s string, limit int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if len(s) > limit {
		s = s[:limit] + "..."
	}
	return s
}

// The Weaviate REST shapes the plugin reads. Only the fields it uses are declared.

type metaResponse struct {
	Version string                     `json:"version"`
	Modules map[string]json.RawMessage `json:"modules"`
}

type property struct {
	Name              string         `json:"name"`
	DataType          []string       `json:"dataType"`
	Description       string         `json:"description"`
	Tokenization      string         `json:"tokenization"`
	IndexFilterable   *bool          `json:"indexFilterable"`
	IndexSearchable   *bool          `json:"indexSearchable"`
	IndexRangeFilters *bool          `json:"indexRangeFilters"`
	NestedProperties  []property     `json:"nestedProperties"`
	ModuleConfig      map[string]any `json:"moduleConfig"`
}

type vectorConfig struct {
	Vectorizer        map[string]any `json:"vectorizer"`
	VectorIndexType   string         `json:"vectorIndexType"`
	VectorIndexConfig map[string]any `json:"vectorIndexConfig"`
}

type multiTenancyConfig struct {
	Enabled              bool `json:"enabled"`
	AutoTenantCreation   bool `json:"autoTenantCreation"`
	AutoTenantActivation bool `json:"autoTenantActivation"`
}

type replicationConfig struct {
	Factor           int    `json:"factor"`
	AsyncEnabled     bool   `json:"asyncEnabled"`
	DeletionStrategy string `json:"deletionStrategy"`
}

type shardingConfig struct {
	DesiredCount       int    `json:"desiredCount"`
	VirtualPerPhysical int    `json:"virtualPerPhysical"`
	Key                string `json:"key"`
	Strategy           string `json:"strategy"`
}

type class struct {
	Class              string                  `json:"class"`
	Description        string                  `json:"description"`
	Properties         []property              `json:"properties"`
	Vectorizer         string                  `json:"vectorizer"`
	VectorIndexType    string                  `json:"vectorIndexType"`
	VectorIndexConfig  map[string]any          `json:"vectorIndexConfig"`
	VectorConfig       map[string]vectorConfig `json:"vectorConfig"`
	ModuleConfig       map[string]any          `json:"moduleConfig"`
	MultiTenancyConfig *multiTenancyConfig     `json:"multiTenancyConfig"`
	ReplicationConfig  *replicationConfig      `json:"replicationConfig"`
	ShardingConfig     *shardingConfig         `json:"shardingConfig"`
}

func (c class) multiTenant() bool {
	return c.MultiTenancyConfig != nil && c.MultiTenancyConfig.Enabled
}

type tenant struct {
	Name           string `json:"name"`
	ActivityStatus string `json:"activityStatus"`
}

type alias struct {
	Alias string `json:"alias"`
	Class string `json:"class"`
}

type shardStatus struct {
	Name            string `json:"name"`
	Status          string `json:"status"`
	VectorQueueSize int64  `json:"vectorQueueSize"`
}

type nodeShard struct {
	Name                 string `json:"name"`
	Class                string `json:"class"`
	ObjectCount          int64  `json:"objectCount"`
	VectorIndexingStatus string `json:"vectorIndexingStatus"`
	Loaded               bool   `json:"loaded"`
}

type node struct {
	Name            string      `json:"name"`
	Status          string      `json:"status"`
	Version         string      `json:"version"`
	OperationalMode string      `json:"operationalMode"`
	Shards          []nodeShard `json:"shards"`
}

type object struct {
	ID         string         `json:"id"`
	Class      string         `json:"class"`
	Tenant     string         `json:"tenant"`
	Properties map[string]any `json:"properties"`
}

type backupStatus struct {
	ID      string   `json:"id"`
	Backend string   `json:"backend"`
	Classes []string `json:"classes"`
	Status  string   `json:"status"`
	Error   string   `json:"error"`
	Path    string   `json:"path"`
}

func classPath(name string, rest ...string) string {
	p := "/schema/" + url.PathEscape(name)
	for _, r := range rest {
		p += "/" + url.PathEscape(r)
	}
	return p
}

func (c *client) meta(ctx context.Context) (*metaResponse, error) {
	var out metaResponse
	if err := c.do(ctx, http.MethodGet, "/meta", nil, nil, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) schema(ctx context.Context) ([]class, error) {
	var out struct {
		Classes []class `json:"classes"`
	}
	if err := c.do(ctx, http.MethodGet, "/schema", nil, nil, true, &out); err != nil {
		return nil, err
	}
	return out.Classes, nil
}

func (c *client) getClass(ctx context.Context, name string) (*class, error) {
	var out class
	if err := c.do(ctx, http.MethodGet, classPath(name), nil, nil, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) tenants(ctx context.Context, className string) ([]tenant, error) {
	var out []tenant
	if err := c.do(ctx, http.MethodGet, classPath(className, "tenants"), nil, nil, true, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// aliases lists every alias. ok is false on a Weaviate older than 1.32, which has no aliases.
func (c *client) aliases(ctx context.Context) (out []alias, ok bool, err error) {
	var body struct {
		Aliases []alias `json:"aliases"`
	}
	if err := c.do(ctx, http.MethodGet, "/aliases", nil, nil, true, &body); err != nil {
		if isStatus(err, http.StatusNotFound, http.StatusMethodNotAllowed) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return body.Aliases, true, nil
}

func (c *client) getAlias(ctx context.Context, name string) (*alias, error) {
	var out alias
	if err := c.do(ctx, http.MethodGet, "/aliases/"+url.PathEscape(name), nil, nil, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) shards(ctx context.Context, className string) ([]shardStatus, error) {
	var out []shardStatus
	if err := c.do(ctx, http.MethodGet, classPath(className, "shards"), nil, nil, true, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// nodes reads the cluster's nodes; with a class it reads that class's shards on each node too.
func (c *client) nodes(ctx context.Context, className string) ([]node, error) {
	q := url.Values{"output": {"verbose"}}
	path := "/nodes"
	if className != "" {
		path += "/" + url.PathEscape(className)
	}
	var out struct {
		Nodes []node `json:"nodes"`
	}
	if err := c.do(ctx, http.MethodGet, path, q, nil, true, &out); err != nil {
		return nil, err
	}
	return out.Nodes, nil
}

// objects reads the first objects of a class, without their vectors.
func (c *client) objects(ctx context.Context, className, tenantName string, limit int) ([]object, error) {
	q := url.Values{"class": {className}, "limit": {fmt.Sprint(limit)}}
	if tenantName != "" {
		q.Set("tenant", tenantName)
	}
	var out struct {
		Objects []object `json:"objects"`
	}
	if err := c.do(ctx, http.MethodGet, "/objects", q, nil, true, &out); err != nil {
		return nil, err
	}
	return out.Objects, nil
}

// graphql runs one query the plugin built itself and decodes its data.
func (c *client) graphql(ctx context.Context, query string, out any) error {
	var body struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := c.do(ctx, http.MethodPost, "/graphql", nil, map[string]any{"query": query}, true, &body); err != nil {
		return err
	}
	if len(body.Errors) > 0 {
		msgs := make([]string, 0, len(body.Errors))
		for _, e := range body.Errors {
			msgs = append(msgs, e.Message)
		}
		return &apiError{Status: http.StatusUnprocessableEntity, Message: clean(strings.Join(msgs, "; "), maxErrorMessage)}
	}
	return json.Unmarshal(body.Data, out)
}

func (c *client) updateShard(ctx context.Context, className, shard, status string) error {
	return c.do(ctx, http.MethodPut, classPath(className, "shards", shard), nil, map[string]string{"status": status}, false, nil)
}

func (c *client) updateTenant(ctx context.Context, className, name, status string) error {
	return c.do(ctx, http.MethodPut, classPath(className, "tenants"), nil, []tenant{{Name: name, ActivityStatus: status}}, false, nil)
}

func (c *client) updateAlias(ctx context.Context, name, className string) error {
	return c.do(ctx, http.MethodPut, "/aliases/"+url.PathEscape(name), nil, map[string]string{"class": className}, false, nil)
}

func (c *client) createBackup(ctx context.Context, backend, id string, classes []string) (*backupStatus, error) {
	var out backupStatus
	body := map[string]any{"id": id, "include": classes}
	if err := c.do(ctx, http.MethodPost, "/backups/"+url.PathEscape(backend), nil, body, false, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) getBackup(ctx context.Context, backend, id string) (*backupStatus, error) {
	var out backupStatus
	if err := c.do(ctx, http.MethodGet, "/backups/"+url.PathEscape(backend)+"/"+url.PathEscape(id), nil, nil, true, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) listBackups(ctx context.Context, backend string) ([]backupStatus, error) {
	var out []backupStatus
	if err := c.do(ctx, http.MethodGet, "/backups/"+url.PathEscape(backend), nil, nil, true, &out); err != nil {
		return nil, err
	}
	return out, nil
}
