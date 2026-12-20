package fivetran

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
	"unicode"
)

const (
	// defaultBaseURL is Fivetran's REST API. There is no setting to change it: the API key and secret are only ever sent here.
	defaultBaseURL = "https://api.fivetran.com"
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer Retry-After is reported rather than slept through.
	maxBackoff = 60 * time.Second
	userAgent  = "marmot-plugin-fivetran"
)

// apiError is a failed Fivetran call. Its message is Fivetran's own, never the request, so the credentials cannot end up in it.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	if e.Code != "" {
		return fmt.Sprintf("Fivetran: %d %s %s", e.Status, e.Code, e.Message)
	}
	return fmt.Sprintf("Fivetran: %d %s", e.Status, e.Message)
}

func isNotFound(err error) bool {
	var ae *apiError
	return errors.As(err, &ae) && ae.Status == http.StatusNotFound
}

type client struct {
	baseURL string
	key     string
	secret  string
	http    *http.Client
	sleep   func(context.Context, time.Duration) error
}

func newClient(httpClient *http.Client, baseURL, key, secret string) *client {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	httpClient.Timeout = requestTimeout
	// A redirect would carry the basic auth header to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		baseURL: strings.TrimRight(baseURL, "/"),
		key:     key,
		secret:  secret,
		http:    httpClient,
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

// envelope is the wrapper of every Fivetran response.
type envelope struct {
	Code    string          `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data"`
}

// do sends one request and decodes the envelope's data into out. Reads and 429s are retried; a write that reached Fivetran and failed with a 5xx is not, since it may have been applied.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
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
		req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(payload))
		if err != nil {
			return fmt.Errorf("building request: %w", err)
		}
		req.SetBasicAuth(c.key, c.secret)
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
			if method == http.MethodGet && attempt < maxRetries {
				if err := c.sleep(ctx, backoff(attempt)); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("calling Fivetran: %w", err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("reading Fivetran response: %w", readErr)
		}
		if len(raw) > maxResponseBytes {
			return fmt.Errorf("Fivetran response is larger than %d bytes", maxResponseBytes)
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
				return &apiError{Status: resp.StatusCode, Message: fmt.Sprintf("rate limited; Fivetran asks to wait %s", wait)}
			}
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}

		var env envelope
		_ = json.Unmarshal(raw, &env)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			msg := env.Message
			if msg == "" {
				msg = http.StatusText(resp.StatusCode)
			}
			return &apiError{Status: resp.StatusCode, Code: clean(env.Code), Message: clean(msg)}
		}
		if out == nil {
			return nil
		}
		if len(env.Data) == 0 || string(env.Data) == "null" {
			return fmt.Errorf("Fivetran %s %s returned no data", method, path)
		}
		if err := json.Unmarshal(env.Data, out); err != nil {
			return fmt.Errorf("decoding Fivetran %s %s: %w", method, path, err)
		}
		return nil
	}
}

func backoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * 500 * time.Millisecond
}

// clean bounds a message from Fivetran and strips control characters, so it can go into an error and a log line.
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
	Items      []T    `json:"items"`
	NextCursor string `json:"next_cursor"`
}

// list reads every page of a cursor-paginated endpoint.
func list[T any](ctx context.Context, c *client, path string, pageSize int) ([]T, error) {
	var all []T
	cursor := ""
	seen := map[string]bool{}
	for {
		q := url.Values{"limit": {strconv.Itoa(pageSize)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var p page[T]
		if err := c.do(ctx, http.MethodGet, path, q, nil, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Items...)
		if p.NextCursor == "" {
			return all, nil
		}
		if seen[p.NextCursor] {
			return nil, fmt.Errorf("Fivetran returned the cursor of %s twice", path)
		}
		seen[p.NextCursor] = true
		cursor = p.NextCursor
	}
}

type group struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	CreatedAt string `json:"created_at"`
}

type destination struct {
	ID             string         `json:"id"`
	Service        string         `json:"service"`
	Region         string         `json:"region"`
	GroupID        string         `json:"group_id"`
	TimeZoneOffset string         `json:"time_zone_offset"`
	SetupStatus    string         `json:"setup_status"`
	Config         map[string]any `json:"config"`
}

type statusMessage struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type connectionStatus struct {
	SetupState       string          `json:"setup_state"`
	SchemaStatus     string          `json:"schema_status"`
	SyncState        string          `json:"sync_state"`
	UpdateState      string          `json:"update_state"`
	IsHistoricalSync bool            `json:"is_historical_sync"`
	RescheduledFor   string          `json:"rescheduled_for"`
	Tasks            []statusMessage `json:"tasks"`
	Warnings         []statusMessage `json:"warnings"`
}

type connection struct {
	ID             string           `json:"id"`
	Service        string           `json:"service"`
	Schema         string           `json:"schema"`
	Paused         bool             `json:"paused"`
	GroupID        string           `json:"group_id"`
	Status         connectionStatus `json:"status"`
	CreatedAt      string           `json:"created_at"`
	SucceededAt    string           `json:"succeeded_at"`
	FailedAt       string           `json:"failed_at"`
	SyncFrequency  int              `json:"sync_frequency"`
	ScheduleType   string           `json:"schedule_type"`
	DailySyncTime  string           `json:"daily_sync_time"`
	ServiceVersion int              `json:"service_version"`
	Config         map[string]any   `json:"config"`
}

type columnConfig struct {
	NameInDestination string `json:"name_in_destination"`
	Enabled           bool   `json:"enabled"`
	Hashed            bool   `json:"hashed"`
	IsPrimaryKey      bool   `json:"is_primary_key"`
	TargetDataType    string `json:"target_data_type"`
}

type tableConfig struct {
	NameInDestination     string                  `json:"name_in_destination"`
	Enabled               bool                    `json:"enabled"`
	SyncMode              string                  `json:"sync_mode"`
	Columns               map[string]columnConfig `json:"columns"`
	SupportsColumnsConfig bool                    `json:"supports_columns_config"`
}

type schemaConfig struct {
	NameInDestination string                 `json:"name_in_destination"`
	Enabled           bool                   `json:"enabled"`
	Tables            map[string]tableConfig `json:"tables"`
}

type schemasResponse struct {
	SchemaChangeHandling string                  `json:"schema_change_handling"`
	Schemas              map[string]schemaConfig `json:"schemas"`
}

type columnsResponse struct {
	Columns map[string]columnConfig `json:"columns"`
}

type syncRun struct {
	SyncID string `json:"sync_id"`
	Start  string `json:"start"`
	End    string `json:"end"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

func connectionPath(id string) string {
	return "/v1/connections/" + url.PathEscape(id)
}

func (c *client) listGroups(ctx context.Context, pageSize int) ([]group, error) {
	return list[group](ctx, c, "/v1/groups", pageSize)
}

func (c *client) getDestination(ctx context.Context, id string) (*destination, error) {
	var d destination
	if err := c.do(ctx, http.MethodGet, "/v1/destinations/"+url.PathEscape(id), nil, nil, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

func (c *client) listConnections(ctx context.Context, groupID string, pageSize int) ([]connection, error) {
	return list[connection](ctx, c, "/v1/groups/"+url.PathEscape(groupID)+"/connections", pageSize)
}

func (c *client) getConnection(ctx context.Context, id string) (*connection, error) {
	var conn connection
	if err := c.do(ctx, http.MethodGet, connectionPath(id), nil, nil, &conn); err != nil {
		return nil, err
	}
	return &conn, nil
}

func (c *client) getSchemas(ctx context.Context, id string) (*schemasResponse, error) {
	var s schemasResponse
	if err := c.do(ctx, http.MethodGet, connectionPath(id)+"/schemas", nil, nil, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

func (c *client) getColumns(ctx context.Context, id, schema, table string) (map[string]columnConfig, error) {
	var r columnsResponse
	path := connectionPath(id) + "/schemas/" + url.PathEscape(schema) + "/tables/" + url.PathEscape(table) + "/columns"
	if err := c.do(ctx, http.MethodGet, path, nil, nil, &r); err != nil {
		return nil, err
	}
	return r.Columns, nil
}

func (c *client) syncHistory(ctx context.Context, id string, limit int) ([]syncRun, error) {
	var p page[syncRun]
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if err := c.do(ctx, http.MethodGet, connectionPath(id)+"/sync-history", q, nil, &p); err != nil {
		return nil, err
	}
	return p.Items, nil
}

func (c *client) triggerSync(ctx context.Context, id string) (string, error) {
	var r struct {
		Result string `json:"result"`
	}
	// force is false: a sync already running is left alone rather than restarted.
	if err := c.do(ctx, http.MethodPost, connectionPath(id)+"/sync", nil, map[string]any{"force": false}, &r); err != nil {
		return "", err
	}
	return r.Result, nil
}

func (c *client) setPaused(ctx context.Context, id string, paused bool) (*connection, error) {
	var conn connection
	if err := c.do(ctx, http.MethodPatch, connectionPath(id), nil, map[string]any{"paused": paused}, &conn); err != nil {
		return nil, err
	}
	return &conn, nil
}

func (c *client) resyncTable(ctx context.Context, id, schema, table string) error {
	return c.do(ctx, http.MethodPost, connectionPath(id)+"/schemas/tables/resync", nil, map[string][]string{schema: {table}}, nil)
}
