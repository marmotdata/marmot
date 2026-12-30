package airflow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The calls the tools and the trigger make. Each speaks /api/v1 on Airflow 2 and /api/v2 on Airflow 3, which share paths and differ in a few fields.

// runInfo is a DAG run as either API returns it. Airflow 3 may leave the logical date empty and adds run_after.
type runInfo struct {
	DagID       string         `json:"dag_id"`
	DagRunID    string         `json:"dag_run_id"`
	State       string         `json:"state"`
	RunType     string         `json:"run_type"`
	LogicalDate *string        `json:"logical_date"`
	RunAfter    *string        `json:"run_after"`
	StartDate   *string        `json:"start_date"`
	EndDate     *string        `json:"end_date"`
	Note        *string        `json:"note"`
	Conf        map[string]any `json:"conf"`
}

// taskInstance is one task instance of a run as either API returns it.
type taskInstance struct {
	TaskID     string   `json:"task_id"`
	MapIndex   int      `json:"map_index"`
	State      *string  `json:"state"`
	TryNumber  int      `json:"try_number"`
	StartDate  *string  `json:"start_date"`
	EndDate    *string  `json:"end_date"`
	Duration   *float64 `json:"duration"`
	Operator   *string  `json:"operator"`
	DagRunID   string   `json:"dag_run_id"`
	ExecutedOn *string  `json:"hostname"`
}

// dagDetail is what the tools read about one DAG: whether it is paused and the params a run's conf may set.
type dagDetail struct {
	DagID    string                     `json:"dag_id"`
	IsPaused bool                       `json:"is_paused"`
	Params   map[string]json.RawMessage `json:"params"`
}

// runQuery filters a list of DAG runs.
type runQuery struct {
	State      string
	EndDateGTE time.Time
	Limit      int
	// ByEndDate orders newest ended first; otherwise newest due first.
	ByEndDate bool
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func (c *Client) apiPath(ctx context.Context, format string, args ...any) (string, error) {
	v, err := c.apiVersion(ctx)
	if err != nil {
		return "", err
	}
	escaped := make([]any, len(args))
	for i, a := range args {
		escaped[i] = url.PathEscape(fmt.Sprint(a))
	}
	return "/api/" + v + fmt.Sprintf(format, escaped...), nil
}

// listRuns lists a DAG's runs, or every DAG's when dagID is ~.
func (c *Client) listRuns(ctx context.Context, dagID string, q runQuery) ([]runInfo, error) {
	path, err := c.apiPath(ctx, "/dags/%s/dagRuns", dagID)
	if err != nil {
		return nil, err
	}
	version, _ := c.apiVersion(ctx)
	query := url.Values{}
	query.Set("limit", strconv.Itoa(q.Limit))
	switch {
	case q.ByEndDate:
		query.Set("order_by", "-end_date")
	case version == apiV2:
		query.Set("order_by", "-run_after")
	default:
		query.Set("order_by", "-execution_date")
	}
	if q.State != "" {
		query.Set("state", q.State)
	}
	if !q.EndDateGTE.IsZero() {
		query.Set("end_date_gte", q.EndDateGTE.UTC().Format(time.RFC3339))
	}
	body, err := c.doRequest(ctx, http.MethodGet, path, query)
	if err != nil {
		return nil, err
	}
	var page struct {
		DagRuns []runInfo `json:"dag_runs"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, fmt.Errorf("parsing DAG runs response: %w", err)
	}
	if version == apiV1 {
		// Airflow 2 also sends the logical date as execution_date, and older 2.x releases send only that.
		var legacy struct {
			DagRuns []struct {
				ExecutionDate *string `json:"execution_date"`
			} `json:"dag_runs"`
		}
		if json.Unmarshal(body, &legacy) == nil && len(legacy.DagRuns) == len(page.DagRuns) {
			for i := range page.DagRuns {
				if page.DagRuns[i].LogicalDate == nil {
					page.DagRuns[i].LogicalDate = legacy.DagRuns[i].ExecutionDate
				}
			}
		}
	}
	return page.DagRuns, nil
}

// getRun reads one DAG run.
func (c *Client) getRun(ctx context.Context, dagID, runID string) (*runInfo, error) {
	path, err := c.apiPath(ctx, "/dags/%s/dagRuns/%s", dagID, runID)
	if err != nil {
		return nil, err
	}
	body, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var r runInfo
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("parsing DAG run response: %w", err)
	}
	return &r, nil
}

// listTaskInstances reads up to limit task instances of one run.
func (c *Client) listTaskInstances(ctx context.Context, dagID, runID string, limit int) ([]taskInstance, int, error) {
	path, err := c.apiPath(ctx, "/dags/%s/dagRuns/%s/taskInstances", dagID, runID)
	if err != nil {
		return nil, 0, err
	}
	query := url.Values{}
	query.Set("limit", strconv.Itoa(limit))
	body, err := c.doRequest(ctx, http.MethodGet, path, query)
	if err != nil {
		return nil, 0, err
	}
	var page struct {
		TaskInstances []taskInstance `json:"task_instances"`
		Total         int            `json:"total_entries"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, 0, fmt.Errorf("parsing task instances response: %w", err)
	}
	return page.TaskInstances, page.Total, nil
}

// getTaskInstance reads one task instance, or one mapped instance when mapIndex is zero or more.
func (c *Client) getTaskInstance(ctx context.Context, dagID, runID, taskID string, mapIndex int) (*taskInstance, error) {
	format, args := "/dags/%s/dagRuns/%s/taskInstances/%s", []any{dagID, runID, taskID}
	if mapIndex >= 0 {
		format, args = format+"/%s", append(args, mapIndex)
	}
	path, err := c.apiPath(ctx, format, args...)
	if err != nil {
		return nil, err
	}
	body, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var ti taskInstance
	if err := json.Unmarshal(body, &ti); err != nil {
		return nil, fmt.Errorf("parsing task instance response: %w", err)
	}
	return &ti, nil
}

// maxLogBytes caps how much of a task log is read before its tail is taken.
const maxLogBytes = 8 << 20

// taskLog reads the lines of one try of a task instance. Airflow 2 serves the log as plain text; Airflow 3 serves JSON whose content is a list of lines, structured or not.
func (c *Client) taskLog(ctx context.Context, dagID, runID, taskID string, try, mapIndex int) ([]string, error) {
	text, content, err := c.taskLogContent(ctx, dagID, runID, taskID, try, mapIndex)
	if err != nil {
		return nil, err
	}
	if content != nil {
		return logLines(content), nil
	}
	return strings.Split(strings.TrimRight(text, "\n"), "\n"), nil
}

// taskLogContent reads the log of one try as Airflow sends it: a text from Airflow 2, JSON content from Airflow 3.
func (c *Client) taskLogContent(ctx context.Context, dagID, runID, taskID string, try, mapIndex int) (string, json.RawMessage, error) {
	path, err := c.apiPath(ctx, "/dags/%s/dagRuns/%s/taskInstances/%s/logs/%s", dagID, runID, taskID, try)
	if err != nil {
		return "", nil, err
	}
	query := url.Values{}
	query.Set("full_content", "true")
	if mapIndex >= 0 {
		query.Set("map_index", strconv.Itoa(mapIndex))
	}
	version, _ := c.apiVersion(ctx)
	if version == apiV1 {
		body, err := c.send(ctx, http.MethodGet, path, query, nil, "text/plain", maxLogBytes)
		return string(body), nil, err
	}
	body, err := c.send(ctx, http.MethodGet, path, query, nil, "application/json", maxLogBytes)
	if err != nil {
		return "", nil, err
	}
	resp := struct {
		Content json.RawMessage `json:"content"`
	}{Content: json.RawMessage("null")}
	if err := json.Unmarshal(body, &resp); err != nil {
		return "", nil, fmt.Errorf("parsing task log response: %w", err)
	}
	return "", resp.Content, nil
}

// logLines flattens Airflow 3's log content: a string, a list of strings, or a list of structured lines with an event, a timestamp and a level.
func logLines(content json.RawMessage) []string {
	var text string
	if json.Unmarshal(content, &text) == nil {
		return strings.Split(strings.TrimRight(text, "\n"), "\n")
	}
	var items []json.RawMessage
	if json.Unmarshal(content, &items) != nil {
		return nil
	}
	lines := make([]string, 0, len(items))
	for _, item := range items {
		if json.Unmarshal(item, &text) == nil {
			lines = append(lines, text)
			continue
		}
		var structured struct {
			Event     string `json:"event"`
			Timestamp string `json:"timestamp"`
			Level     string `json:"level"`
		}
		if json.Unmarshal(item, &structured) != nil {
			continue
		}
		var parts []string
		for _, p := range []string{structured.Timestamp, strings.ToUpper(structured.Level), structured.Event} {
			if p != "" {
				parts = append(parts, p)
			}
		}
		lines = append(lines, strings.Join(parts, " "))
	}
	return lines
}

// getDAGDetail reads whether a DAG is paused and the params it declares.
func (c *Client) getDAGDetail(ctx context.Context, dagID string) (*dagDetail, error) {
	path, err := c.apiPath(ctx, "/dags/%s/details", dagID)
	if err != nil {
		return nil, err
	}
	body, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	var d dagDetail
	if err := json.Unmarshal(body, &d); err != nil {
		return nil, fmt.Errorf("parsing DAG details response: %w", err)
	}
	return &d, nil
}

// latestRunID is the ID of a DAG's newest run, or empty when it has none.
func (c *Client) latestRunID(ctx context.Context, dagID string) (string, error) {
	runs, err := c.listRuns(ctx, dagID, runQuery{Limit: 1})
	if err != nil || len(runs) == 0 {
		return "", err
	}
	return runs[0].DagRunID, nil
}

// triggerRun creates a run of a DAG with conf and a note, letting Airflow name it and date it now.
func (c *Client) triggerRun(ctx context.Context, dagID string, conf map[string]any, note string) (*runInfo, error) {
	path, err := c.apiPath(ctx, "/dags/%s/dagRuns", dagID)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"conf": conf, "note": note}
	if v, _ := c.apiVersion(ctx); v == apiV2 {
		// Airflow 3 requires the key; null asks for a run with no logical date, due now.
		body["logical_date"] = nil
	}
	resp, err := c.send(ctx, http.MethodPost, path, nil, body, "application/json", 0)
	if err != nil {
		return nil, err
	}
	var r runInfo
	if err := json.Unmarshal(resp, &r); err != nil {
		return nil, fmt.Errorf("parsing DAG run response: %w", err)
	}
	return &r, nil
}

// setPaused pauses or unpauses a DAG.
func (c *Client) setPaused(ctx context.Context, dagID string, paused bool) error {
	path, err := c.apiPath(ctx, "/dags/%s", dagID)
	if err != nil {
		return err
	}
	query := url.Values{}
	query.Set("update_mask", "is_paused")
	_, err = c.send(ctx, http.MethodPatch, path, query, map[string]any{"is_paused": paused}, "application/json", 0)
	return err
}

// clearedTask is a task instance a clear would reset, or did.
type clearedTask struct {
	TaskID   string `json:"task_id"`
	MapIndex *int   `json:"map_index"`
	DagRunID string `json:"dag_run_id"`
}

// clearFailed clears the failed task instances of one run, or only the one task when taskID is set, and queues the run again. With dryRun Airflow answers with what it would clear and changes nothing.
func (c *Client) clearFailed(ctx context.Context, dagID, runID, taskID string, dryRun bool) ([]clearedTask, error) {
	path, err := c.apiPath(ctx, "/dags/%s/clearTaskInstances", dagID)
	if err != nil {
		return nil, err
	}
	// Every field is sent, since Airflow 2's dry_run defaults to true and the include flags differ between releases.
	body := map[string]any{
		"dry_run": dryRun, "only_failed": true, "dag_run_id": runID, "reset_dag_runs": true,
		"include_upstream": false, "include_downstream": false, "include_future": false, "include_past": false,
	}
	if taskID != "" {
		body["task_ids"] = []string{taskID}
	}
	resp, err := c.send(ctx, http.MethodPost, path, nil, body, "application/json", 0)
	if err != nil {
		return nil, err
	}
	var out struct {
		TaskInstances []clearedTask `json:"task_instances"`
	}
	if err := json.Unmarshal(resp, &out); err != nil {
		return nil, fmt.Errorf("parsing clear response: %w", err)
	}
	// Older Airflow 2 releases ignore dag_run_id in a clear, so only this run's instances count.
	kept := out.TaskInstances[:0]
	for _, t := range out.TaskInstances {
		if t.DagRunID == "" || t.DagRunID == runID {
			kept = append(kept, t)
		}
	}
	return kept, nil
}
