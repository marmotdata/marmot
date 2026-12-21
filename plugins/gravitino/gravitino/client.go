package gravitino

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// acceptHeader selects version 1 of Gravitino's REST API, which every 0.x, 1.x and 2.x server serves.
const acceptHeader = "application/vnd.gravitino.v1+json"

// maxResponseBytes caps one response body. Gravitino lists are not paginated, so a listing is read whole; a body past this size fails the run rather than being cut short.
const maxResponseBytes = 64 << 20

// codeUnsupported is the error code Gravitino answers with when a catalog or server does not offer an operation, such as views on a JDBC catalog or owners with authorization off.
const codeUnsupported = 1006

// apiError is an error response from Gravitino. Message holds Gravitino's own message without the server stack trace it sends alongside.
type apiError struct {
	Status  int
	Code    int
	Type    string
	Message string
	Path    string
}

func (e *apiError) Error() string {
	msg := e.Message
	if msg == "" {
		msg = http.StatusText(e.Status)
	}
	if e.Type != "" {
		return fmt.Sprintf("gravitino %s: %s: %s (HTTP %d)", e.Path, e.Type, msg, e.Status)
	}
	return fmt.Sprintf("gravitino %s: %s (HTTP %d)", e.Path, msg, e.Status)
}

// unsupported reports whether err says the server or catalog does not offer the operation at all, which is an answer and not a failed read.
func unsupported(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Code == codeUnsupported
}

// client is a small typed client for the parts of Gravitino's REST API the plugin reads.
type client struct {
	base       string
	http       *http.Client
	authHeader string
}

func newClient(ctx context.Context, cfg *Config) *client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if cfg.InsecureSkipVerify {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // opt-in for self-signed servers
	}
	httpClient := &http.Client{Transport: transport, Timeout: time.Duration(cfg.TimeoutSeconds) * time.Second}

	c := &client{base: strings.TrimSuffix(cfg.Host, "/") + "/api", http: httpClient}
	switch cfg.AuthType {
	case authOAuth2:
		cc := clientcredentials.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			TokenURL:     cfg.TokenURL,
		}
		if cfg.Scope != "" {
			cc.Scopes = []string{cfg.Scope}
		}
		// The token request and the API calls share the transport, so the TLS setting covers both.
		c.http = cc.Client(context.WithValue(ctx, oauth2.HTTPClient, httpClient))
		c.http.Timeout = httpClient.Timeout
	default:
		// Simple authentication names the user in a Basic header whose password Gravitino ignores, as its Java client does.
		if user := strings.TrimSpace(cfg.Username); user != "" {
			c.authHeader = "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":dummy"))
		}
	}
	return c
}

// get reads path (below /api) into out. A non-2xx answer or a body Gravitino marks with a non-zero code is an *apiError.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", acceptHeader)
	if c.authHeader != "" {
		req.Header.Set("Authorization", c.authHeader)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("gravitino %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return fmt.Errorf("gravitino %s: reading response: %w", path, err)
	}
	if len(body) > maxResponseBytes {
		return fmt.Errorf("gravitino %s: response larger than %d MiB", path, maxResponseBytes>>20)
	}

	var envelope struct {
		Code    int    `json:"code"`
		Type    string `json:"type"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(body, &envelope)
	if resp.StatusCode < 200 || resp.StatusCode > 299 || envelope.Code != 0 {
		return &apiError{Status: resp.StatusCode, Code: envelope.Code, Type: envelope.Type, Message: truncate(envelope.Message, 500), Path: path}
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("gravitino %s: decoding response: %w", path, err)
	}
	return nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// seg escapes one path segment.
func seg(s string) string { return url.PathEscape(s) }

var detailsQuery = url.Values{"details": []string{"true"}}

type nameIdentifier struct {
	Namespace []string `json:"namespace"`
	Name      string   `json:"name"`
}

type metalake struct {
	Name       string            `json:"name"`
	Comment    string            `json:"comment"`
	Properties map[string]string `json:"properties"`
}

type catalog struct {
	Name       string            `json:"name"`
	Type       string            `json:"type"`
	Provider   string            `json:"provider"`
	Comment    string            `json:"comment"`
	Properties map[string]string `json:"properties"`
}

type schema struct {
	Name       string            `json:"name"`
	Comment    string            `json:"comment"`
	Properties map[string]string `json:"properties"`
}

type column struct {
	Name     string          `json:"name"`
	Type     json.RawMessage `json:"type"`
	Comment  string          `json:"comment"`
	Nullable *bool           `json:"nullable"`
}

type index struct {
	IndexType  string     `json:"indexType"`
	FieldNames [][]string `json:"fieldNames"`
}

type table struct {
	Name       string            `json:"name"`
	Comment    string            `json:"comment"`
	Columns    []column          `json:"columns"`
	Properties map[string]string `json:"properties"`
	Indexes    []index           `json:"indexes"`
}

type view struct {
	Name       string            `json:"name"`
	Comment    string            `json:"comment"`
	Columns    []column          `json:"columns"`
	Properties map[string]string `json:"properties"`
}

type fileset struct {
	Name             string            `json:"name"`
	Type             string            `json:"type"`
	Comment          string            `json:"comment"`
	StorageLocation  string            `json:"storageLocation"`
	StorageLocations map[string]string `json:"storageLocations"`
	Properties       map[string]string `json:"properties"`
}

type topic struct {
	Name       string            `json:"name"`
	Comment    string            `json:"comment"`
	Properties map[string]string `json:"properties"`
}

type model struct {
	Name          string            `json:"name"`
	Comment       string            `json:"comment"`
	LatestVersion int               `json:"latestVersion"`
	Properties    map[string]string `json:"properties"`
}

type tagInfo struct {
	Name             string   `json:"name"`
	AssignmentValues []string `json:"assignmentValues"`
	Inherited        *bool    `json:"inherited"`
}

type policyInfo struct {
	Name       string `json:"name"`
	PolicyType string `json:"policyType"`
	Enabled    bool   `json:"enabled"`
	Inherited  *bool  `json:"inherited"`
}

type owner struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

func (c *client) listMetalakes(ctx context.Context) ([]metalake, error) {
	var out struct {
		Metalakes []metalake `json:"metalakes"`
	}
	return out.Metalakes, c.get(ctx, "/metalakes", nil, &out)
}

func (c *client) getMetalake(ctx context.Context, name string) (metalake, error) {
	var out struct {
		Metalake metalake `json:"metalake"`
	}
	return out.Metalake, c.get(ctx, "/metalakes/"+seg(name), nil, &out)
}

func (c *client) listCatalogs(ctx context.Context, ml string) ([]catalog, error) {
	var out struct {
		Catalogs []catalog `json:"catalogs"`
	}
	return out.Catalogs, c.get(ctx, "/metalakes/"+seg(ml)+"/catalogs", detailsQuery, &out)
}

func (c *client) listNames(ctx context.Context, path string) ([]string, error) {
	var out struct {
		Identifiers []nameIdentifier `json:"identifiers"`
	}
	if err := c.get(ctx, path, nil, &out); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(out.Identifiers))
	for _, id := range out.Identifiers {
		names = append(names, id.Name)
	}
	return names, nil
}

func schemaPath(ml, cat string) string {
	return "/metalakes/" + seg(ml) + "/catalogs/" + seg(cat) + "/schemas"
}

func (c *client) listSchemas(ctx context.Context, ml, cat string) ([]string, error) {
	return c.listNames(ctx, schemaPath(ml, cat))
}

func (c *client) getSchema(ctx context.Context, ml, cat, sc string) (schema, error) {
	var out struct {
		Schema schema `json:"schema"`
	}
	return out.Schema, c.get(ctx, schemaPath(ml, cat)+"/"+seg(sc), nil, &out)
}

// listChildren lists the names of one kind of object in a schema: tables, views, filesets, topics or models.
func (c *client) listChildren(ctx context.Context, ml, cat, sc, kind string) ([]string, error) {
	return c.listNames(ctx, schemaPath(ml, cat)+"/"+seg(sc)+"/"+kind)
}

// getChild reads one object of a kind into out, which is the response wrapper holding it under its singular key.
func (c *client) getChild(ctx context.Context, ml, cat, sc, kind, name string, out any) error {
	return c.get(ctx, schemaPath(ml, cat)+"/"+seg(sc)+"/"+kind+"/"+seg(name), nil, out)
}

func (c *client) getTable(ctx context.Context, ml, cat, sc, name string) (table, error) {
	var out struct {
		Table table `json:"table"`
	}
	return out.Table, c.getChild(ctx, ml, cat, sc, "tables", name, &out)
}

func (c *client) getView(ctx context.Context, ml, cat, sc, name string) (view, error) {
	var out struct {
		View view `json:"view"`
	}
	return out.View, c.getChild(ctx, ml, cat, sc, "views", name, &out)
}

func (c *client) getFileset(ctx context.Context, ml, cat, sc, name string) (fileset, error) {
	var out struct {
		Fileset fileset `json:"fileset"`
	}
	return out.Fileset, c.getChild(ctx, ml, cat, sc, "filesets", name, &out)
}

func (c *client) getTopic(ctx context.Context, ml, cat, sc, name string) (topic, error) {
	var out struct {
		Topic topic `json:"topic"`
	}
	return out.Topic, c.getChild(ctx, ml, cat, sc, "topics", name, &out)
}

func (c *client) getModel(ctx context.Context, ml, cat, sc, name string) (model, error) {
	var out struct {
		Model model `json:"model"`
	}
	return out.Model, c.getChild(ctx, ml, cat, sc, "models", name, &out)
}

func objectPath(ml, objType, fullName string) string {
	return "/metalakes/" + seg(ml) + "/objects/" + objType + "/" + seg(fullName)
}

func (c *client) objectTags(ctx context.Context, ml, objType, fullName string) ([]tagInfo, error) {
	var out struct {
		Tags []tagInfo `json:"tags"`
	}
	return out.Tags, c.get(ctx, objectPath(ml, objType, fullName)+"/tags", detailsQuery, &out)
}

func (c *client) objectPolicies(ctx context.Context, ml, objType, fullName string) ([]policyInfo, error) {
	var out struct {
		Policies []policyInfo `json:"policies"`
	}
	return out.Policies, c.get(ctx, objectPath(ml, objType, fullName)+"/policies", detailsQuery, &out)
}

func (c *client) objectOwner(ctx context.Context, ml, objType, fullName string) (*owner, error) {
	var out struct {
		Owner *owner `json:"owner"`
	}
	return out.Owner, c.get(ctx, "/metalakes/"+seg(ml)+"/owners/"+objType+"/"+seg(fullName), nil, &out)
}

// absent reports whether err is Gravitino's 404 for a path it does not serve, as a server older than 2.0 answers for glossary terms and domains, which also means the feature is not there.
func absent(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

type termOwner struct {
	Name string `json:"name"`
}

type term struct {
	Name       string            `json:"name"`
	Definition string            `json:"definition"`
	Synonyms   []string          `json:"synonyms"`
	Status     string            `json:"status"`
	Domains    []string          `json:"domains"`
	Broader    []string          `json:"broader"`
	Related    []string          `json:"related"`
	Properties map[string]string `json:"properties"`
	Owner      *termOwner        `json:"owner"`
}

type objectRef struct {
	FullName string `json:"fullName"`
	Type     string `json:"type"`
}

type termBinding struct {
	Kind   string    `json:"kind"`
	Object objectRef `json:"object"`
}

type domain struct {
	Name       string `json:"name"`
	Status     string `json:"status"`
	BackingTag *struct {
		Name string `json:"name"`
	} `json:"backingTag"`
}

type domainRelation struct {
	Relation string `json:"relation"`
}

type domainMember struct {
	Object    objectRef        `json:"object"`
	Relations []domainRelation `json:"relations"`
}

func (c *client) listTerms(ctx context.Context, ml string) ([]term, error) {
	var out struct {
		Terms []term `json:"terms"`
	}
	return out.Terms, c.get(ctx, "/metalakes/"+seg(ml)+"/terms", detailsQuery, &out)
}

// termBindings lists the objects a term is implemented by; the metrics of semantic models that use it are left out.
func (c *client) termBindings(ctx context.Context, ml, name string) ([]termBinding, error) {
	var out struct {
		Bindings []termBinding `json:"bindings"`
	}
	return out.Bindings, c.get(ctx, "/metalakes/"+seg(ml)+"/terms/"+seg(name)+"/objects", url.Values{"kind": []string{"implemented_by"}}, &out)
}

func (c *client) listDomains(ctx context.Context, ml string) ([]domain, error) {
	var out struct {
		Domains []domain `json:"domains"`
	}
	return out.Domains, c.get(ctx, "/metalakes/"+seg(ml)+"/domains", detailsQuery, &out)
}

// domainMembers lists the objects that carry a domain's backing tag themselves, and those of its subdomains.
func (c *client) domainMembers(ctx context.Context, ml, name string) ([]domainMember, error) {
	var out struct {
		Members []domainMember `json:"members"`
	}
	return out.Members, c.get(ctx, "/metalakes/"+seg(ml)+"/domains/"+seg(name)+"/objects", nil, &out)
}
