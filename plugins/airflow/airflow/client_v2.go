package airflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// API versions the client speaks: Airflow 2 serves the stable REST API under /api/v1 and Airflow 3 serves only /api/v2.
const (
	apiV1 = "v1"
	apiV2 = "v2"
)

// apiVersion finds which REST API the server speaks, once per client. It asks /api/v2/version, which only Airflow 3 serves, and then /api/v1/version, sending the configured API token or basic auth on both so a proxy that checks every path lets the probe through. A 404 on /api/v2/version means Airflow 2. When /api/v2/version refuses or fails and /api/v1/version does not answer either, discovery fails with both statuses rather than with a misleading error from one API.
func (c *Client) apiVersion(ctx context.Context) (string, error) {
	c.versionOnce.Do(func() {
		v2 := c.probeVersion(ctx, "/api/v2/version")
		if v2.ok {
			c.version = apiV2
			return
		}
		// A 404, or a 200 that names no version (a server that answers every path), is not Airflow 3.
		if v2.status == http.StatusNotFound || v2.status == http.StatusOK {
			c.version = apiV1
			return
		}
		v1 := c.probeVersion(ctx, "/api/v1/version")
		if v1.status == http.StatusOK {
			c.version = apiV1
			return
		}
		c.versionErr = fmt.Errorf("neither Airflow REST API answered: /api/v2/version gave %s and /api/v1/version gave %s; check host and the credentials", v2, v1)
	})
	return c.version, c.versionErr
}

// probeResult is how one version path answered.
type probeResult struct {
	ok     bool
	status int
	err    error
}

func (p probeResult) String() string {
	if p.err != nil {
		return p.err.Error()
	}
	return fmt.Sprintf("status %d", p.status)
}

// probeVersion asks one version path with the configured credentials; it answers when the status is 200 and the body names a version.
func (c *Client) probeVersion(ctx context.Context, path string) probeResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return probeResult{err: err}
	}
	req.Header.Set("Accept", "application/json")
	switch {
	case c.apiToken != "":
		req.Header.Set("Authorization", "Bearer "+c.apiToken)
	case c.username != "":
		req.SetBasicAuth(c.username, c.password)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return probeResult{err: err}
	}
	defer resp.Body.Close()
	var v struct {
		Version string `json:"version"`
	}
	ok := resp.StatusCode == http.StatusOK && json.NewDecoder(resp.Body).Decode(&v) == nil && v.Version != ""
	return probeResult{ok: ok, status: resp.StatusCode}
}

// bearerToken is the token for an Airflow 3 request: the configured API token, or a JWT that Airflow's /auth/token issues for the username and password, fetched once per client.
func (c *Client) bearerToken(ctx context.Context) (string, error) {
	if c.apiToken != "" {
		return c.apiToken, nil
	}
	c.tokenMu.Lock()
	defer c.tokenMu.Unlock()
	if c.jwt != "" {
		return c.jwt, nil
	}
	payload, err := json.Marshal(map[string]string{"username": c.username, "password": c.password})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/auth/token", bytes.NewReader(payload))
	if err != nil {
		return "", fmt.Errorf("creating sign-in request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("signing in to Airflow: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("reading sign-in response: %w", err)
	}
	if resp.StatusCode >= 400 {
		var apiErr struct {
			Detail any `json:"detail"`
		}
		if json.Unmarshal(body, &apiErr) == nil && apiErr.Detail != nil {
			return "", fmt.Errorf("signing in to Airflow (status %d): %v", resp.StatusCode, apiErr.Detail)
		}
		return "", fmt.Errorf("signing in to Airflow (status %d): %s", resp.StatusCode, string(body))
	}
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(body, &tok); err != nil || tok.AccessToken == "" {
		return "", fmt.Errorf("signing in to Airflow: no access token in the response")
	}
	c.jwt = tok.AccessToken
	return c.jwt, nil
}

// dagV2 is a DAG as /api/v2/dags returns it.
type dagV2 struct {
	DagID            string   `json:"dag_id"`
	DagDisplayName   string   `json:"dag_display_name"`
	Description      *string  `json:"description"`
	FileToken        string   `json:"file_token"`
	Fileloc          string   `json:"fileloc"`
	IsPaused         bool     `json:"is_paused"`
	IsStale          bool     `json:"is_stale"`
	LastParsedTime   *string  `json:"last_parsed_time"`
	LastExpired      *string  `json:"last_expired"`
	Owners           []string `json:"owners"`
	Tags             []Tag    `json:"tags"`
	TimetableSummary *string  `json:"timetable_summary"`
	TimetableDesc    *string  `json:"timetable_description"`
	NextLogicalDate  *string  `json:"next_dagrun_logical_date"`
	NextIntervalFrom *string  `json:"next_dagrun_data_interval_start"`
	MaxActiveRuns    int      `json:"max_active_runs"`
	MaxActiveTasks   int      `json:"max_active_tasks"`
	HasTaskConcur    bool     `json:"has_task_concurrency_limits"`
	HasImportErrors  bool     `json:"has_import_errors"`
}

// toV1 maps an Airflow 3 DAG onto the Airflow 2 shape the rest of the plugin reads: active is not stale, the schedule is the timetable summary (a cron expression, Asset or empty) and the next run is the next logical date.
func (d dagV2) toV1() DAG {
	dag := DAG{
		DagID:           d.DagID,
		DagDisplayName:  d.DagDisplayName,
		Description:     d.Description,
		FileToken:       d.FileToken,
		Fileloc:         d.Fileloc,
		IsPaused:        d.IsPaused,
		IsActive:        !d.IsStale,
		LastParsedTime:  d.LastParsedTime,
		LastExpiredTime: d.LastExpired,
		Owners:          d.Owners,
		Tags:            d.Tags,
		TimetableDesc:   d.TimetableDesc,
		NextDagRun:      d.NextLogicalDate,
		NextDagRunTime:  d.NextIntervalFrom,
		MaxActiveRuns:   d.MaxActiveRuns,
		MaxActiveTasks:  d.MaxActiveTasks,
		HasTaskConcur:   d.HasTaskConcur,
		HasImportErrors: d.HasImportErrors,
	}
	if d.TimetableSummary != nil && *d.TimetableSummary != "" {
		dag.ScheduleInterval = &ScheduleInterval{Type: "TimetableSummary", Value: *d.TimetableSummary}
	}
	return dag
}

func (c *Client) listDAGsV2(ctx context.Context, onlyActive bool) ([]DAG, error) {
	var all []DAG
	limit, offset := 100, 0
	for {
		query := url.Values{}
		query.Set("limit", fmt.Sprintf("%d", limit))
		query.Set("offset", fmt.Sprintf("%d", offset))
		// Airflow 3 calls a DAG whose file is gone stale rather than inactive.
		query.Set("exclude_stale", fmt.Sprintf("%t", onlyActive))
		body, err := c.doRequest(ctx, http.MethodGet, "/api/v2/dags", query)
		if err != nil {
			return nil, err
		}
		var page struct {
			DAGs []dagV2 `json:"dags"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("parsing DAGs response: %w", err)
		}
		for _, d := range page.DAGs {
			all = append(all, d.toV1())
		}
		if len(page.DAGs) < limit {
			return all, nil
		}
		offset += limit
	}
}

func (c *Client) getDAGV2(ctx context.Context, dagID string) (*DAG, error) {
	body, err := c.doRequest(ctx, http.MethodGet, "/api/v2/dags/"+url.PathEscape(dagID), nil)
	if err != nil {
		return nil, err
	}
	var d dagV2
	if err := json.Unmarshal(body, &d); err != nil {
		return nil, fmt.Errorf("parsing DAG response: %w", err)
	}
	dag := d.toV1()
	return &dag, nil
}

// listDAGRunsV2 reads recent runs, newest first by when they were due to run, since an asset-triggered run in Airflow 3 may have no logical date; the execution date the plugin reads is the logical date, or the run_after time when there is none.
func (c *Client) listDAGRunsV2(ctx context.Context, dagID string, days int) ([]DAGRun, error) {
	query := url.Values{}
	query.Set("limit", "100")
	query.Set("order_by", "-run_after")
	if days > 0 {
		query.Set("run_after_gte", time.Now().AddDate(0, 0, -days).Format(time.RFC3339))
	}
	body, err := c.doRequest(ctx, http.MethodGet, "/api/v2/dags/"+url.PathEscape(dagID)+"/dagRuns", query)
	if err != nil {
		return nil, err
	}
	var page struct {
		DagRuns []struct {
			DAGRun
			LogicalDate *string `json:"logical_date"`
			RunAfter    string  `json:"run_after"`
		} `json:"dag_runs"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, fmt.Errorf("parsing DAG runs response: %w", err)
	}
	runs := make([]DAGRun, 0, len(page.DagRuns))
	for _, r := range page.DagRuns {
		run := r.DAGRun
		run.ExecutionDate = r.RunAfter
		if r.LogicalDate != nil {
			run.LogicalDate = *r.LogicalDate
			run.ExecutionDate = *r.LogicalDate
		}
		runs = append(runs, run)
	}
	return runs, nil
}

// listAssetsV2 reads Airflow 3's assets, which replace datasets, as datasets: the DAGs an asset schedules are the DAGs that consume it.
func (c *Client) listAssetsV2(ctx context.Context) ([]Dataset, error) {
	var all []Dataset
	limit, offset := 100, 0
	for {
		query := url.Values{}
		query.Set("limit", fmt.Sprintf("%d", limit))
		query.Set("offset", fmt.Sprintf("%d", offset))
		body, err := c.doRequest(ctx, http.MethodGet, "/api/v2/assets", query)
		if err != nil {
			return nil, err
		}
		var page struct {
			Assets []struct {
				ID             int                    `json:"id"`
				URI            string                 `json:"uri"`
				Extra          map[string]interface{} `json:"extra"`
				CreatedAt      string                 `json:"created_at"`
				UpdatedAt      string                 `json:"updated_at"`
				ScheduledDags  []DagRef               `json:"scheduled_dags"`
				ProducingTasks []TaskRef              `json:"producing_tasks"`
			} `json:"assets"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("parsing assets response: %w", err)
		}
		for _, a := range page.Assets {
			all = append(all, Dataset{
				ID:             a.ID,
				URI:            a.URI,
				Extra:          a.Extra,
				CreatedAt:      a.CreatedAt,
				UpdatedAt:      a.UpdatedAt,
				ConsumingDags:  a.ScheduledDags,
				ProducingTasks: a.ProducingTasks,
			})
		}
		if len(page.Assets) < limit {
			return all, nil
		}
		offset += limit
	}
}
