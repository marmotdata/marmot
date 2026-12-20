package lightdash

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
)

const (
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 64 << 20
	maxErrorMessage  = 300
	requestTimeout   = 120 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer Retry-After is reported rather than slept through.
	maxBackoff = 60 * time.Second
	userAgent  = "marmot-plugin-lightdash"
	// runsPageSize is how many scheduler runs the watcher reads per poll, newest first.
	runsPageSize = 100
)

// apiError is a failed Lightdash call. Its message is Lightdash's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Lightdash: %d %s", e.Status, e.Message)
}

func isNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

type client struct {
	base          string
	authorization string
	http          *http.Client
	sleep         func(context.Context, time.Duration) error
}

func newClient(httpClient *http.Client, baseURL, authorization string) *client {
	httpClient.Timeout = requestTimeout
	// A redirect would carry the token to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:          strings.TrimRight(baseURL, "/"),
		authorization: authorization,
		http:          httpClient,
		sleep: func(ctx context.Context, d time.Duration) error {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(d):
				return nil
			}
		},
	}
}

// envelope is how Lightdash wraps every answer: {"status":"ok","results":...} or {"status":"error","error":{...}}.
type envelope struct {
	Status  string          `json:"status"`
	Results json.RawMessage `json:"results"`
}

// do sends one API request and decodes the envelope's results into out. Reads and 429s are retried; a write that reached Lightdash and failed with a 5xx is not, since it may have been applied.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
	}
	u := c.base + path
	if len(query) > 0 {
		u += "?" + query.Encode()
	}

	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if payload != nil {
			reader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, u, reader)
		if err != nil {
			return fmt.Errorf("building request: %w", err)
		}
		req.Header.Set("Authorization", c.authorization)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent)
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if method == http.MethodGet && attempt < maxRetries {
				if err := c.sleep(ctx, backoff(attempt)); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("calling Lightdash: %w", err)
		}
		raw, err := readBody(resp)
		if err != nil {
			return err
		}

		retryable := resp.StatusCode == http.StatusTooManyRequests || (method == http.MethodGet && resp.StatusCode >= 500)
		if retryable && attempt < maxRetries {
			wait := backoff(attempt)
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if secs, err := strconv.Atoi(ra); err == nil {
					wait = time.Duration(secs) * time.Second
				}
			}
			if wait > maxBackoff {
				return &apiError{Status: resp.StatusCode, Message: fmt.Sprintf("rate limited; Lightdash asks to wait %s", wait)}
			}
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return responseError(resp.StatusCode, raw)
		}
		var env envelope
		if err := json.Unmarshal(raw, &env); err != nil {
			return fmt.Errorf("decoding Lightdash response from %s: %w", path, err)
		}
		if env.Status != "ok" {
			return responseError(resp.StatusCode, raw)
		}
		if out == nil || len(env.Results) == 0 || string(env.Results) == "null" {
			return nil
		}
		if err := json.Unmarshal(env.Results, out); err != nil {
			return fmt.Errorf("decoding Lightdash response from %s: %w", path, err)
		}
		return nil
	}
}

func readBody(resp *http.Response) ([]byte, error) {
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading Lightdash response: %w", err)
	}
	if len(raw) > maxResponseBytes {
		return nil, fmt.Errorf("Lightdash response is larger than %d bytes", maxResponseBytes)
	}
	return raw, nil
}

// responseError keeps Lightdash's error message, cut short and printable, and nothing else of the response.
func responseError(status int, raw []byte) error {
	var body struct {
		Error struct {
			Message string `json:"message"`
			Name    string `json:"name"`
		} `json:"error"`
	}
	_ = json.Unmarshal(raw, &body)
	msg := body.Error.Message
	if msg == "" {
		msg = body.Error.Name
	}
	msg = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, msg)
	if len(msg) > maxErrorMessage {
		msg = msg[:maxErrorMessage]
	}
	if msg == "" {
		msg = http.StatusText(status)
	}
	return &apiError{Status: status, Message: msg}
}

func backoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * 500 * time.Millisecond
}

// seg escapes one path segment.
func seg(s string) string { return url.PathEscape(s) }

func projectPath(projectUUID string) string { return "/api/v1/projects/" + seg(projectUUID) }

func (c *client) getOrganization(ctx context.Context) (*organization, error) {
	var out organization
	return &out, c.do(ctx, http.MethodGet, "/api/v1/org", nil, nil, &out)
}

func (c *client) listProjects(ctx context.Context) ([]orgProject, error) {
	var out []orgProject
	return out, c.do(ctx, http.MethodGet, "/api/v1/org/projects", nil, nil, &out)
}

func (c *client) getProject(ctx context.Context, projectUUID string) (*project, error) {
	var out project
	return &out, c.do(ctx, http.MethodGet, projectPath(projectUUID), nil, nil, &out)
}

func (c *client) listExplores(ctx context.Context, projectUUID string) ([]exploreSummary, error) {
	var out []exploreSummary
	return out, c.do(ctx, http.MethodGet, projectPath(projectUUID)+"/explores", nil, nil, &out)
}

func (c *client) getExplore(ctx context.Context, projectUUID, name string) (*explore, error) {
	var out explore
	return &out, c.do(ctx, http.MethodGet, projectPath(projectUUID)+"/explores/"+seg(name), nil, nil, &out)
}

func (c *client) listSpaces(ctx context.Context, projectUUID string) ([]space, error) {
	var out []space
	return out, c.do(ctx, http.MethodGet, projectPath(projectUUID)+"/spaces", nil, nil, &out)
}

func (c *client) getSpace(ctx context.Context, projectUUID, spaceUUID string) (*space, error) {
	var out space
	return &out, c.do(ctx, http.MethodGet, projectPath(projectUUID)+"/spaces/"+seg(spaceUUID), nil, nil, &out)
}

func (c *client) listCharts(ctx context.Context, projectUUID string) ([]chartSummary, error) {
	var out []chartSummary
	return out, c.do(ctx, http.MethodGet, projectPath(projectUUID)+"/charts", nil, nil, &out)
}

func (c *client) getChart(ctx context.Context, projectUUID, chartUUID string) (*savedChart, error) {
	var out savedChart
	return &out, c.do(ctx, http.MethodGet, "/api/v2/projects/"+seg(projectUUID)+"/saved/"+seg(chartUUID), nil, nil, &out)
}

func (c *client) listDashboards(ctx context.Context, projectUUID string) ([]dashboardSummary, error) {
	var out []dashboardSummary
	return out, c.do(ctx, http.MethodGet, projectPath(projectUUID)+"/dashboards", nil, nil, &out)
}

func (c *client) getDashboard(ctx context.Context, projectUUID, dashboardUUID string) (*dashboard, error) {
	var out dashboard
	return &out, c.do(ctx, http.MethodGet, "/api/v2/projects/"+seg(projectUUID)+"/dashboards/"+seg(dashboardUUID), nil, nil, &out)
}

// moveContent moves one chart or dashboard to another space with the v2 content API.
func (c *client) moveContent(ctx context.Context, projectUUID string, item map[string]string, targetSpaceUUID string) error {
	body := map[string]any{
		"action": map[string]any{"type": "move", "targetSpaceUuid": targetSpaceUUID},
		"item":   item,
	}
	return c.do(ctx, http.MethodPost, "/api/v2/content/"+seg(projectUUID)+"/move", nil, body, nil)
}

// executeChart starts a saved chart's query and returns its query UUID.
func (c *client) executeChart(ctx context.Context, projectUUID, chartUUID string, limit int) (string, error) {
	var out struct {
		QueryUUID string `json:"queryUuid"`
	}
	body := map[string]any{"chartUuid": chartUUID, "limit": limit}
	if err := c.do(ctx, http.MethodPost, "/api/v2/projects/"+seg(projectUUID)+"/query/chart", nil, body, &out); err != nil {
		return "", err
	}
	if out.QueryUUID == "" {
		return "", errors.New("Lightdash started no query for the chart")
	}
	return out.QueryUUID, nil
}

// queryResults reads the first page of an async query's results, or its status while it runs.
func (c *client) queryResults(ctx context.Context, projectUUID, queryUUID string, pageSize int) (*queryPage, error) {
	var out queryPage
	q := url.Values{"page": {"1"}, "pageSize": {strconv.Itoa(pageSize)}}
	return &out, c.do(ctx, http.MethodGet, "/api/v2/projects/"+seg(projectUUID)+"/query/"+seg(queryUUID), q, nil, &out)
}

func (c *client) validationResults(ctx context.Context, projectUUID string) ([]validationError, error) {
	var out []validationError
	return out, c.do(ctx, http.MethodGet, projectPath(projectUUID)+"/validate", nil, nil, &out)
}

func (c *client) getScheduler(ctx context.Context, schedulerUUID string) (*scheduler, error) {
	var out scheduler
	return &out, c.do(ctx, http.MethodGet, "/api/v1/schedulers/"+seg(schedulerUUID), nil, nil, &out)
}

func (c *client) sendScheduler(ctx context.Context, schedulerUUID string) (string, error) {
	var out struct {
		JobID string `json:"jobId"`
	}
	return out.JobID, c.do(ctx, http.MethodPost, "/api/v1/schedulers/"+seg(schedulerUUID)+"/send", nil, nil, &out)
}

// schedulerRuns reads a project's latest scheduler runs, newest first.
func (c *client) schedulerRuns(ctx context.Context, projectUUID string) ([]schedulerRun, error) {
	var out struct {
		Data []schedulerRun `json:"data"`
	}
	q := url.Values{"page": {"1"}, "pageSize": {strconv.Itoa(runsPageSize)}, "sortBy": {"scheduledTime"}, "sortDirection": {"desc"}}
	return out.Data, c.do(ctx, http.MethodGet, "/api/v1/schedulers/"+seg(projectUUID)+"/runs", q, nil, &out)
}

func (c *client) refreshProject(ctx context.Context, projectUUID string) (string, error) {
	var out struct {
		JobUUID string `json:"jobUuid"`
	}
	return out.JobUUID, c.do(ctx, http.MethodPost, projectPath(projectUUID)+"/refresh", nil, map[string]any{}, &out)
}

// API types: only the fields the plugin reads. Field names follow Lightdash's published OpenAPI definition.

type organization struct {
	OrganizationUUID string `json:"organizationUuid"`
	Name             string `json:"name"`
}

type orgProject struct {
	ProjectUUID       string `json:"projectUuid"`
	Name              string `json:"name"`
	Type              string `json:"type"`
	WarehouseType     string `json:"warehouseType"`
	CreatedByUserName string `json:"createdByUserName"`
}

// warehouseConnection holds the connection settings Lightdash returns without secrets. Only names of places are read: never a user, password, key or token.
type warehouseConnection struct {
	Type           string `json:"type"`
	Host           string `json:"host"`
	Port           any    `json:"port"`
	DBName         string `json:"dbname"`
	Database       string `json:"database"`
	Schema         string `json:"schema"`
	Account        string `json:"account"`
	Warehouse      string `json:"warehouse"`
	Project        string `json:"project"`
	Dataset        string `json:"dataset"`
	Catalog        string `json:"catalog"`
	ServerHostName string `json:"serverHostName"`
	Region         string `json:"region"`
}

// portString is the connection's port as text, whatever JSON type it arrived as.
func (w warehouseConnection) portString() string {
	switch p := w.Port.(type) {
	case float64:
		return strconv.FormatFloat(p, 'f', -1, 64)
	case string:
		return strings.TrimSpace(p)
	}
	return ""
}

// databaseName is the connection's default database, whichever field the warehouse type keeps it in.
func (w warehouseConnection) databaseName() string {
	switch strings.ToLower(w.Type) {
	case "bigquery":
		return w.Project
	case "databricks":
		return orDefault(w.Catalog, w.Database)
	case "postgres", "redshift", "trino":
		return w.DBName
	}
	return w.Database
}

// schemaName is the connection's default schema, or dataset for BigQuery.
func (w warehouseConnection) schemaName() string {
	if strings.ToLower(w.Type) == "bigquery" {
		return w.Dataset
	}
	if strings.ToLower(w.Type) == "databricks" {
		return w.Database
	}
	return w.Schema
}

// hostName is the host the connection reaches, or the Databricks workspace host.
func (w warehouseConnection) hostName() string {
	return orDefault(w.Host, w.ServerHostName)
}

// dbtConnection holds the dbt project settings Lightdash returns. Only where the project comes from is read: never a token, key or manifest.
type dbtConnection struct {
	Type           string `json:"type"`
	Repository     string `json:"repository"`
	Branch         string `json:"branch"`
	ProjectSubPath string `json:"project_sub_path"`
	HostDomain     string `json:"host_domain"`
	Target         string `json:"target"`
	EnvironmentID  string `json:"environment_id"`
	Organization   string `json:"organization"`
	Project        string `json:"project"`
}

type project struct {
	OrganizationUUID    string              `json:"organizationUuid"`
	ProjectUUID         string              `json:"projectUuid"`
	Name                string              `json:"name"`
	Type                string              `json:"type"`
	DBTVersion          string              `json:"dbtVersion"`
	UpstreamProjectUUID string              `json:"upstreamProjectUuid"`
	WarehouseConnection warehouseConnection `json:"warehouseConnection"`
	DBTConnection       dbtConnection       `json:"dbtConnection"`
}

type inlineError struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type exploreSummary struct {
	Name         string        `json:"name"`
	Label        string        `json:"label"`
	Type         string        `json:"type"`
	GroupLabel   string        `json:"groupLabel"`
	DatabaseName string        `json:"databaseName"`
	SchemaName   string        `json:"schemaName"`
	Description  string        `json:"description"`
	Errors       []inlineError `json:"errors"`
}

type field struct {
	Name                          string `json:"name"`
	Label                         string `json:"label"`
	Type                          string `json:"type"`
	Table                         string `json:"table"`
	Description                   string `json:"description"`
	Hidden                        bool   `json:"hidden"`
	TimeIntervalBaseDimensionName string `json:"timeIntervalBaseDimensionName"`
}

type compiledTable struct {
	Name             string           `json:"name"`
	OriginalName     string           `json:"originalName"`
	Label            string           `json:"label"`
	Database         string           `json:"database"`
	Schema           string           `json:"schema"`
	SQLTable         string           `json:"sqlTable"`
	Description      string           `json:"description"`
	DBTModelUniqueID string           `json:"dbtModelUniqueId"`
	PrimaryKey       []string         `json:"primaryKey"`
	Dimensions       map[string]field `json:"dimensions"`
	Metrics          map[string]field `json:"metrics"`
}

type exploreJoin struct {
	Table string `json:"table"`
}

type explore struct {
	Name           string                   `json:"name"`
	Label          string                   `json:"label"`
	Type           string                   `json:"type"`
	GroupLabel     string                   `json:"groupLabel"`
	BaseTable      string                   `json:"baseTable"`
	JoinedTables   []exploreJoin            `json:"joinedTables"`
	Tables         map[string]compiledTable `json:"tables"`
	TargetDatabase string                   `json:"targetDatabase"`
	YMLPath        string                   `json:"ymlPath"`
	SQLPath        string                   `json:"sqlPath"`
}

type space struct {
	UUID            string `json:"uuid"`
	Name            string `json:"name"`
	ProjectUUID     string `json:"projectUuid"`
	ParentSpaceUUID string `json:"parentSpaceUuid"`
	Path            string `json:"path"`
	Slug            string `json:"slug"`
}

type user struct {
	UserUUID  string `json:"userUuid"`
	FirstName string `json:"firstName"`
	LastName  string `json:"lastName"`
	Email     string `json:"email"`
}

func (u *user) displayName() string {
	if u == nil {
		return ""
	}
	return strings.TrimSpace(u.FirstName + " " + u.LastName)
}

type chartSummary struct {
	UUID          string `json:"uuid"`
	Name          string `json:"name"`
	SpaceUUID     string `json:"spaceUuid"`
	DashboardUUID string `json:"dashboardUuid"`
	Source        string `json:"source"`
	ChartKind     string `json:"chartKind"`
}

type metricQuery struct {
	ExploreName string   `json:"exploreName"`
	Dimensions  []string `json:"dimensions"`
	Metrics     []string `json:"metrics"`
}

type savedChart struct {
	UUID          string      `json:"uuid"`
	Name          string      `json:"name"`
	Description   string      `json:"description"`
	Slug          string      `json:"slug"`
	ProjectUUID   string      `json:"projectUuid"`
	SpaceUUID     string      `json:"spaceUuid"`
	SpaceName     string      `json:"spaceName"`
	DashboardUUID string      `json:"dashboardUuid"`
	TableName     string      `json:"tableName"`
	MetricQuery   metricQuery `json:"metricQuery"`
	ChartConfig   struct {
		Type string `json:"type"`
	} `json:"chartConfig"`
	UpdatedAt     string `json:"updatedAt"`
	CreatedAt     string `json:"createdAt"`
	UpdatedByUser *user  `json:"updatedByUser"`
}

type dashboardSummary struct {
	UUID      string `json:"uuid"`
	Name      string `json:"name"`
	SpaceUUID string `json:"spaceUuid"`
}

type dashboardTile struct {
	UUID       string `json:"uuid"`
	Type       string `json:"type"`
	Properties struct {
		SavedChartUUID     string `json:"savedChartUuid"`
		Title              string `json:"title"`
		ChartName          string `json:"chartName"`
		BelongsToDashboard bool   `json:"belongsToDashboard"`
	} `json:"properties"`
}

type dashboard struct {
	UUID          string          `json:"uuid"`
	Name          string          `json:"name"`
	Description   string          `json:"description"`
	Slug          string          `json:"slug"`
	ProjectUUID   string          `json:"projectUuid"`
	SpaceUUID     string          `json:"spaceUuid"`
	SpaceName     string          `json:"spaceName"`
	Tiles         []dashboardTile `json:"tiles"`
	UpdatedAt     string          `json:"updatedAt"`
	CreatedAt     string          `json:"createdAt"`
	UpdatedByUser *user           `json:"updatedByUser"`
	Owner         *user           `json:"owner"`
}

// resultCell is one value of a result row: Lightdash gives the raw value and its formatted text.
type resultCell struct {
	Value struct {
		Raw json.RawMessage `json:"raw"`
	} `json:"value"`
}

type queryPage struct {
	QueryUUID string                  `json:"queryUuid"`
	Status    string                  `json:"status"`
	Error     string                  `json:"error"`
	Rows      []map[string]resultCell `json:"rows"`
}

type validationError struct {
	ValidationUUID string `json:"validationUuid"`
	Source         string `json:"source"`
	ErrorType      string `json:"errorType"`
	Error          string `json:"error"`
	Name           string `json:"name"`
	CreatedAt      string `json:"createdAt"`
	ChartUUID      string `json:"chartUuid"`
	DashboardUUID  string `json:"dashboardUuid"`
	SpaceUUID      string `json:"spaceUuid"`
	TableName      string `json:"tableName"`
	FieldName      string `json:"fieldName"`
}

type schedulerTarget struct {
	Recipient         string `json:"recipient"`
	Channel           string `json:"channel"`
	Webhook           string `json:"webhook"`
	GoogleChatWebhook string `json:"googleChatWebhook"`
}

// kind is the destination type, told apart by which field a target carries.
func (t schedulerTarget) kind() string {
	switch {
	case t.Recipient != "":
		return "email"
	case t.Channel != "":
		return "slack"
	case t.Webhook != "":
		return "msteams"
	case t.GoogleChatWebhook != "":
		return "googlechat"
	}
	return "unknown"
}

type scheduler struct {
	SchedulerUUID  string            `json:"schedulerUuid"`
	Name           string            `json:"name"`
	ProjectUUID    string            `json:"projectUuid"`
	Enabled        bool              `json:"enabled"`
	Format         string            `json:"format"`
	Cron           string            `json:"cron"`
	UpdatedAt      string            `json:"updatedAt"`
	CreatedBy      string            `json:"createdBy"`
	SavedChartUUID string            `json:"savedChartUuid"`
	DashboardUUID  string            `json:"dashboardUuid"`
	SavedSQLUUID   string            `json:"savedSqlUuid"`
	Targets        []schedulerTarget `json:"targets"`
}

type schedulerRun struct {
	RunID         string `json:"runId"`
	SchedulerUUID string `json:"schedulerUuid"`
	SchedulerName string `json:"schedulerName"`
	ScheduledTime string `json:"scheduledTime"`
	RunStatus     string `json:"runStatus"`
	ResourceType  string `json:"resourceType"`
	ResourceUUID  string `json:"resourceUuid"`
	ResourceName  string `json:"resourceName"`
	Format        string `json:"format"`
}
