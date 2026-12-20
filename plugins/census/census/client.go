package census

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
	// usBaseURL and euBaseURL are Census's management API for organisations in each region. There is no setting for any other address: the token is only ever sent to one of these.
	usBaseURL = "https://app.getcensus.com/api/v2"
	euBaseURL = "https://app-eu.getcensus.com/api/v2"
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer Retry-After is reported rather than slept through.
	maxBackoff = 60 * time.Second
	// maxPages bounds one list, so a server that always names a next page cannot loop the plugin forever.
	maxPages = 10000
	// maxPerPage is the largest page Census serves.
	maxPerPage = 100
	userAgent  = "marmot-plugin-census"
)

// apiError is a failed Census call. Its message is Census's own, never the request, so the token cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Census: %d %s", e.Status, e.Message)
}

func statusOf(err error) int {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.Status
	}
	return 0
}

type client struct {
	baseURL string
	token   string
	http    *http.Client
	sleep   func(context.Context, time.Duration) error
}

func newClient(httpClient *http.Client, baseURL, token string) *client {
	if baseURL == "" {
		baseURL = usBaseURL
	}
	httpClient.Timeout = requestTimeout
	// A redirect would carry the bearer token to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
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

// errorBody is the shape of Census's error responses, where status is the HTTP code or a word.
type errorBody struct {
	Message string `json:"message"`
	Error   string `json:"error"`
}

// do sends one request and decodes the body into out. Reads and 429s are retried; a write that reached Census and failed with a 5xx is not, since it may have been applied.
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
			if method == http.MethodGet && attempt < maxRetries {
				if err := c.sleep(ctx, backoff(attempt)); err != nil {
					return err
				}
				continue
			}
			return fmt.Errorf("calling Census: %w", err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("reading Census response: %w", readErr)
		}
		if len(raw) > maxResponseBytes {
			return fmt.Errorf("Census response is larger than %d bytes", maxResponseBytes)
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
				return &apiError{Status: resp.StatusCode, Message: fmt.Sprintf("rate limited; Census asks to wait %s", wait)}
			}
			if err := c.sleep(ctx, wait); err != nil {
				return err
			}
			continue
		}

		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			var eb errorBody
			_ = json.Unmarshal(raw, &eb)
			msg := eb.Message
			if msg == "" {
				msg = eb.Error
			}
			if msg == "" {
				msg = http.StatusText(resp.StatusCode)
			}
			return &apiError{Status: resp.StatusCode, Message: clean(msg)}
		}
		if out == nil {
			return nil
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decoding Census %s %s: %w", method, path, err)
		}
		return nil
	}
}

func backoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * 500 * time.Millisecond
}

// clean bounds a message from Census and strips control characters, so it can go into an error and a log line.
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

// pagination is the paging block of a Census list response.
type pagination struct {
	Page     int  `json:"page"`
	NextPage *int `json:"next_page"`
	LastPage int  `json:"last_page"`
}

// envelope is every Census response: a status word, the data and, for lists, the paging block.
type envelope[T any] struct {
	Status     string      `json:"status"`
	Data       T           `json:"data"`
	Pagination *pagination `json:"pagination"`
}

// list reads every page of a paginated endpoint, oldest first so pages neither skip nor repeat objects created while it reads.
func list[T any](ctx context.Context, c *client, path string, perPage int) ([]T, error) {
	var all []T
	for page, n := 1, 0; ; n++ {
		if n >= maxPages {
			return nil, fmt.Errorf("Census %s has more than %d pages", path, maxPages)
		}
		q := url.Values{"page": {strconv.Itoa(page)}, "per_page": {strconv.Itoa(perPage)}, "order": {"asc"}}
		var p envelope[[]T]
		if err := c.do(ctx, http.MethodGet, path, q, nil, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Data...)
		if len(p.Data) == 0 || p.Pagination == nil || p.Pagination.NextPage == nil || *p.Pagination.NextPage <= page {
			return all, nil
		}
		page = *p.Pagination.NextPage
	}
}

type source struct {
	ID                int64          `json:"id"`
	Name              string         `json:"name"`
	Type              string         `json:"type"`
	CreatedAt         string         `json:"created_at"`
	ConnectionDetails map[string]any `json:"connection_details"`
}

type column struct {
	Name     string `json:"name"`
	DataType string `json:"data_type"`
	Type     string `json:"type"`
}

func (c column) dataType() string {
	if c.DataType != "" {
		return c.DataType
	}
	return c.Type
}

type dataset struct {
	ID                 int64    `json:"id"`
	Name               string   `json:"name"`
	Type               string   `json:"type"`
	ResourceIdentifier string   `json:"resource_identifier"`
	Description        *string  `json:"description"`
	CreatedAt          string   `json:"created_at"`
	Columns            []column `json:"columns"`
	Query              string   `json:"query"`
	SourceID           int64    `json:"source_id"`
}

type cohort struct {
	ID                 int64  `json:"id"`
	Name               string `json:"name"`
	ResourceIdentifier string `json:"resource_identifier"`
}

type segment struct {
	ID                 int64    `json:"id"`
	Name               string   `json:"name"`
	ModelID            *int64   `json:"model_id"`
	DatasetID          *int64   `json:"dataset_id"`
	Query              string   `json:"query"`
	CreatedAt          string   `json:"created_at"`
	ResourceIdentifier string   `json:"resource_identifier"`
	Cohorts            []cohort `json:"cohorts"`
}

type activation struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	GroupID string `json:"group_id"`
	Source  *struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"source"`
	Destination *struct {
		ID        int64  `json:"id"`
		Type      string `json:"type"`
		CreatedAt string `json:"created_at"`
	} `json:"destination"`
}

// mappingFrom is where a mapped value comes from: a column, a constant or a Liquid template.
type mappingFrom struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type mapping struct {
	From                mappingFrom `json:"from"`
	To                  string      `json:"to"`
	IsPrimaryIdentifier bool        `json:"is_primary_identifier"`
}

type schedule struct {
	Frequency      string `json:"frequency"`
	Day            string `json:"day"`
	Hour           *int   `json:"hour"`
	Minute         *int   `json:"minute"`
	CronExpression string `json:"cron_expression"`
}

// syncTriggers is what starts a triggered sync: a schedule, an upstream dbt Cloud or Fivetran job, or another sync finishing.
type syncTriggers struct {
	Schedule *schedule `json:"schedule"`
	DbtCloud *struct {
		ProjectID string `json:"project_id"`
		JobID     string `json:"job_id"`
	} `json:"dbt_cloud"`
	Fivetran *struct {
		JobID   string `json:"job_id"`
		JobName string `json:"job_name"`
	} `json:"fivetran"`
	SyncSequence *struct {
		SyncID int64 `json:"sync_id"`
	} `json:"sync_sequence"`
}

type syncMode struct {
	Type     string        `json:"type"`
	Triggers *syncTriggers `json:"triggers"`
}

type sync struct {
	ID               int64  `json:"id"`
	Label            string `json:"label"`
	Status           string `json:"status"`
	CreatedAt        string `json:"created_at"`
	ActivationID     string `json:"activation_id"`
	Operation        string `json:"operation"`
	Paused           bool   `json:"paused"`
	SourceAttributes struct {
		Object map[string]any `json:"object"`
	} `json:"source_attributes"`
	DestinationAttributes struct {
		Object string `json:"object"`
	} `json:"destination_attributes"`
	Mappings []mapping `json:"mappings"`
	Mode     *syncMode `json:"mode"`
}

type syncRun struct {
	ID                     int64   `json:"id"`
	SyncID                 int64   `json:"sync_id"`
	CreatedAt              string  `json:"created_at"`
	CompletedAt            *string `json:"completed_at"`
	ScheduledExecutionTime *string `json:"scheduled_execution_time"`
	Status                 string  `json:"status"`
	ErrorCode              *string `json:"error_code"`
	ErrorMessage           *string `json:"error_message"`
	ErrorDetail            *string `json:"error_detail"`
	SourceRecordCount      *int64  `json:"source_record_count"`
	SourceRecordUpdates    *int64  `json:"source_record_updates"`
	SourceRecordDeletes    *int64  `json:"source_record_deletes"`
	RecordsInvalid         *int64  `json:"records_invalid"`
	RecordsProcessed       *int64  `json:"records_processed"`
	RecordsUpdated         *int64  `json:"records_updated"`
	RecordsFailed          *int64  `json:"records_failed"`
	FullSync               bool    `json:"full_sync"`
	Canceled               bool    `json:"canceled"`
	CurrentStep            string  `json:"current_step"`
	SyncTriggerReason      *struct {
		UITag string `json:"ui_tag"`
	} `json:"sync_trigger_reason"`
}

// errorText is a run's error code and message, or "" when it has none.
func (r *syncRun) errorText() string {
	var parts []string
	for _, p := range []*string{r.ErrorCode, r.ErrorMessage} {
		if p != nil && strings.TrimSpace(*p) != "" {
			parts = append(parts, strings.TrimSpace(*p))
		}
	}
	return clean(strings.Join(parts, ": "))
}

func syncPath(id int64) string {
	return "/syncs/" + strconv.FormatInt(id, 10)
}

func (c *client) listSources(ctx context.Context, perPage int) ([]source, error) {
	return list[source](ctx, c, "/sources", perPage)
}

func (c *client) listDatasets(ctx context.Context, perPage int) ([]dataset, error) {
	return list[dataset](ctx, c, "/datasets", perPage)
}

func (c *client) listSegments(ctx context.Context, sourceID int64, perPage int) ([]segment, error) {
	return list[segment](ctx, c, "/sources/"+strconv.FormatInt(sourceID, 10)+"/filter_segments", perPage)
}

func (c *client) listActivations(ctx context.Context, perPage int) ([]activation, error) {
	return list[activation](ctx, c, "/activations", perPage)
}

func (c *client) listSyncs(ctx context.Context, perPage int) ([]sync, error) {
	return list[sync](ctx, c, "/syncs", perPage)
}

func (c *client) getSync(ctx context.Context, id int64) (*sync, error) {
	var out envelope[sync]
	if err := c.do(ctx, http.MethodGet, syncPath(id), nil, nil, &out); err != nil {
		return nil, err
	}
	return &out.Data, nil
}

// latestRuns reads a sync's newest runs, newest first, at most n of them.
func (c *client) latestRuns(ctx context.Context, id int64, n int) ([]syncRun, error) {
	q := url.Values{"page": {"1"}, "per_page": {strconv.Itoa(n)}, "order": {"desc"}}
	var out envelope[[]syncRun]
	if err := c.do(ctx, http.MethodGet, syncPath(id)+"/sync_runs", q, nil, &out); err != nil {
		return nil, err
	}
	runs := out.Data
	if len(runs) > n {
		runs = runs[:n]
	}
	return runs, nil
}

// getRun reads one run, or nil when it does not exist or belongs to another sync.
func (c *client) getRun(ctx context.Context, syncID, runID int64) (*syncRun, error) {
	var out envelope[syncRun]
	if err := c.do(ctx, http.MethodGet, "/sync_runs/"+strconv.FormatInt(runID, 10), nil, nil, &out); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, nil
		}
		return nil, err
	}
	if out.Data.SyncID != syncID {
		return nil, nil
	}
	return &out.Data, nil
}

func (c *client) triggerRun(ctx context.Context, id int64, fullSync bool) (int64, error) {
	var q url.Values
	if fullSync {
		q = url.Values{"force_full_sync": {"true"}}
	}
	var out envelope[struct {
		SyncRunID int64 `json:"sync_run_id"`
	}]
	if err := c.do(ctx, http.MethodPost, syncPath(id)+"/trigger", q, nil, &out); err != nil {
		return 0, err
	}
	return out.Data.SyncRunID, nil
}

func (c *client) setPaused(ctx context.Context, id int64, paused bool) (*sync, error) {
	var out envelope[sync]
	if err := c.do(ctx, http.MethodPatch, syncPath(id), nil, map[string]any{"paused": paused}, &out); err != nil {
		return nil, err
	}
	return &out.Data, nil
}
