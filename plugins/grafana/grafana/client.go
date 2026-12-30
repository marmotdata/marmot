package grafana

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// maxSearchPages bounds the dashboard listing so a server that keeps
// answering full pages cannot hold discovery open forever.
const maxSearchPages = 1000

// client talks to the Grafana HTTP API. Grafana authenticates machine
// clients with a service account token sent as a bearer token.
type client struct {
	baseURL string
	token   string
	// tokenFile, when set, holds the bearer token instead of token. It is
	// read on every request, so a rotated file, such as a projected
	// Kubernetes service account token, takes effect at once.
	tokenFile string
	// tokenName names the token file in errors: the setting, or Marmot's
	// identity token, whose path is the host's and means nothing to a
	// person.
	tokenName string
	// userAgent, when set, names the task run a tool call is made for, so
	// Grafana's request log ties the call back to it.
	userAgent string
	http      *http.Client
}

// newClient builds a client for host. caPEM, when set, is the only set
// of roots a server certificate is checked against, for a Grafana behind
// a private CA, so verification can stay on.
func newClient(host, token string, verifySSL bool, caPEM string) (*client, error) {
	transport := http.DefaultTransport
	if !verifySSL || caPEM != "" {
		// Clone rather than replace, so proxy settings and connection
		// pooling behave the same with a custom TLS config.
		custom := http.DefaultTransport.(*http.Transport).Clone()
		custom.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, InsecureSkipVerify: !verifySSL} //nolint:gosec // verify_ssl off is the user's opt-in for self-signed servers
		if caPEM != "" {
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM([]byte(caPEM)) {
				return nil, errors.New("ca_certificate holds no PEM certificate")
			}
			custom.TLSClientConfig.RootCAs = pool
		}
		transport = custom
	}

	return &client{
		baseURL: host,
		token:   token,
		http: &http.Client{
			Timeout:   30 * time.Second,
			Transport: transport,
			// A redirect could carry the bearer token to another host on
			// an older Go, and Grafana's API never redirects a JSON call:
			// one means the host is wrong, such as a login page.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// newConfigClient builds the client for a config, authenticating with
// its service account token, its token file, or, for an audience, the
// Marmot identity token the host minted for this call. The host rewrites
// that token while the call runs, so it is read from the file the SDK
// names on every request, as a token file is.
func newConfigClient(ctx context.Context, config *Config) (*client, error) {
	c, err := newClient(config.Host, config.APIKey, config.VerifySSL, config.CACertificate)
	if err != nil {
		return nil, err
	}
	c.tokenFile = config.TokenFile
	if config.Audience != "" {
		file, ok := pluginsdk.IdentityTokenFile(ctx)
		if !ok {
			return nil, pluginsdk.ErrNoIdentityToken
		}
		c.tokenFile = file
		c.tokenName = "the Marmot identity token"
	}
	return c, nil
}

// get performs a GET against a path below the Grafana root and decodes
// the JSON response into out.
func (c *client) get(ctx context.Context, path string, query url.Values, out any) error {
	endpoint := c.baseURL + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("building request for %s: %w", path, err)
	}
	if err := c.setHeaders(req); err != nil {
		return err
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("requesting %s: %w", path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return newAPIError(path, resp)
	}

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decoding %s: %w", path, err)
	}
	return nil
}

func (c *client) setHeaders(req *http.Request) error {
	token, err := c.bearerToken()
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	return nil
}

// maxTokenFileBytes bounds the token file; a Kubernetes service account
// token is a JWT of a kilobyte or two.
const maxTokenFileBytes = 64 << 10

// bearerToken is the configured token, or the token file's content read
// now. Errors never quote the file.
func (c *client) bearerToken() (string, error) {
	if c.tokenFile == "" {
		return c.token, nil
	}
	name := c.tokenName
	if name == "" {
		name = "token_file"
	}
	f, err := os.Open(c.tokenFile)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", name, err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTokenFileBytes+1))
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", name, err)
	}
	if len(data) > maxTokenFileBytes {
		return "", fmt.Errorf("%s is too large to hold a token", name)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return "", fmt.Errorf("%s is empty", name)
	}
	// A token that could split the header is refused, not sent.
	if strings.ContainsAny(token, "\r\n\x00") {
		return "", fmt.Errorf("%s holds more than one line", name)
	}
	return token, nil
}

// errTooLarge is a response over the byte cap a tool reads.
var errTooLarge = errors.New("the response is too large")

// getLimited is get for the tools: it reads at most limit bytes of the
// response before decoding, so a query matching far more than a task can
// use fails fast instead of filling the plugin's memory. A non-200 answer
// becomes an apiError carrying the status, which is how a bad query (400
// or 422 from Prometheus and Loki) is told from a refused token.
func (c *client) getLimited(ctx context.Context, path string, query url.Values, limit int64, out any) (int, error) {
	endpoint := c.baseURL + path
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, fmt.Errorf("building request for %s: %w", path, err)
	}
	if err := c.setHeaders(req); err != nil {
		return 0, err
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return 0, fmt.Errorf("requesting %s: %w", path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return resp.StatusCode, newAPIError(path, resp)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return resp.StatusCode, fmt.Errorf("reading %s: %w", path, err)
	}
	if int64(len(body)) > limit {
		return resp.StatusCode, fmt.Errorf("%s: %w: over %d MiB, so narrow the query or its time range", path, errTooLarge, limit>>20)
	}
	if err := json.Unmarshal(body, out); err != nil {
		return resp.StatusCode, fmt.Errorf("decoding %s: %w", path, err)
	}
	return resp.StatusCode, nil
}

// maxWriteResponseBytes bounds what is read of the answer to a write,
// which is a short JSON object naming what was made.
const maxWriteResponseBytes = 64 << 10

// send performs a write (POST or DELETE) with a JSON body and decodes the
// answer into out when it is not nil. Any 2xx answer is success.
func (c *client) send(ctx context.Context, method, path string, body, out any) error {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return fmt.Errorf("encoding the request for %s: %w", path, err)
		}
		reader = strings.NewReader(string(data))
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, reader)
	if err != nil {
		return fmt.Errorf("building request for %s: %w", path, err)
	}
	if err := c.setHeaders(req); err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("requesting %s: %w", path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return newAPIError(path, resp)
	}
	if out == nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxWriteResponseBytes+1))
	if err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	if len(data) > maxWriteResponseBytes {
		return fmt.Errorf("%s: %w", path, errTooLarge)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fmt.Errorf("decoding %s: %w", path, err)
	}
	return nil
}

// apiError is a non-200 response from Grafana. Grafana wraps most
// failures as {"message": "..."}; the message is kept because it is
// what tells a wrong token ("Invalid API key") from a missing permission.
type apiError struct {
	Path    string
	Status  int
	Message string
}

func newAPIError(path string, resp *http.Response) *apiError {
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))

	// Prometheus and Loki answer through the data source proxy with
	// {"status": "error", "error": "..."}; Grafana itself with message.
	var payload struct {
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	message := ""
	switch {
	case json.Unmarshal(body, &payload) == nil && payload.Message != "":
		message = payload.Message
	case payload.Error != "":
		message = payload.Error
	default:
		message = strings.TrimSpace(string(body))
	}

	return &apiError{Path: path, Status: resp.StatusCode, Message: message}
}

func (e *apiError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("%s: %s", e.Path, http.StatusText(e.Status))
	}
	return fmt.Sprintf("%s: %s: %s", e.Path, http.StatusText(e.Status), e.Message)
}

// searchHit is one dashboard in a /api/search listing. Only the uid is
// needed: everything else comes from the dashboard endpoint.
type searchHit struct {
	UID         string `json:"uid"`
	Title       string `json:"title"`
	FolderUID   string `json:"folderUid"`
	FolderTitle string `json:"folderTitle"`
}

// searchDashboards lists every dashboard. Grafana pages the search
// endpoint with 1-based page numbers and ends the listing with a short
// page.
func (c *client) searchDashboards(ctx context.Context, pageSize int) ([]searchHit, error) {
	var all []searchHit

	for page := 1; page <= maxSearchPages; page++ {
		query := url.Values{}
		query.Set("type", "dash-db")
		query.Set("page", strconv.Itoa(page))
		query.Set("limit", strconv.Itoa(pageSize))

		var hits []searchHit
		if err := c.get(ctx, "/api/search", query, &hits); err != nil {
			return nil, err
		}

		all = append(all, hits...)
		if len(hits) < pageSize {
			return all, nil
		}
	}

	log.Warn().Int("pages", maxSearchPages).Int("dashboards", len(all)).
		Msg("Stopped listing dashboards at the page cap")
	return all, nil
}

// dashboardResponse is /api/dashboards/uid/{uid}: the dashboard's own
// JSON model plus the metadata Grafana keeps about it.
type dashboardResponse struct {
	Dashboard dashboard     `json:"dashboard"`
	Meta      dashboardMeta `json:"meta"`
}

type dashboard struct {
	ID            int64       `json:"id"`
	UID           string      `json:"uid"`
	Title         string      `json:"title"`
	Description   string      `json:"description"`
	Tags          []string    `json:"tags"`
	Panels        []panel     `json:"panels"`
	Rows          []legacyRow `json:"rows"`
	SchemaVersion int         `json:"schemaVersion"`
	Version       int         `json:"version"`
	Refresh       flexString  `json:"refresh"`
	Time          timeRange   `json:"time"`
	// Templating holds the variables and Annotations the events drawn over panels. They are left as they came, since a dashboard is no place to be strict.
	Templating  json.RawMessage `json:"templating"`
	Annotations json.RawMessage `json:"annotations"`
}

// legacyRow is the row layout dashboards used before schema version 16.
// Grafana upgrades those in the browser but the API returns them as
// stored, so their panels have to be lifted out here.
type legacyRow struct {
	Panels []panel `json:"panels"`
}

type timeRange struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type dashboardMeta struct {
	Slug        string `json:"slug"`
	URL         string `json:"url"`
	FolderID    int64  `json:"folderId"`
	FolderUID   string `json:"folderUid"`
	FolderTitle string `json:"folderTitle"`
	Created     string `json:"created"`
	Updated     string `json:"updated"`
	CreatedBy   string `json:"createdBy"`
	UpdatedBy   string `json:"updatedBy"`
	Version     int    `json:"version"`
	Provisioned bool   `json:"provisioned"`
}

func (c *client) dashboard(ctx context.Context, uid string) (*dashboardResponse, error) {
	var resp dashboardResponse
	if err := c.get(ctx, "/api/dashboards/uid/"+url.PathEscape(uid), nil, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// panel is one panel of a dashboard. A row panel carries its panels
// inside it while collapsed; a library panel reference carries only the
// uid of the shared panel it stands for.
type panel struct {
	ID           int64          `json:"id"`
	Type         string         `json:"type"`
	Title        string         `json:"title"`
	Description  string         `json:"description"`
	Collapsed    bool           `json:"collapsed"`
	Panels       []panel        `json:"panels"`
	Datasource   *datasourceRef `json:"datasource"`
	Targets      []target       `json:"targets"`
	LibraryPanel *libraryRef    `json:"libraryPanel"`
}

type libraryRef struct {
	UID  string `json:"uid"`
	Name string `json:"name"`
}

// target is one query of a panel. Which field holds the query text
// depends on the data source plugin: SQL sources write rawSql, the
// community ClickHouse source writes query, Prometheus and Loki write
// expr.
type target struct {
	RefID      string         `json:"refId"`
	Datasource *datasourceRef `json:"datasource"`
	RawSQL     flexString     `json:"rawSql"`
	Query      flexString     `json:"query"`
	Expr       flexString     `json:"expr"`
	// QueryText is where the Snowflake data sources keep their SQL.
	QueryText flexString `json:"queryText"`
	// Project, Dataset and Table name the table a query builder reads,
	// as the BigQuery and SQL builders record it beside the SQL.
	Project flexString `json:"project"`
	Dataset flexString `json:"dataset"`
	Table   flexString `json:"table"`
	// Hide is true on a query that is switched off. It is left as it came, since a dashboard is no place to be strict.
	Hide any `json:"hide"`
}

// datasourceRef is how a panel or target names its data source. Grafana
// 8.3 and later write {type, uid}; older dashboards write a bare string
// holding either the data source's name or its uid.
type datasourceRef struct {
	Type string `json:"type"`
	UID  string `json:"uid"`
}

func (d *datasourceRef) UnmarshalJSON(b []byte) error {
	var raw any
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}

	switch v := raw.(type) {
	case string:
		*d = datasourceRef{UID: v}
	case map[string]any:
		uid, _ := v["uid"].(string)
		typ, _ := v["type"].(string)
		*d = datasourceRef{Type: typ, UID: uid}
	default:
		// null or a shape no Grafana version writes: treat as unset
		// rather than fail the whole dashboard.
		*d = datasourceRef{}
	}
	return nil
}

// flexString decodes a field that Grafana has written as a string in
// some versions and as another JSON type in others: refresh is false
// when auto refresh is off, and query is an object for some data
// source plugins. Anything that is not a string, number or true reads
// as empty.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	var raw any
	if err := json.Unmarshal(b, &raw); err != nil {
		return err
	}

	switch v := raw.(type) {
	case string:
		*f = flexString(v)
	case bool:
		if v {
			*f = "true"
		} else {
			*f = ""
		}
	case float64:
		*f = flexString(strconv.FormatFloat(v, 'f', -1, 64))
	default:
		*f = ""
	}
	return nil
}

// libraryElementResponse is /api/library-elements/{uid}. The model is
// the full panel the dashboard reference stands for.
type libraryElementResponse struct {
	Result struct {
		Model panel `json:"model"`
	} `json:"result"`
}

func (c *client) libraryPanel(ctx context.Context, uid string) (*panel, error) {
	var resp libraryElementResponse
	if err := c.get(ctx, "/api/library-elements/"+url.PathEscape(uid), nil, &resp); err != nil {
		return nil, err
	}
	return &resp.Result.Model, nil
}

// datasource is one entry of /api/datasources. Only the descriptive
// fields are decoded: the listing never includes secrets, and this
// struct makes sure none are picked up should that ever change.
type datasource struct {
	ID        int64  `json:"id"`
	UID       string `json:"uid"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	TypeName  string `json:"typeName"`
	URL       string `json:"url"`
	Database  string `json:"database"`
	IsDefault bool   `json:"isDefault"`
	ReadOnly  bool   `json:"readOnly"`
	Access    string `json:"access"`
	JSONData  struct {
		Database string `json:"database"`
		// Schema is the Snowflake data sources' default schema.
		Schema string `json:"schema"`
		// DefaultProject is the BigQuery data source's project.
		DefaultProject string `json:"defaultProject"`
		// Index is the Elasticsearch or OpenSearch index or pattern.
		Index string `json:"index"`
		// Header1 and the others are the names of headers sent with every query.
		Header1 string `json:"httpHeaderName1"`
		Header2 string `json:"httpHeaderName2"`
		Header3 string `json:"httpHeaderName3"`
		Header4 string `json:"httpHeaderName4"`
	} `json:"jsonData"`
}

// databaseName is the database a data source connects to. Newer Grafana
// releases keep it in jsonData and leave the top-level field empty.
func (d *datasource) databaseName() string {
	if d.Database != "" {
		return d.Database
	}
	if d.JSONData.Database != "" {
		return d.JSONData.Database
	}
	return d.JSONData.DefaultProject
}

// defaultSchema is the schema a Snowflake data source qualifies
// unqualified tables with. Other types have none.
func (d *datasource) defaultSchema() string {
	if src, ok := datasourceMap[d.Type]; ok && src.Technology == "snowflake" {
		return d.JSONData.Schema
	}
	return ""
}

func (c *client) datasources(ctx context.Context) ([]datasource, error) {
	var list []datasource
	if err := c.get(ctx, "/api/datasources", nil, &list); err != nil {
		return nil, err
	}
	return list, nil
}
