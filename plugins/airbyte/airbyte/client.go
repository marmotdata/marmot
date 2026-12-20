package airbyte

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
	"sync"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The types below hold only the fields of the Airbyte public API (api.yaml in airbytehq/airbyte-platform, airbyte-api/server-api/src/main/openapi) that the plugin reads.

type workspace struct {
	WorkspaceID   string `json:"workspaceId"`
	Name          string `json:"name"`
	DataResidency string `json:"dataResidency"`
}

// connector is a source or a destination: the API gives both the same shape under different names.
type connector struct {
	ID            string         `json:"-"`
	Type          string         `json:"-"`
	Name          string         `json:"name"`
	DefinitionID  string         `json:"definitionId"`
	WorkspaceID   string         `json:"workspaceId"`
	Configuration map[string]any `json:"configuration"`
	CreatedAt     int64          `json:"createdAt"`
}

type sourceResponse struct {
	connector
	SourceID   string `json:"sourceId"`
	SourceType string `json:"sourceType"`
}

type destinationResponse struct {
	connector
	DestinationID   string `json:"destinationId"`
	DestinationType string `json:"destinationType"`
}

type connection struct {
	ConnectionID                     string        `json:"connectionId"`
	Name                             string        `json:"name"`
	SourceID                         string        `json:"sourceId"`
	DestinationID                    string        `json:"destinationId"`
	WorkspaceID                      string        `json:"workspaceId"`
	Status                           string        `json:"status"`
	Schedule                         schedule      `json:"schedule"`
	NonBreakingSchemaUpdatesBehavior string        `json:"nonBreakingSchemaUpdatesBehavior"`
	NamespaceDefinition              string        `json:"namespaceDefinition"`
	NamespaceFormat                  string        `json:"namespaceFormat"`
	Prefix                           string        `json:"prefix"`
	Configurations                   configuration `json:"configurations"`
	CreatedAt                        int64         `json:"createdAt"`
	Tags                             []tag         `json:"tags"`
}

type schedule struct {
	ScheduleType   string `json:"scheduleType"`
	CronExpression string `json:"cronExpression"`
	BasicTiming    string `json:"basicTiming"`
}

type tag struct {
	Name string `json:"name"`
}

type configuration struct {
	Streams []stream `json:"streams"`
}

type stream struct {
	Name           string          `json:"name"`
	Namespace      string          `json:"namespace"`
	SyncMode       string          `json:"syncMode"`
	CursorField    []string        `json:"cursorField"`
	PrimaryKey     [][]string      `json:"primaryKey"`
	SelectedFields []selectedField `json:"selectedFields"`
	Mappers        []mapper        `json:"mappers"`
}

type selectedField struct {
	FieldPath []string `json:"fieldPath"`
}

type mapper struct {
	Type                string         `json:"type"`
	MapperConfiguration map[string]any `json:"mapperConfiguration"`
}

type job struct {
	JobID         int64  `json:"jobId"`
	Status        string `json:"status"`
	JobType       string `json:"jobType"`
	StartTime     string `json:"startTime"`
	ConnectionID  string `json:"connectionId"`
	LastUpdatedAt string `json:"lastUpdatedAt,omitempty"`
	Duration      string `json:"duration,omitempty"`
	BytesSynced   int64  `json:"bytesSynced,omitempty"`
	RowsSynced    int64  `json:"rowsSynced,omitempty"`
}

// apiError is a response the API answered with an error status. It carries the method, path and status, never the request's credentials.
type apiError struct {
	Method string
	Path   string
	Status int
	Detail string
}

func (e *apiError) Error() string {
	msg := fmt.Sprintf("%s %s: HTTP %d", e.Method, e.Path, e.Status)
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg
}

func statusOf(err error) int {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return apiErr.Status
	}
	return 0
}

const (
	// maxResponseBytes bounds one response body.
	maxResponseBytes = 32 << 20
	// maxDetailBytes bounds the part of an error body quoted in an error.
	maxDetailBytes = 300
	// tokenLeeway renews an application token this long before it expires.
	tokenLeeway = 30 * time.Second
	maxAttempts = 3
)

// client calls the Airbyte public API.
type client struct {
	base      string
	http      *http.Client
	userAgent string
	pageSize  int

	clientID     string
	clientSecret string
	staticToken  string

	mu      sync.Mutex
	token   string
	expires time.Time

	// sleep waits between retries; tests replace it.
	sleep func(ctx context.Context, d time.Duration) error
}

func newClient(ctx context.Context, config *Config, userAgent string) *client {
	return &client{
		base:         config.APIURL,
		http:         pluginsdk.HTTPClient(ctx),
		userAgent:    userAgent,
		pageSize:     config.PageSize,
		clientID:     config.ClientID,
		clientSecret: config.ClientSecret,
		staticToken:  config.APIToken,
		sleep:        sleepContext,
	}
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// accessToken returns the bearer token to send: the configured token, or an application token, fetched again shortly before it expires or when forced.
func (c *client) accessToken(ctx context.Context, force bool) (string, error) {
	if c.staticToken != "" {
		return c.staticToken, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !force && c.token != "" && time.Now().Before(c.expires.Add(-tokenLeeway)) {
		return c.token, nil
	}
	body, err := json.Marshal(map[string]string{
		"client_id":     c.clientID,
		"client_secret": c.clientSecret,
		"grant-type":    "client_credentials",
	})
	if err != nil {
		return "", err
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := c.send(ctx, http.MethodPost, "/applications/token", nil, body, "", &out); err != nil {
		return "", fmt.Errorf("signing in with the client ID and secret: %w", err)
	}
	if out.AccessToken == "" {
		return "", fmt.Errorf("signing in with the client ID and secret: the API returned no access token")
	}
	c.token = out.AccessToken
	c.expires = time.Now().Add(time.Duration(out.ExpiresIn) * time.Second)
	return c.token, nil
}

// do sends an authenticated request and decodes a JSON answer into out. A 401 on an application token fetches a new one and tries once more.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return err
		}
	}
	token, err := c.accessToken(ctx, false)
	if err != nil {
		return err
	}
	err = c.send(ctx, method, path, query, raw, token, out)
	if statusOf(err) == http.StatusUnauthorized && c.staticToken == "" {
		if token, err = c.accessToken(ctx, true); err != nil {
			return err
		}
		err = c.send(ctx, method, path, query, raw, token, out)
	}
	return err
}

// send makes one request, retrying a rate limit or an unavailable server a few times. Only idempotent requests are retried on a server error, so a sync is never started twice.
func (c *client) send(ctx context.Context, method, path string, query url.Values, body []byte, token string, out any) error {
	target := c.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, target, reader)
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.userAgent)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("%s %s: %w", method, path, err)
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		_ = resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("%s %s: reading the response: %w", method, path, readErr)
		}
		if len(data) > maxResponseBytes {
			return fmt.Errorf("%s %s: response is larger than %d bytes", method, path, maxResponseBytes)
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if out == nil || len(bytes.TrimSpace(data)) == 0 {
				return nil
			}
			if err := json.Unmarshal(data, out); err != nil {
				return fmt.Errorf("%s %s: decoding the response: %w", method, path, err)
			}
			return nil
		}
		lastErr = &apiError{Method: method, Path: path, Status: resp.StatusCode, Detail: detail(data)}
		if !retryable(method, resp.StatusCode) || attempt == maxAttempts {
			return lastErr
		}
		if err := c.sleep(ctx, retryDelay(resp.Header.Get("Retry-After"), attempt)); err != nil {
			return err
		}
	}
	return lastErr
}

func retryable(method string, status int) bool {
	if status == http.StatusTooManyRequests {
		return true
	}
	if method != http.MethodGet {
		return false
	}
	return status == http.StatusBadGateway || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

func retryDelay(retryAfter string, attempt int) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(retryAfter)); err == nil && secs >= 0 && secs <= 60 {
		return time.Duration(secs) * time.Second
	}
	return time.Duration(attempt) * time.Second
}

// detail quotes the title and detail of an RFC 7807 problem, or the start of any other body.
func detail(body []byte) string {
	var problem struct {
		Title  string `json:"title"`
		Detail string `json:"detail"`
	}
	text := ""
	if json.Unmarshal(body, &problem) == nil && (problem.Title != "" || problem.Detail != "") {
		text = strings.TrimSpace(strings.Join([]string{problem.Title, problem.Detail}, ": "))
		text = strings.Trim(text, ": ")
	} else {
		text = strings.TrimSpace(string(body))
	}
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > maxDetailBytes {
		text = text[:maxDetailBytes]
	}
	return text
}

// page is the envelope of every list the API returns.
type page[T any] struct {
	Data []T `json:"data"`
}

// listAll reads every page of a list by offset. A page shorter than the limit is the last one.
func listAll[T any](ctx context.Context, c *client, path string, query url.Values) ([]T, error) {
	var all []T
	for offset := 0; ; offset += c.pageSize {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("limit", strconv.Itoa(c.pageSize))
		q.Set("offset", strconv.Itoa(offset))
		var p page[T]
		if err := c.do(ctx, http.MethodGet, path, q, nil, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Data...)
		if len(p.Data) < c.pageSize {
			return all, nil
		}
	}
}

func workspaceQuery(ids []string) url.Values {
	q := url.Values{}
	for _, id := range ids {
		q.Add("workspaceIds", id)
	}
	return q
}

func (c *client) listWorkspaces(ctx context.Context, ids []string) ([]workspace, error) {
	return listAll[workspace](ctx, c, "/workspaces", workspaceQuery(ids))
}

func (c *client) listSources(ctx context.Context, ids []string) ([]connector, error) {
	list, err := listAll[sourceResponse](ctx, c, "/sources", workspaceQuery(ids))
	if err != nil {
		return nil, err
	}
	out := make([]connector, 0, len(list))
	for _, s := range list {
		conn := s.connector
		conn.ID, conn.Type = s.SourceID, s.SourceType
		out = append(out, conn)
	}
	return out, nil
}

func (c *client) listDestinations(ctx context.Context, ids []string) ([]connector, error) {
	list, err := listAll[destinationResponse](ctx, c, "/destinations", workspaceQuery(ids))
	if err != nil {
		return nil, err
	}
	out := make([]connector, 0, len(list))
	for _, d := range list {
		conn := d.connector
		conn.ID, conn.Type = d.DestinationID, d.DestinationType
		out = append(out, conn)
	}
	return out, nil
}

func (c *client) listConnections(ctx context.Context, ids []string) ([]connection, error) {
	return listAll[connection](ctx, c, "/connections", workspaceQuery(ids))
}

func (c *client) getConnection(ctx context.Context, id string) (*connection, error) {
	var out connection
	if err := c.do(ctx, http.MethodGet, "/connections/"+url.PathEscape(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) setConnectionStatus(ctx context.Context, id, status string) (*connection, error) {
	var out connection
	if err := c.do(ctx, http.MethodPatch, "/connections/"+url.PathEscape(id), nil, map[string]string{"status": status}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) getJob(ctx context.Context, id int64) (*job, error) {
	var out job
	if err := c.do(ctx, http.MethodGet, "/jobs/"+strconv.FormatInt(id, 10), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) cancelJob(ctx context.Context, id int64) (*job, error) {
	var out job
	if err := c.do(ctx, http.MethodDelete, "/jobs/"+strconv.FormatInt(id, 10), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *client) createJob(ctx context.Context, connectionID, jobType string) (*job, error) {
	var out job
	if err := c.do(ctx, http.MethodPost, "/jobs", nil, map[string]string{"connectionId": connectionID, "jobType": jobType}, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// jobFilter narrows a job list.
type jobFilter struct {
	ConnectionID   string
	WorkspaceIDs   []string
	Status         string
	JobType        string
	UpdatedAtStart time.Time
	OrderBy        string
	Limit          int
	Offset         int
}

// listJobs reads one page of jobs.
func (c *client) listJobs(ctx context.Context, f jobFilter) ([]job, error) {
	q := workspaceQuery(f.WorkspaceIDs)
	if f.ConnectionID != "" {
		q.Set("connectionId", f.ConnectionID)
	}
	if f.Status != "" {
		q.Set("status", f.Status)
	}
	if f.JobType != "" {
		q.Set("jobType", f.JobType)
	}
	if !f.UpdatedAtStart.IsZero() {
		q.Set("updatedAtStart", f.UpdatedAtStart.UTC().Format(time.RFC3339))
	}
	if f.OrderBy != "" {
		q.Set("orderBy", f.OrderBy)
	}
	q.Set("limit", strconv.Itoa(f.Limit))
	q.Set("offset", strconv.Itoa(f.Offset))
	var p page[job]
	if err := c.do(ctx, http.MethodGet, "/jobs", q, nil, &p); err != nil {
		return nil, err
	}
	return p.Data, nil
}
