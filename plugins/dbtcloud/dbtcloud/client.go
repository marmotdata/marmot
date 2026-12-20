package dbtcloud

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

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	// pageSize is the largest page the dbt Cloud API serves.
	pageSize = 100
	// maxPages bounds one listing, so an API that keeps answering full pages cannot hold discovery open forever.
	maxPages = 500
	// maxResponseBytes bounds a JSON API response.
	maxResponseBytes = 64 << 20
	// maxArtifactBytes bounds one artifact; a manifest.json of a large project runs to hundreds of megabytes.
	maxArtifactBytes = 1 << 30
	// maxAttempts is how often a request refused with 429 or a gateway error is sent before the error is returned.
	maxAttempts = 3
)

// Run statuses as the dbt Cloud API v2 numbers them.
const (
	runQueued    = 1
	runStarting  = 2
	runRunning   = 3
	runSuccess   = 10
	runError     = 20
	runCancelled = 30
)

// errNotFound is returned for a 404, which for an artifact means the run did not write it.
var errNotFound = errors.New("not found")

// apiError is a non-2xx answer from dbt Cloud. Message is the API's user_message, never the request, so it carries no token.
type apiError struct {
	Status  int
	Path    string
	Message string
}

func (e *apiError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("dbt Cloud answered %d for %s: %s", e.Status, e.Path, e.Message)
	}
	return fmt.Sprintf("dbt Cloud answered %d for %s", e.Status, e.Path)
}

func (e *apiError) Is(target error) bool {
	return target == errNotFound && e.Status == http.StatusNotFound
}

// statusOf returns the HTTP status of an apiError, or 0.
func statusOf(err error) int {
	var api *apiError
	if errors.As(err, &api) {
		return api.Status
	}
	return 0
}

// client talks to the dbt Cloud Administrative API, v3 for projects and environments and v2 for jobs, runs and artifacts.
type client struct {
	baseURL   string
	token     string
	accountID int64
	// userAgent names the task run a tool call is made for, so a request can be traced back to it.
	userAgent string
	http      *http.Client
	// sleep waits between attempts; tests replace it.
	sleep func(context.Context, time.Duration) error
}

func newClient(ctx context.Context, cfg *Config) *client {
	return &client{
		baseURL:   cfg.AccessURL,
		token:     cfg.APIToken,
		accountID: cfg.AccountID,
		userAgent: "marmot-plugin-dbtcloud",
		http: &http.Client{
			Timeout:   5 * time.Minute,
			Transport: pluginsdk.HTTPTransport(ctx),
			// The API never redirects a JSON call, and following one could carry the token to another host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		sleep: func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-t.C:
				return nil
			}
		},
	}
}

func (c *client) accountPath(version, rest string) string {
	return fmt.Sprintf("/api/%s/accounts/%d/%s", version, c.accountID, rest)
}

// do sends one request and returns the body of a 2xx answer, read up to limit bytes. Only reads are retried, and only on 429 and gateway errors.
func (c *client) do(ctx context.Context, method, path string, query url.Values, body any, limit int64) ([]byte, error) {
	target := c.baseURL + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return nil, err
		}
	}
	attempts := 1
	if method == http.MethodGet {
		attempts = maxAttempts
	}
	for attempt := 1; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, target, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Token "+c.token)
		req.Header.Set("Accept", "application/json")
		req.Header.Set("User-Agent", c.userAgent)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("calling dbt Cloud %s: %w", path, unwrapURLError(err))
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
		resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			if readErr != nil {
				return nil, fmt.Errorf("reading dbt Cloud %s: %w", path, readErr)
			}
			if int64(len(data)) > limit {
				return nil, fmt.Errorf("dbt Cloud %s is larger than %d bytes", path, limit)
			}
			return data, nil
		}
		apiErr := &apiError{Status: resp.StatusCode, Path: path, Message: userMessage(data)}
		retryable := resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusBadGateway ||
			resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout
		if !retryable || attempt >= attempts {
			return nil, apiErr
		}
		if err := c.sleep(ctx, retryDelay(resp.Header.Get("Retry-After"), attempt)); err != nil {
			return nil, err
		}
	}
}

// unwrapURLError drops the URL from a transport error; it holds nothing secret, but the path is already in the message.
func unwrapURLError(err error) error {
	var u *url.Error
	if errors.As(err, &u) {
		return u.Err
	}
	return err
}

// retryDelay honours a Retry-After in seconds up to a minute, else backs off by attempt.
func retryDelay(header string, attempt int) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(header)); err == nil && secs >= 0 {
		return min(time.Duration(secs)*time.Second, time.Minute)
	}
	return time.Duration(attempt) * 2 * time.Second
}

// userMessage pulls status.user_message out of an error envelope, capped so a large page cannot fill a run's log.
func userMessage(data []byte) string {
	var env struct {
		Status struct {
			UserMessage string `json:"user_message"`
		} `json:"status"`
	}
	if json.Unmarshal(data, &env) != nil {
		return ""
	}
	msg := strings.Join(strings.Fields(env.Status.UserMessage), " ")
	if len(msg) > 300 {
		msg = msg[:300]
	}
	return msg
}

// envelope is the dbt Cloud response wrapper.
type envelope[T any] struct {
	Data  T `json:"data"`
	Extra struct {
		Pagination struct {
			Count      int `json:"count"`
			TotalCount int `json:"total_count"`
		} `json:"pagination"`
	} `json:"extra"`
}

func getJSON[T any](ctx context.Context, c *client, path string, query url.Values) (T, error) {
	var zero T
	data, err := c.do(ctx, http.MethodGet, path, query, nil, maxResponseBytes)
	if err != nil {
		return zero, err
	}
	var env envelope[T]
	if err := json.Unmarshal(data, &env); err != nil {
		return zero, fmt.Errorf("decoding dbt Cloud %s: %w", path, err)
	}
	return env.Data, nil
}

// listAll pages through a list endpoint with limit and offset until it has total_count items or a short page.
func listAll[T any](ctx context.Context, c *client, path string, query url.Values) ([]T, error) {
	var all []T
	for page := 0; page < maxPages; page++ {
		q := url.Values{}
		for k, v := range query {
			q[k] = v
		}
		q.Set("limit", strconv.Itoa(pageSize))
		q.Set("offset", strconv.Itoa(len(all)))
		data, err := c.do(ctx, http.MethodGet, path, q, nil, maxResponseBytes)
		if err != nil {
			return nil, err
		}
		var env envelope[[]T]
		if err := json.Unmarshal(data, &env); err != nil {
			return nil, fmt.Errorf("decoding dbt Cloud %s: %w", path, err)
		}
		all = append(all, env.Data...)
		total := env.Extra.Pagination.TotalCount
		if len(env.Data) < pageSize || (total > 0 && len(all) >= total) {
			return all, nil
		}
	}
	return nil, fmt.Errorf("dbt Cloud %s has more than %d pages", path, maxPages)
}

// project is a dbt Cloud project as API v3 returns it.
type project struct {
	ID                     int64  `json:"id"`
	AccountID              int64  `json:"account_id"`
	Name                   string `json:"name"`
	Description            string `json:"description"`
	DBTProjectSubdirectory string `json:"dbt_project_subdirectory"`
	DocsJobID              *int64 `json:"docs_job_id"`
	FreshnessJobID         *int64 `json:"freshness_job_id"`
	State                  int    `json:"state"`
}

// environment is a dbt Cloud environment as API v3 returns it.
type environment struct {
	ID              int64  `json:"id"`
	AccountID       int64  `json:"account_id"`
	ProjectID       int64  `json:"project_id"`
	Name            string `json:"name"`
	DBTVersion      string `json:"dbt_version"`
	Type            string `json:"type"`
	DeploymentType  string `json:"deployment_type"`
	UseCustomBranch bool   `json:"use_custom_branch"`
	CustomBranch    string `json:"custom_branch"`
	State           int    `json:"state"`
}

// job is a dbt Cloud job definition as API v2 returns it.
type job struct {
	ID                 int64    `json:"id"`
	AccountID          int64    `json:"account_id"`
	ProjectID          int64    `json:"project_id"`
	EnvironmentID      int64    `json:"environment_id"`
	Name               string   `json:"name"`
	Description        string   `json:"description"`
	DBTVersion         string   `json:"dbt_version"`
	ExecuteSteps       []string `json:"execute_steps"`
	GenerateDocs       bool     `json:"generate_docs"`
	RunGenerateSources bool     `json:"run_generate_sources"`
	JobType            string   `json:"job_type"`
	State              int      `json:"state"`
	UpdatedAt          string   `json:"updated_at"`
	Settings           struct {
		TargetName string `json:"target_name"`
		Threads    int    `json:"threads"`
	} `json:"settings"`
	Triggers struct {
		Schedule bool `json:"schedule"`
	} `json:"triggers"`
	Schedule struct {
		Cron     string `json:"cron"`
		Timezone string `json:"timezone"`
	} `json:"schedule"`
}

// runStep is one step of a run.
type runStep struct {
	Index  int    `json:"index"`
	Name   string `json:"name"`
	Status int    `json:"status"`
	Logs   string `json:"logs"`
}

// run is a dbt Cloud run as API v2 returns it.
type run struct {
	ID                      int64  `json:"id"`
	AccountID               int64  `json:"account_id"`
	ProjectID               int64  `json:"project_id"`
	EnvironmentID           int64  `json:"environment_id"`
	JobDefinitionID         int64  `json:"job_definition_id"`
	Status                  int    `json:"status"`
	StatusHumanized         string `json:"status_humanized"`
	StatusMessage           string `json:"status_message"`
	DBTVersion              string `json:"dbt_version"`
	GitBranch               string `json:"git_branch"`
	GitSHA                  string `json:"git_sha"`
	HasDocsGenerated        bool   `json:"has_docs_generated"`
	CreatedAt               string `json:"created_at"`
	UpdatedAt               string `json:"updated_at"`
	StartedAt               string `json:"started_at"`
	FinishedAt              string `json:"finished_at"`
	DurationHumanized       string `json:"duration_humanized"`
	InProgress              bool   `json:"in_progress"`
	CanRetry                bool   `json:"can_retry"`
	RetryNotSupportedReason string `json:"retry_not_supported_reason"`
	Href                    string `json:"href"`
	Trigger                 *struct {
		Cause string `json:"cause"`
	} `json:"trigger"`
	Job *struct {
		Name string `json:"name"`
	} `json:"job"`
	RunSteps []runStep `json:"run_steps"`
}

func (c *client) listProjects(ctx context.Context) ([]project, error) {
	return listAll[project](ctx, c, c.accountPath("v3", "projects/"), nil)
}

func (c *client) listEnvironments(ctx context.Context, projectID int64) ([]environment, error) {
	return listAll[environment](ctx, c, c.accountPath("v3", fmt.Sprintf("projects/%d/environments/", projectID)), nil)
}

func (c *client) listJobs(ctx context.Context, projectID int64) ([]job, error) {
	return listAll[job](ctx, c, c.accountPath("v2", "jobs/"), url.Values{"project_id": {strconv.FormatInt(projectID, 10)}})
}

func (c *client) getJob(ctx context.Context, jobID int64) (job, error) {
	return getJSON[job](ctx, c, c.accountPath("v2", fmt.Sprintf("jobs/%d/", jobID)), nil)
}

// latestRuns returns a job's newest runs, newest first, optionally only those with one status.
func (c *client) latestRuns(ctx context.Context, jobID int64, status, limit int) ([]run, error) {
	q := url.Values{
		"job_definition_id": {strconv.FormatInt(jobID, 10)},
		"order_by":          {"-id"},
		"limit":             {strconv.Itoa(limit)},
	}
	if status != 0 {
		q.Set("status", strconv.Itoa(status))
	}
	return getJSON[[]run](ctx, c, c.accountPath("v2", "runs/"), q)
}

// recentFailedRuns returns the account's newest failed runs, newest first.
func (c *client) recentFailedRuns(ctx context.Context, limit int) ([]run, error) {
	q := url.Values{
		"status":   {strconv.Itoa(runError)},
		"order_by": {"-id"},
		"limit":    {strconv.Itoa(limit)},
	}
	return getJSON[[]run](ctx, c, c.accountPath("v2", "runs/"), q)
}

// getRun returns a run, with its job and, when steps is set, its steps and their logs.
func (c *client) getRun(ctx context.Context, runID int64, steps bool) (run, error) {
	related := `["job"]`
	if steps {
		related = `["job","run_steps"]`
	}
	return getJSON[run](ctx, c, c.accountPath("v2", fmt.Sprintf("runs/%d/", runID)), url.Values{"include_related": {related}})
}

// artifact downloads one artifact of a completed run, from its last step. A run that did not write it answers errNotFound.
func (c *client) artifact(ctx context.Context, runID int64, name string) ([]byte, error) {
	return c.do(ctx, http.MethodGet, c.accountPath("v2", fmt.Sprintf("runs/%d/artifacts/%s", runID, name)), nil, nil, maxArtifactBytes)
}

func (c *client) postRun(ctx context.Context, path string, body any) (run, error) {
	data, err := c.do(ctx, http.MethodPost, path, nil, body, maxResponseBytes)
	if err != nil {
		return run{}, err
	}
	var env envelope[run]
	if err := json.Unmarshal(data, &env); err != nil {
		return run{}, fmt.Errorf("decoding dbt Cloud %s: %w", path, err)
	}
	return env.Data, nil
}

func (c *client) triggerJob(ctx context.Context, jobID int64, cause string) (run, error) {
	return c.postRun(ctx, c.accountPath("v2", fmt.Sprintf("jobs/%d/run/", jobID)), map[string]string{"cause": cause})
}

func (c *client) cancelRun(ctx context.Context, runID int64) (run, error) {
	return c.postRun(ctx, c.accountPath("v2", fmt.Sprintf("runs/%d/cancel/", runID)), nil)
}

func (c *client) retryRun(ctx context.Context, runID int64) (run, error) {
	return c.postRun(ctx, c.accountPath("v2", fmt.Sprintf("runs/%d/retry/", runID)), nil)
}
