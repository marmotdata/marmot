package posthog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer Retry-After is reported rather than slept through.
	maxBackoff = 60 * time.Second
	userAgent  = "marmot-plugin-posthog"
	// maxPages stops a listing that never ends, such as a server that ignores the offset.
	maxPages = 10000
)

// apiError is a failed PostHog call. Its message is PostHog's own, never the request, so the key cannot end up in it.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("PostHog: %d %s %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("PostHog: %d %s", e.Status, e.Message)
}

// parseHost turns the host setting into the API root: us and eu name PostHog Cloud's regions, anything else is the address of a self-hosted PostHog. Plain http is accepted only on a loopback address, so the key never crosses a network in the clear.
func parseHost(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	switch strings.ToLower(raw) {
	case "", "us":
		raw = "https://us.posthog.com"
	case "eu":
		raw = "https://eu.posthog.com"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Opaque != "" {
		return nil, fmt.Errorf("host %q is not us, eu or a URL", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("host %q must not carry credentials, a query or a fragment", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		ip := net.ParseIP(u.Hostname())
		if u.Hostname() != "localhost" && (ip == nil || !ip.IsLoopback()) {
			return nil, fmt.Errorf("host %q must use https", raw)
		}
	default:
		return nil, fmt.Errorf("host %q must use https", raw)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

type client struct {
	base  *url.URL
	token string
	http  *http.Client
	sleep func(context.Context, time.Duration) error
}

func newClient(httpClient *http.Client, base *url.URL, token string) *client {
	httpClient.Timeout = requestTimeout
	// A redirect would carry the bearer token to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		base:  base,
		token: token,
		http:  httpClient,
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

// errorBody is the shape of a PostHog error response.
type errorBody struct {
	Type   string `json:"type"`
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// do sends one request and decodes the response into out. Reads and 429s are retried; a write that reached PostHog and failed with a 5xx is not, since it may have been applied. The saved-query lineage lookup is a POST that only reads, so it is retried like a GET.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encoding request: %w", err)
		}
	}
	u := *c.base
	u.Path += path
	u.RawQuery = query.Encode()
	idempotent := method == http.MethodGet || strings.HasSuffix(path, "/ancestors/")

	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, u.String(), bytes.NewReader(payload))
		if err != nil {
			return fmt.Errorf("building request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", userAgent)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}

		resp, err := c.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if idempotent && attempt < maxRetries {
				if err := c.sleep(ctx, backoff(attempt)); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("calling PostHog: %w", err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("reading PostHog response: %w", readErr)
		}
		if len(raw) > maxResponseBytes {
			return fmt.Errorf("PostHog response is larger than %d bytes", maxResponseBytes)
		}

		retryable := resp.StatusCode == http.StatusTooManyRequests || (idempotent && resp.StatusCode >= 500)
		if retryable && attempt < maxRetries {
			wait := backoff(attempt)
			if ra := resp.Header.Get("Retry-After"); ra != "" {
				if secs, err := strconv.Atoi(ra); err == nil {
					wait = time.Duration(secs) * time.Second
				}
			}
			if wait > maxBackoff {
				return &apiError{Status: resp.StatusCode, Message: fmt.Sprintf("rate limited; PostHog asks to wait %s", wait)}
			}
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			var eb errorBody
			_ = json.Unmarshal(raw, &eb)
			msg := eb.Detail
			if msg == "" {
				msg = http.StatusText(resp.StatusCode)
			}
			return &apiError{Status: resp.StatusCode, Code: clean(eb.Code), Message: clean(msg)}
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decoding PostHog %s %s: %w", method, path, err)
		}
		return nil
	}
}

func backoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * 500 * time.Millisecond
}

// clean bounds a message from PostHog and strips control characters, so it can go into an error and a log line.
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

type page[T any] struct {
	Count   int     `json:"count"`
	Next    *string `json:"next"`
	Results []T     `json:"results"`
}

// list reads every page of a limit and offset paginated endpoint. The offset is counted here rather than taken from the next link, so a request never leaves the configured host.
func list[T any](ctx context.Context, c *client, path string, query url.Values, pageSize int) ([]T, error) {
	var all []T
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	offset := 0
	for range maxPages {
		q.Set("limit", strconv.Itoa(pageSize))
		if offset > 0 {
			q.Set("offset", strconv.Itoa(offset))
		} else {
			q.Del("offset")
		}
		var p page[T]
		if err := c.do(ctx, http.MethodGet, path, q, nil, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Results...)
		if p.Next == nil || *p.Next == "" || len(p.Results) == 0 {
			return all, nil
		}
		offset += len(p.Results)
	}
	return nil, fmt.Errorf("listing %s: more than %d pages", path, maxPages)
}

// listPages reads every page of an endpoint paginated by page number, as saved queries are.
func listPages[T any](ctx context.Context, c *client, path string, query url.Values) ([]T, error) {
	var all []T
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	for n := 1; n <= maxPages; n++ {
		if n > 1 {
			q.Set("page", strconv.Itoa(n))
		}
		var p page[T]
		if err := c.do(ctx, http.MethodGet, path, q, nil, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Results...)
		if p.Next == nil || *p.Next == "" || len(p.Results) == 0 {
			return all, nil
		}
	}
	return nil, fmt.Errorf("listing %s: more than %d pages", path, maxPages)
}

// API shapes, from PostHog's OpenAPI schema (/api/schema/). Only the fields the plugin uses are decoded: a person's email, a definition's example values and a flag's targeting values are never read into these types.

type userBasic struct {
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

// displayName is a person's name as PostHog shows it, never their email.
func (u *userBasic) displayName() string {
	if u == nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimSpace(u.FirstName) + " " + strings.TrimSpace(u.LastName))
}

type organization struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type project struct {
	ID           int64    `json:"id"`
	UUID         string   `json:"uuid"`
	Organization string   `json:"organization"`
	Name         string   `json:"name"`
	Timezone     string   `json:"timezone"`
	Tags         []string `json:"tags"`
}

type eventDefinition struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Owner       *userBasic `json:"owner"`
	Description *string    `json:"description"`
	Tags        []string   `json:"tags"`
	CreatedAt   *string    `json:"created_at"`
	Verified    bool       `json:"verified"`
	Hidden      *bool      `json:"hidden"`
}

type propertyDefinition struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Description  *string  `json:"description"`
	Tags         []string `json:"tags"`
	PropertyType *string  `json:"property_type"`
	IsNumerical  bool     `json:"is_numerical"`
	Verified     bool     `json:"verified"`
	Hidden       *bool    `json:"hidden"`
}

type dashboardTile struct {
	DashboardID int64 `json:"dashboard_id"`
	Deleted     *bool `json:"deleted"`
}

type insight struct {
	ID             int64           `json:"id"`
	ShortID        string          `json:"short_id"`
	Name           *string         `json:"name"`
	DerivedName    *string         `json:"derived_name"`
	Description    *string         `json:"description"`
	Query          json.RawMessage `json:"query"`
	Dashboards     []int64         `json:"dashboards"`
	DashboardTiles []dashboardTile `json:"dashboard_tiles"`
	Tags           []string        `json:"tags"`
	CreatedAt      *string         `json:"created_at"`
	CreatedBy      *userBasic      `json:"created_by"`
	Deleted        bool            `json:"deleted"`
}

type dashboard struct {
	ID          int64      `json:"id"`
	Name        *string    `json:"name"`
	Description string     `json:"description"`
	Tags        []string   `json:"tags"`
	CreatedAt   string     `json:"created_at"`
	CreatedBy   *userBasic `json:"created_by"`
	Deleted     bool       `json:"deleted"`
}

type cohort struct {
	ID          int64      `json:"id"`
	Name        *string    `json:"name"`
	Description string     `json:"description"`
	IsStatic    bool       `json:"is_static"`
	CohortType  *string    `json:"cohort_type"`
	CreatedAt   *string    `json:"created_at"`
	CreatedBy   *userBasic `json:"created_by"`
	Deleted     bool       `json:"deleted"`
}

type featureFlag struct {
	ID        int64       `json:"id"`
	Key       string      `json:"key"`
	Name      string      `json:"name"`
	Filters   flagFilters `json:"filters"`
	Active    bool        `json:"active"`
	Archived  bool        `json:"archived"`
	Deleted   bool        `json:"deleted"`
	Version   int64       `json:"version"`
	Tags      []string    `json:"tags"`
	CreatedAt string      `json:"created_at"`
	CreatedBy *userBasic  `json:"created_by"`
}

// flagFilters holds only what a rollout summary needs. Each condition's property filters are counted, never decoded: their values can name people.
type flagFilters struct {
	Groups []struct {
		Properties        []json.RawMessage `json:"properties"`
		RolloutPercentage *float64          `json:"rollout_percentage"`
		Variant           *string           `json:"variant"`
	} `json:"groups"`
	Multivariate *struct {
		Variants []struct {
			Key               string  `json:"key"`
			RolloutPercentage float64 `json:"rollout_percentage"`
		} `json:"variants"`
	} `json:"multivariate"`
	AggregationGroupTypeIndex *int `json:"aggregation_group_type_index"`
}

type warehouseColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type warehouseTable struct {
	ID                 string            `json:"id"`
	Name               string            `json:"name"`
	Format             string            `json:"format"`
	URLPattern         string            `json:"url_pattern"`
	Columns            []json.RawMessage `json:"columns"`
	ExternalDataSource *struct {
		ID         string `json:"id"`
		SourceType string `json:"source_type"`
	} `json:"external_data_source"`
	ExternalSchema *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"external_schema"`
	Deleted *bool `json:"deleted"`
}

type savedQuery struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	Tags           []string          `json:"tags"`
	Columns        []json.RawMessage `json:"columns"`
	SyncFrequency  *string           `json:"sync_frequency"`
	IsMaterialized *bool             `json:"is_materialized"`
	CreatedAt      string            `json:"created_at"`
	CreatedBy      *userBasic        `json:"created_by"`
	Deleted        *bool             `json:"deleted"`
	IsTest         bool              `json:"is_test"`
}

type externalDataSource struct {
	ID         string         `json:"id"`
	SourceType string         `json:"source_type"`
	Prefix     *string        `json:"prefix"`
	JobInputs  map[string]any `json:"job_inputs"`
}

type batchExport struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Model       string `json:"model"`
	Interval    string `json:"interval"`
	Paused      bool   `json:"paused"`
	CreatedAt   string `json:"created_at"`
	Destination struct {
		Type   string         `json:"type"`
		Config map[string]any `json:"config"`
	} `json:"destination"`
	LatestRuns []batchExportRun `json:"latest_runs"`
}

type batchExportRun struct {
	ID          string  `json:"id"`
	Status      string  `json:"status"`
	LatestError *string `json:"latest_error"`
	CreatedAt   string  `json:"created_at"`
	FinishedAt  *string `json:"finished_at"`
}

func projectPath(projectID int64, rest string) string {
	return fmt.Sprintf("/api/projects/%d/%s", projectID, rest)
}

func (c *client) listOrganizations(ctx context.Context, pageSize int) ([]organization, error) {
	return list[organization](ctx, c, "/api/organizations/", nil, pageSize)
}

func (c *client) listProjects(ctx context.Context, orgID string, pageSize int) ([]project, error) {
	return list[project](ctx, c, "/api/organizations/"+url.PathEscape(orgID)+"/projects/", nil, pageSize)
}

func (c *client) listEventDefinitions(ctx context.Context, projectID int64, pageSize int) ([]eventDefinition, error) {
	return list[eventDefinition](ctx, c, projectPath(projectID, "event_definitions/"), url.Values{"ordering": {"name"}}, pageSize)
}

func (c *client) getEventDefinition(ctx context.Context, projectID int64, id string) (*eventDefinition, error) {
	var out eventDefinition
	if err := c.do(ctx, http.MethodGet, projectPath(projectID, "event_definitions/"+url.PathEscape(id)+"/"), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) patchEventDefinition(ctx context.Context, projectID int64, id string, body map[string]any) (*eventDefinition, error) {
	var out eventDefinition
	if err := c.do(ctx, http.MethodPatch, projectPath(projectID, "event_definitions/"+url.PathEscape(id)+"/"), nil, body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// listPropertyDefinitions lists one kind of property definition, optionally only those seen on one event. Example values and query usage are never asked for.
func (c *client) listPropertyDefinitions(ctx context.Context, projectID int64, kind, event string, pageSize int) ([]propertyDefinition, error) {
	q := url.Values{"type": {kind}}
	if event != "" {
		names, _ := json.Marshal([]string{event})
		q.Set("event_names", string(names))
		q.Set("filter_by_event_names", "true")
	}
	return list[propertyDefinition](ctx, c, projectPath(projectID, "property_definitions/"), q, pageSize)
}

func (c *client) listInsights(ctx context.Context, projectID int64, pageSize int) ([]insight, error) {
	// basic leaves out results, so no insight is computed and no result is read.
	return list[insight](ctx, c, projectPath(projectID, "insights/"), url.Values{"basic": {"true"}, "saved": {"true"}}, pageSize)
}

// getInsightResult reads an insight with its cached result only: force_cache never starts a calculation.
func (c *client) getInsightResult(ctx context.Context, projectID int64, shortID string) (map[string]json.RawMessage, error) {
	var out map[string]json.RawMessage
	q := url.Values{"refresh": {"force_cache"}}
	if err := c.do(ctx, http.MethodGet, projectPath(projectID, "insights/"+url.PathEscape(shortID)+"/"), q, nil, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (c *client) listDashboards(ctx context.Context, projectID int64, pageSize int) ([]dashboard, error) {
	return list[dashboard](ctx, c, projectPath(projectID, "dashboards/"), nil, pageSize)
}

func (c *client) listCohorts(ctx context.Context, projectID int64, pageSize int) ([]cohort, error) {
	// basic leaves out the cohort's filters, whose values can name people.
	return list[cohort](ctx, c, projectPath(projectID, "cohorts/"), url.Values{"basic": {"true"}}, pageSize)
}

func (c *client) listFeatureFlags(ctx context.Context, projectID int64, pageSize int) ([]featureFlag, error) {
	return list[featureFlag](ctx, c, projectPath(projectID, "feature_flags/"), nil, pageSize)
}

func (c *client) findFeatureFlag(ctx context.Context, projectID int64, key string) (*featureFlag, error) {
	var p page[featureFlag]
	if err := c.do(ctx, http.MethodGet, projectPath(projectID, "feature_flags/"), url.Values{"key": {key}}, nil, &p); err != nil {
		return nil, err
	}
	for i := range p.Results {
		if p.Results[i].Key == key && !p.Results[i].Deleted {
			return &p.Results[i], nil
		}
	}
	return nil, &apiError{Status: http.StatusNotFound, Message: fmt.Sprintf("no feature flag with key %q", key)}
}

func (c *client) setFlagActive(ctx context.Context, projectID, id int64, active bool) (*featureFlag, error) {
	var out featureFlag
	if err := c.do(ctx, http.MethodPatch, projectPath(projectID, fmt.Sprintf("feature_flags/%d/", id)), nil, map[string]any{"active": active}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) listWarehouseTables(ctx context.Context, projectID int64, pageSize int) ([]warehouseTable, error) {
	return list[warehouseTable](ctx, c, projectPath(projectID, "warehouse_tables/"), nil, pageSize)
}

func (c *client) listSavedQueries(ctx context.Context, projectID int64) ([]savedQuery, error) {
	return listPages[savedQuery](ctx, c, projectPath(projectID, "warehouse_saved_queries/"), nil)
}

// savedQueryParents returns the IDs of the tables and views a saved query reads directly.
func (c *client) savedQueryParents(ctx context.Context, projectID int64, id string) ([]string, error) {
	var out struct {
		Ancestors []string `json:"ancestors"`
	}
	if err := c.do(ctx, http.MethodPost, projectPath(projectID, "warehouse_saved_queries/"+url.PathEscape(id)+"/ancestors/"), nil, map[string]any{"level": 1}, &out); err != nil {
		return nil, err
	}
	return out.Ancestors, nil
}

func (c *client) listExternalDataSources(ctx context.Context, projectID int64, pageSize int) ([]externalDataSource, error) {
	return list[externalDataSource](ctx, c, projectPath(projectID, "external_data_sources/"), url.Values{"include_schemas": {"false"}}, pageSize)
}

func (c *client) listBatchExports(ctx context.Context, projectID int64, pageSize int) ([]batchExport, error) {
	return list[batchExport](ctx, c, projectPath(projectID, "batch_exports/"), nil, pageSize)
}
