package hightouch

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
	// defaultBaseURL is Hightouch's REST API. There is no setting to change it: the API key is only ever sent here.
	defaultBaseURL = "https://api.hightouch.com/api/v1"
	// maxResponseBytes bounds any one response body.
	maxResponseBytes = 32 << 20
	maxErrorMessage  = 300
	requestTimeout   = 60 * time.Second
	maxRetries       = 4
	// maxBackoff bounds one wait; a longer Retry-After is reported rather than slept through.
	maxBackoff = 60 * time.Second
	// maxPages bounds one list, so a server that always says hasMore cannot loop the plugin forever.
	maxPages  = 10000
	userAgent = "marmot-plugin-hightouch"
)

// apiError is a failed Hightouch call. Its message is Hightouch's own, never the request, so the API key cannot end up in it.
type apiError struct {
	Status  int
	Message string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("Hightouch: %d %s", e.Status, e.Message)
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
	key     string
	http    *http.Client
	sleep   func(context.Context, time.Duration) error
}

func newClient(httpClient *http.Client, baseURL, key string) *client {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	httpClient.Timeout = requestTimeout
	// A redirect would carry the bearer token to wherever it points.
	httpClient.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client{
		baseURL: strings.TrimRight(baseURL, "/"),
		key:     key,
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

// errorBody is the shape of Hightouch's error responses.
type errorBody struct {
	Message string `json:"message"`
	Details any    `json:"details"`
}

// do sends one request and decodes the body into out. Reads and 429s are retried; a write that reached Hightouch and failed with a 5xx is not, since it may have been applied.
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
		req.Header.Set("Authorization", "Bearer "+c.key)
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
			return fmt.Errorf("calling Hightouch: %w", err)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
		resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("reading Hightouch response: %w", readErr)
		}
		if len(raw) > maxResponseBytes {
			return fmt.Errorf("Hightouch response is larger than %d bytes", maxResponseBytes)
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
				return &apiError{Status: resp.StatusCode, Message: fmt.Sprintf("rate limited; Hightouch asks to wait %s", wait)}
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
			if d, ok := eb.Details.(string); ok && d != "" {
				msg += ": " + d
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
			return fmt.Errorf("decoding Hightouch %s %s: %w", method, path, err)
		}
		return nil
	}
}

func backoff(attempt int) time.Duration {
	return time.Duration(1<<attempt) * 500 * time.Millisecond
}

// clean bounds a message from Hightouch and strips control characters, so it can go into an error and a log line.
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

// page is a list response. Hightouch documents hasMore on most lists but not on every one, so a missing hasMore falls back to whether the page was full.
type page[T any] struct {
	Data    []T   `json:"data"`
	HasMore *bool `json:"hasMore"`
}

// list reads every page of an offset-paginated endpoint, ordered by id so pages neither skip nor repeat objects.
func list[T any](ctx context.Context, c *client, path string, extra url.Values, pageSize int) ([]T, error) {
	var all []T
	for offset, n := 0, 0; ; n++ {
		if n >= maxPages {
			return nil, fmt.Errorf("Hightouch %s has more than %d pages", path, maxPages)
		}
		q := url.Values{"limit": {strconv.Itoa(pageSize)}, "offset": {strconv.Itoa(offset)}, "orderBy": {"id"}}
		for k, v := range extra {
			q[k] = v
		}
		var p page[T]
		if err := c.do(ctx, http.MethodGet, path, q, nil, &p); err != nil {
			return nil, err
		}
		all = append(all, p.Data...)
		more := len(p.Data) == pageSize
		if p.HasMore != nil {
			more = *p.HasMore
		}
		if !more || len(p.Data) == 0 {
			return all, nil
		}
		offset += len(p.Data)
	}
}

type source struct {
	ID            int64          `json:"id"`
	Name          string         `json:"name"`
	Slug          string         `json:"slug"`
	Type          string         `json:"type"`
	CreatedAt     string         `json:"createdAt"`
	Configuration map[string]any `json:"configuration"`
}

type dbtRef struct {
	DbtUniqueID string `json:"dbtUniqueId"`
	Database    string `json:"database"`
	Schema      string `json:"schema"`
	Name        string `json:"name"`
}

type model struct {
	ID          int64             `json:"id"`
	Name        string            `json:"name"`
	Slug        string            `json:"slug"`
	Description *string           `json:"description"`
	PrimaryKey  string            `json:"primaryKey"`
	CreatedAt   string            `json:"createdAt"`
	SourceID    int64             `json:"sourceId"`
	QueryType   string            `json:"queryType"`
	Tags        map[string]string `json:"tags"`
	IsSchema    bool              `json:"isSchema"`
	Raw         *struct {
		SQL string `json:"sql"`
	} `json:"raw"`
	Table *struct {
		Name string `json:"name"`
	} `json:"table"`
	Dbt      *dbtRef `json:"dbt"`
	DbtCloud *dbtRef `json:"dbt_cloud"`
}

type destination struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	Type      string `json:"type"`
	CreatedAt string `json:"createdAt"`
}

type schedule struct {
	Type     string         `json:"type"`
	Schedule map[string]any `json:"schedule"`
}

type sync struct {
	ID            int64             `json:"id"`
	Slug          string            `json:"slug"`
	CreatedAt     string            `json:"createdAt"`
	DestinationID int64             `json:"destinationId"`
	ModelID       int64             `json:"modelId"`
	Configuration map[string]any    `json:"configuration"`
	Schedule      *schedule         `json:"schedule"`
	Status        string            `json:"status"`
	Disabled      bool              `json:"disabled"`
	LastRunAt     *string           `json:"lastRunAt"`
	PrimaryKey    string            `json:"primaryKey"`
	Tags          map[string]string `json:"tags"`
}

func (s *sync) lastRun() string {
	if s.LastRunAt == nil {
		return ""
	}
	return *s.LastRunAt
}

type rowCounts struct {
	Added   float64 `json:"addedCount"`
	Changed float64 `json:"changedCount"`
	Removed float64 `json:"removedCount"`
}

type syncRun struct {
	ID              int64     `json:"id"`
	CreatedAt       string    `json:"createdAt"`
	StartedAt       string    `json:"startedAt"`
	FinishedAt      string    `json:"finishedAt"`
	QuerySize       float64   `json:"querySize"`
	Status          string    `json:"status"`
	CompletionRatio float64   `json:"completionRatio"`
	PlannedRows     rowCounts `json:"plannedRows"`
	SuccessfulRows  rowCounts `json:"successfulRows"`
	FailedRows      rowCounts `json:"failedRows"`
	Error           *string   `json:"error"`
}

func syncPath(id int64) string {
	return "/syncs/" + strconv.FormatInt(id, 10)
}

func (c *client) listSources(ctx context.Context, pageSize int) ([]source, error) {
	return list[source](ctx, c, "/sources", nil, pageSize)
}

func (c *client) listModels(ctx context.Context, pageSize int) ([]model, error) {
	return list[model](ctx, c, "/models", nil, pageSize)
}

func (c *client) listDestinations(ctx context.Context, pageSize int) ([]destination, error) {
	return list[destination](ctx, c, "/destinations", nil, pageSize)
}

func (c *client) listSyncs(ctx context.Context, pageSize int) ([]sync, error) {
	return list[sync](ctx, c, "/syncs", nil, pageSize)
}

func (c *client) getSync(ctx context.Context, id int64) (*sync, error) {
	var s sync
	if err := c.do(ctx, http.MethodGet, syncPath(id), nil, nil, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// runsQuery reads one page of a sync's runs.
func (c *client) runsQuery(ctx context.Context, id int64, q url.Values) ([]syncRun, *bool, error) {
	var p page[syncRun]
	if err := c.do(ctx, http.MethodGet, syncPath(id)+"/runs", q, nil, &p); err != nil {
		return nil, nil, err
	}
	return p.Data, p.HasMore, nil
}

// getRun reads one run of a sync, or nil when the sync has no such run.
func (c *client) getRun(ctx context.Context, syncID, runID int64) (*syncRun, error) {
	runs, _, err := c.runsQuery(ctx, syncID, url.Values{"runId": {strconv.FormatInt(runID, 10)}})
	if err != nil {
		return nil, err
	}
	for i := range runs {
		if runs[i].ID == runID {
			return &runs[i], nil
		}
	}
	return nil, nil
}

// recentRuns reads the runs of a sync started in the last window, up to maxRuns of them, newest first. Hightouch documents the orderBy fields but not their direction, so the plugin sorts itself.
func (c *client) recentRuns(ctx context.Context, id int64, window time.Duration, maxRuns int) (runs []syncRun, truncated bool, err error) {
	const runPage = 100
	minutes := strconv.Itoa(int(window / time.Minute))
	for offset := 0; ; {
		q := url.Values{"within": {minutes}, "limit": {strconv.Itoa(runPage)}, "offset": {strconv.Itoa(offset)}, "orderBy": {"id"}}
		got, hasMore, err := c.runsQuery(ctx, id, q)
		if err != nil {
			return nil, false, err
		}
		runs = append(runs, got...)
		more := len(got) == runPage
		if hasMore != nil {
			more = *hasMore
		}
		if !more || len(got) == 0 {
			break
		}
		if len(runs) >= maxRuns {
			truncated = true
			break
		}
		offset += len(got)
	}
	sortRunsNewestFirst(runs)
	return runs, truncated, nil
}

func (c *client) triggerRun(ctx context.Context, id int64, fullResync bool) (string, error) {
	var out struct {
		ID string `json:"id"`
	}
	body := map[string]any{}
	if fullResync {
		body["fullResync"] = true
	}
	if err := c.do(ctx, http.MethodPost, syncPath(id)+"/trigger", nil, body, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

func (c *client) setDisabled(ctx context.Context, id int64, disabled bool) (*sync, error) {
	var s sync
	if err := c.do(ctx, http.MethodPatch, syncPath(id), nil, map[string]any{"disabled": disabled}, &s); err != nil {
		return nil, err
	}
	return &s, nil
}
