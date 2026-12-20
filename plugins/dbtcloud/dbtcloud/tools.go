package dbtcloud

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Target kinds, for policy to scope tools by what they touch.
const (
	kindJob pluginsdk.TargetKind = "dbtcloud/job"
	kindRun pluginsdk.TargetKind = "dbtcloud/run"
)

// Tool names and bounds.
const (
	toolGetRun       = "get_run"
	toolGetRunLogs   = "get_run_step_logs"
	toolListJobRuns  = "list_job_runs"
	toolTriggerJob   = "trigger_job_run"
	toolCancelRun    = "cancel_run"
	toolRetryRun     = "retry_failed_run"
	maxLogLines      = 200
	defaultLogLines  = 50
	maxLogLineBytes  = 500
	maxListedRuns    = 25
	defaultListedRun = 10
	// maxReasonLength bounds the reason a caller adds to a triggered run's cause, which dbt Cloud shows in the run's history.
	maxReasonLength = 200
)

var (
	runIDParam = pluginsdk.ToolParam{Name: "run_id", Description: "dbt Cloud run ID", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1<<53 - 1}
	jobIDParam = pluginsdk.ToolParam{Name: "job_id", Description: "dbt Cloud job ID", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: 1<<53 - 1}
)

// ToolSpecs is the plugin's tool manifest. The reads return a run, its step logs and a job's recent runs. The writes trigger a job, cancel a run and retry a failed run, each only for a job the runner's tools.job_ids lists; none changes a job's definition, its environment or anything but the runs of a job.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:          toolGetRun,
			Version:       1,
			Title:         "Get a run",
			Description:   "Returns a dbt Cloud run's status, timing, trigger, Git commit and the name and status of each step.",
			Targets:       []pluginsdk.TargetKind{kindRun},
			Params:        []pluginsdk.ToolParam{runIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolGetRunLogs,
			Version:     1,
			Title:       "Get run step logs",
			Description: "Returns the last lines of a run's step logs: of the step given, else of every failed step, else of the last step.",
			Targets:     []pluginsdk.TargetKind{kindRun},
			Params: []pluginsdk.ToolParam{
				runIDParam,
				{Name: "step", Description: "Step index, starting at 1. Defaults to the failed steps", Type: pluginsdk.ParamInt, Min: 1, Max: 1000},
				{Name: "lines", Description: "Lines to return from the end of each step's log, 50 by default", Type: pluginsdk.ParamInt, Min: 1, Max: maxLogLines},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:        toolListJobRuns,
			Version:     1,
			Title:       "List a job's recent runs",
			Description: "Returns a dbt Cloud job's most recent runs, newest first, with their status and timing.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params: []pluginsdk.ToolParam{
				jobIDParam,
				{Name: "limit", Description: "Runs to return, 10 by default", Type: pluginsdk.ParamInt, Min: 1, Max: maxListedRuns},
				{Name: "status", Description: "Only runs with this status", Type: pluginsdk.ParamEnum, Enum: []string{"queued", "starting", "running", "success", "error", "cancelled"}},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:    toolTriggerJob,
			Version: 1,
			Title:   "Trigger a job run",
			Description: "Starts a run of a dbt Cloud job with its saved settings. Refused while a run of the job is queued or running. " +
				"The run rebuilds what the job builds in the warehouse and cannot be undone; cancel_run stops it.",
			Targets: []pluginsdk.TargetKind{kindJob},
			Params: []pluginsdk.ToolParam{
				jobIDParam,
				{Name: "reason", Description: "Why the run is needed, added to the run's cause in dbt Cloud", Type: pluginsdk.ParamString, MaxLength: maxReasonLength},
			},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			// A run spends warehouse time and changes the tables it builds.
			Risk: pluginsdk.RiskCostly,
		},
		{
			Name:          toolCancelRun,
			Version:       1,
			Title:         "Cancel a run",
			Description:   "Cancels a queued or running dbt Cloud run. Models the run has already built stay built, and the rest keep their previous state.",
			Targets:       []pluginsdk.TargetKind{kindRun},
			Params:        []pluginsdk.ToolParam{runIDParam},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolRetryRun,
			Version:       1,
			Title:         "Retry a failed run",
			Description:   "Starts a new run that retries a failed dbt Cloud run from the point of failure. Only the job's latest run can be retried, and only when dbt Cloud reports it retryable.",
			Targets:       []pluginsdk.TargetKind{kindRun},
			Params:        []pluginsdk.ToolParam{runIDParam},
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
	}
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a job the config does not let tools read or change.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrNotReady refuses a write the job or run is not in a state for.
	ErrNotReady = errors.New("not in a state for this")
)

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// toolClient builds the client for a tool request, naming its task run in the User-Agent.
func toolClient(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*Config, *client, error) {
	cfg, err := parseConfig(rawConfig)
	if err != nil {
		return nil, nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := pluginsdk.ValidateStruct(cfg); err != nil {
		return nil, nil, status.Error(codes.InvalidArgument, err.Error())
	}
	c := newClient(ctx, cfg)
	c.userAgent = "marmot-plugin-dbtcloud (" + origin + ")"
	return cfg, c, nil
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	cfg, c, err := toolClient(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	var plan *pluginsdk.ToolPlan
	switch req.Tool {
	case toolTriggerJob:
		plan, _, err = planTrigger(ctx, cfg, c, req)
	case toolCancelRun:
		plan, _, err = planCancel(ctx, cfg, c, req)
	case toolRetryRun:
		plan, _, err = planRetry(ctx, cfg, c, req)
	default:
		err = status.Errorf(codes.InvalidArgument, "%s is not a write tool", req.Tool)
	}
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	cfg, c, err := toolClient(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	var result *pluginsdk.ToolResult
	switch req.Tool {
	case toolGetRun:
		result, err = readRun(ctx, cfg, c, req)
	case toolGetRunLogs:
		result, err = readRunLogs(ctx, cfg, c, req)
	case toolListJobRuns:
		result, err = readJobRuns(ctx, cfg, c, req)
	case toolTriggerJob:
		result, err = executeTrigger(ctx, cfg, c, req)
	case toolCancelRun:
		result, err = executeCancel(ctx, cfg, c, req)
	case toolRetryRun:
		result, err = executeRetry(ctx, cfg, c, req)
	default:
		err = status.Errorf(codes.InvalidArgument, "%s is not a tool of this plugin", req.Tool)
	}
	return result, wireError(err)
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrNotReady):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusConflict, http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

// readable reports whether the config lets tools read a job's or run's project and environment, the same scope discovery reads.
func (c *Config) readable(projectID, environmentID int64) bool {
	return c.projectInScope(projectID) && c.environmentInScope(environmentID)
}

// writable reports whether the runner lets tools change runs of a job.
func (c *Config) writable(j job) bool {
	return slices.Contains(c.Tools.jobIDs, j.ID) && c.readable(j.ProjectID, j.EnvironmentID)
}

func intParam(req pluginsdk.ToolRequest, name string) int64 {
	n, _ := req.IntParam(name)
	return n
}

// fetchRun reads a run within the config's scope.
func fetchRun(ctx context.Context, cfg *Config, c *client, runID int64, steps bool) (run, error) {
	r, err := c.getRun(ctx, runID, steps)
	if err != nil {
		return run{}, err
	}
	if !cfg.readable(r.ProjectID, r.EnvironmentID) {
		return run{}, fmt.Errorf("run %d is in a project or environment the config does not cover: %w", runID, ErrOutOfScope)
	}
	return r, nil
}

// writableJob reads a job and checks the runner lets tools change its runs.
func writableJob(ctx context.Context, cfg *Config, c *client, jobID int64) (job, error) {
	j, err := c.getJob(ctx, jobID)
	if err != nil {
		return job{}, err
	}
	if !cfg.writable(j) {
		return job{}, fmt.Errorf("job %d is not in tools.job_ids: %w", jobID, ErrOutOfScope)
	}
	return j, nil
}

var statusNames = map[int]string{
	runQueued: "queued", runStarting: "starting", runRunning: "running",
	runSuccess: "success", runError: "error", runCancelled: "cancelled",
}

func statusName(code int) string {
	if n, ok := statusNames[code]; ok {
		return n
	}
	return strconv.Itoa(code)
}

func statusCode(name string) int {
	for code, n := range statusNames {
		if n == name {
			return code
		}
	}
	return 0
}

func active(status int) bool {
	return status == runQueued || status == runStarting || status == runRunning
}

// runSummary is what the reads return about a run. Cause and status message are written by people and programs in dbt Cloud.
type runSummary struct {
	ID            int64         `json:"id"`
	JobID         int64         `json:"job_id"`
	JobName       string        `json:"job_name,omitempty"`
	EnvironmentID int64         `json:"environment_id"`
	ProjectID     int64         `json:"project_id"`
	Status        string        `json:"status"`
	StatusMessage string        `json:"status_message,omitempty"`
	Cause         string        `json:"cause,omitempty"`
	GitBranch     string        `json:"git_branch,omitempty"`
	GitSHA        string        `json:"git_sha,omitempty"`
	DBTVersion    string        `json:"dbt_version,omitempty"`
	CreatedAt     string        `json:"created_at,omitempty"`
	StartedAt     string        `json:"started_at,omitempty"`
	FinishedAt    string        `json:"finished_at,omitempty"`
	Duration      string        `json:"duration,omitempty"`
	CanRetry      bool          `json:"can_retry"`
	Href          string        `json:"href,omitempty"`
	Steps         []stepSummary `json:"steps,omitempty"`
}

type stepSummary struct {
	Index  int    `json:"index"`
	Name   string `json:"name"`
	Status string `json:"status"`
}

func summarise(r run, steps bool) runSummary {
	s := runSummary{
		ID: r.ID, JobID: r.JobDefinitionID, EnvironmentID: r.EnvironmentID, ProjectID: r.ProjectID,
		Status: statusName(r.Status), StatusMessage: r.StatusMessage, GitBranch: r.GitBranch, GitSHA: r.GitSHA,
		DBTVersion: r.DBTVersion, CreatedAt: r.CreatedAt, StartedAt: r.StartedAt, FinishedAt: r.FinishedAt,
		Duration: r.DurationHumanized, CanRetry: r.CanRetry, Href: r.Href,
	}
	if r.Job != nil {
		s.JobName = r.Job.Name
	}
	if r.Trigger != nil {
		s.Cause = r.Trigger.Cause
	}
	if steps {
		for _, st := range r.RunSteps {
			s.Steps = append(s.Steps, stepSummary{Index: st.Index, Name: st.Name, Status: statusName(st.Status)})
		}
	}
	return s
}

func readResult(target string, kind pluginsdk.TargetKind, summary string, out any) (*pluginsdk.ToolResult, error) {
	data, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: summary, Output: data, Untrusted: true}, nil
}

func runTarget(id int64) string { return "run/" + strconv.FormatInt(id, 10) }
func jobTarget(id int64) string { return "job/" + strconv.FormatInt(id, 10) }

func readRun(ctx context.Context, cfg *Config, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	r, err := fetchRun(ctx, cfg, c, intParam(req, "run_id"), true)
	if err != nil {
		return nil, err
	}
	return readResult(runTarget(r.ID), kindRun, fmt.Sprintf("Run %d is %s", r.ID, statusName(r.Status)), summarise(r, true))
}

type stepLog struct {
	Index      int      `json:"index"`
	Name       string   `json:"name"`
	Status     string   `json:"status"`
	TotalLines int      `json:"total_lines"`
	Lines      []string `json:"lines"`
}

// tailLines returns the last n lines of a log, each cut to maxLogLineBytes on a character boundary, and how many lines it has.
func tailLines(log string, n int) ([]string, int) {
	log = strings.TrimRight(log, "\n")
	if log == "" {
		return []string{}, 0
	}
	all := strings.Split(log, "\n")
	tail := all[max(0, len(all)-n):]
	out := make([]string, len(tail))
	for i, line := range tail {
		line = strings.TrimRight(line, "\r")
		if len(line) > maxLogLineBytes {
			cut := maxLogLineBytes
			for cut > 0 && !utf8.RuneStart(line[cut]) {
				cut--
			}
			line = line[:cut]
		}
		out[i] = line
	}
	return out, len(all)
}

func readRunLogs(ctx context.Context, cfg *Config, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	r, err := fetchRun(ctx, cfg, c, intParam(req, "run_id"), true)
	if err != nil {
		return nil, err
	}
	lines := defaultLogLines
	if n, ok := req.IntParam("lines"); ok {
		lines = int(n)
	}
	var chosen []runStep
	if idx, ok := req.IntParam("step"); ok {
		for _, st := range r.RunSteps {
			if int64(st.Index) == idx {
				chosen = append(chosen, st)
			}
		}
		if len(chosen) == 0 {
			return nil, status.Errorf(codes.NotFound, "run %d has no step %d", r.ID, idx)
		}
	} else {
		for _, st := range r.RunSteps {
			if st.Status == runError {
				chosen = append(chosen, st)
			}
		}
		if len(chosen) == 0 && len(r.RunSteps) > 0 {
			last := r.RunSteps[0]
			for _, st := range r.RunSteps {
				if st.Index > last.Index {
					last = st
				}
			}
			chosen = append(chosen, last)
		}
	}
	// Each step's tail is at most lines × maxLogLineBytes; with several failed steps the tail per step shrinks so the whole answer stays under the read cap.
	if budget := (pluginsdk.MaxReadOutputBytes / 2) / maxLogLineBytes; len(chosen) > 0 && len(chosen)*lines > budget {
		lines = max(1, budget/len(chosen))
	}
	out := struct {
		RunID  int64     `json:"run_id"`
		Status string    `json:"status"`
		Steps  []stepLog `json:"steps"`
	}{RunID: r.ID, Status: statusName(r.Status), Steps: []stepLog{}}
	for _, st := range chosen {
		tail, total := tailLines(st.Logs, lines)
		out.Steps = append(out.Steps, stepLog{Index: st.Index, Name: st.Name, Status: statusName(st.Status), TotalLines: total, Lines: tail})
	}
	return readResult(runTarget(r.ID), kindRun, fmt.Sprintf("Logs of %d step(s) of run %d", len(out.Steps), r.ID), out)
}

func readJobRuns(ctx context.Context, cfg *Config, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	j, err := c.getJob(ctx, intParam(req, "job_id"))
	if err != nil {
		return nil, err
	}
	if !cfg.readable(j.ProjectID, j.EnvironmentID) {
		return nil, fmt.Errorf("job %d is in a project or environment the config does not cover: %w", j.ID, ErrOutOfScope)
	}
	limit := defaultListedRun
	if n, ok := req.IntParam("limit"); ok {
		limit = int(n)
	}
	runs, err := c.latestRuns(ctx, j.ID, statusCode(req.StringParam("status")), limit)
	if err != nil {
		return nil, err
	}
	out := struct {
		JobID   int64        `json:"job_id"`
		JobName string       `json:"job_name"`
		Runs    []runSummary `json:"runs"`
	}{JobID: j.ID, JobName: j.Name, Runs: []runSummary{}}
	for _, r := range runs {
		out.Runs = append(out.Runs, summarise(r, false))
	}
	return readResult(jobTarget(j.ID), kindJob, fmt.Sprintf("%d recent run(s) of job %d", len(out.Runs), j.ID), out)
}

// precondition hashes the state a plan looked at into a token, so execute can tell whether it has moved on.
func precondition(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "sha256:" + hex.EncodeToString(sum[:])
}

func rawJSON(v any) json.RawMessage {
	data, _ := json.Marshal(v)
	return data
}

// cause is what a triggered run records as its cause in dbt Cloud: the task run that asked, so the run can be traced back to it, and the caller's reason.
func cause(origin, reason string) string {
	c := "Triggered by Marmot " + origin
	if reason = strings.Join(strings.Fields(reason), " "); reason != "" {
		c += ": " + reason
	}
	return c
}

func planTrigger(ctx context.Context, cfg *Config, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, job, error) {
	j, err := writableJob(ctx, cfg, c, intParam(req, "job_id"))
	if err != nil {
		return nil, job{}, err
	}
	runs, err := c.latestRuns(ctx, j.ID, 0, 1)
	if err != nil {
		return nil, j, err
	}
	last := "none"
	before := map[string]any{"job_id": j.ID, "latest_run": nil}
	if len(runs) > 0 {
		r := runs[0]
		if active(r.Status) {
			return nil, j, fmt.Errorf("run %d of job %d is %s; wait for it or cancel it first: %w", r.ID, j.ID, statusName(r.Status), ErrNotReady)
		}
		last = strconv.FormatInt(r.ID, 10) + ":" + strconv.Itoa(r.Status)
		before["latest_run"] = map[string]any{"id": r.ID, "status": statusName(r.Status)}
	}
	plan := &pluginsdk.ToolPlan{
		Target:       jobTarget(j.ID),
		TargetKind:   kindJob,
		Summary:      fmt.Sprintf("Start a run of job %d (%s), with cause %q", j.ID, j.Name, cause(req.Origin, req.StringParam("reason"))),
		Before:       rawJSON(before),
		After:        rawJSON(map[string]any{"job_id": j.ID, "new_run": map[string]any{"status": "queued"}}),
		Precondition: precondition(toolTriggerJob, strconv.FormatInt(j.ID, 10), j.UpdatedAt, last),
		Warnings:     []string{"The run rebuilds what the job builds in the warehouse and spends warehouse time; it cannot be undone."},
	}
	return plan, j, nil
}

func executeTrigger(ctx context.Context, cfg *Config, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	plan, j, err := planTrigger(ctx, cfg, c, req)
	if err != nil {
		return nil, err
	}
	if plan.Precondition != req.Precondition {
		return nil, fmt.Errorf("job %d: %w", j.ID, ErrStale)
	}
	r, err := c.triggerJob(ctx, j.ID, cause(req.Origin, req.StringParam("reason")))
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target:     plan.Target,
		TargetKind: kindJob,
		Summary:    fmt.Sprintf("Started run %d of job %d", r.ID, j.ID),
		Before:     plan.Before,
		After:      rawJSON(map[string]any{"job_id": j.ID, "new_run": map[string]any{"id": r.ID, "status": statusName(r.Status), "href": r.Href}}),
	}, nil
}

// runForWrite reads a run and the job it belongs to, checking the runner lets tools change runs of that job.
func runForWrite(ctx context.Context, cfg *Config, c *client, runID int64) (run, job, error) {
	r, err := fetchRun(ctx, cfg, c, runID, false)
	if err != nil {
		return run{}, job{}, err
	}
	j, err := writableJob(ctx, cfg, c, r.JobDefinitionID)
	if err != nil {
		return run{}, job{}, err
	}
	return r, j, nil
}

func planCancel(ctx context.Context, cfg *Config, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, run, error) {
	r, j, err := runForWrite(ctx, cfg, c, intParam(req, "run_id"))
	if err != nil {
		return nil, run{}, err
	}
	if !active(r.Status) {
		return nil, r, fmt.Errorf("run %d is %s, so there is nothing to cancel: %w", r.ID, statusName(r.Status), ErrNotReady)
	}
	plan := &pluginsdk.ToolPlan{
		Target:       runTarget(r.ID),
		TargetKind:   kindRun,
		Summary:      fmt.Sprintf("Cancel run %d of job %d (%s), which is %s", r.ID, j.ID, j.Name, statusName(r.Status)),
		Before:       rawJSON(map[string]any{"run_id": r.ID, "status": statusName(r.Status)}),
		After:        rawJSON(map[string]any{"run_id": r.ID, "status": "cancelled"}),
		Precondition: precondition(toolCancelRun, strconv.FormatInt(r.ID, 10), strconv.Itoa(r.Status)),
		Warnings:     []string{"Models the run has already built stay built; the job's other models keep their previous state until the next run."},
	}
	return plan, r, nil
}

func executeCancel(ctx context.Context, cfg *Config, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	plan, r, err := planCancel(ctx, cfg, c, req)
	if err != nil {
		return nil, err
	}
	if plan.Precondition != req.Precondition {
		return nil, fmt.Errorf("run %d: %w", r.ID, ErrStale)
	}
	after, err := c.cancelRun(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target:     plan.Target,
		TargetKind: kindRun,
		Summary:    fmt.Sprintf("Cancelled run %d", r.ID),
		Before:     plan.Before,
		After:      rawJSON(map[string]any{"run_id": r.ID, "status": statusName(after.Status)}),
	}, nil
}

func planRetry(ctx context.Context, cfg *Config, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, run, error) {
	r, j, err := runForWrite(ctx, cfg, c, intParam(req, "run_id"))
	if err != nil {
		return nil, run{}, err
	}
	if r.Status != runError {
		return nil, r, fmt.Errorf("run %d is %s; only a failed run can be retried: %w", r.ID, statusName(r.Status), ErrNotReady)
	}
	latest, err := c.latestRuns(ctx, j.ID, 0, 1)
	if err != nil {
		return nil, r, err
	}
	if len(latest) == 0 || latest[0].ID != r.ID {
		return nil, r, fmt.Errorf("run %d is not the latest run of job %d; only the latest run can be retried: %w", r.ID, j.ID, ErrNotReady)
	}
	if !r.CanRetry {
		reason := r.RetryNotSupportedReason
		if reason == "" {
			reason = "dbt Cloud reports it cannot be retried"
		}
		return nil, r, fmt.Errorf("run %d cannot be retried (%s): %w", r.ID, reason, ErrNotReady)
	}
	plan := &pluginsdk.ToolPlan{
		Target:       runTarget(r.ID),
		TargetKind:   kindRun,
		Summary:      fmt.Sprintf("Retry failed run %d of job %d (%s) from the point of failure", r.ID, j.ID, j.Name),
		Before:       rawJSON(map[string]any{"run_id": r.ID, "status": statusName(r.Status)}),
		After:        rawJSON(map[string]any{"retried_run_id": r.ID, "new_run": map[string]any{"status": "queued"}}),
		Precondition: precondition(toolRetryRun, strconv.FormatInt(r.ID, 10), strconv.Itoa(r.Status), strconv.FormatInt(latest[0].ID, 10)),
		Warnings:     []string{"The new run rebuilds the models that failed or were skipped and spends warehouse time; it cannot be undone."},
	}
	return plan, r, nil
}

func executeRetry(ctx context.Context, cfg *Config, c *client, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	plan, r, err := planRetry(ctx, cfg, c, req)
	if err != nil {
		return nil, err
	}
	if plan.Precondition != req.Precondition {
		return nil, fmt.Errorf("run %d: %w", r.ID, ErrStale)
	}
	retried, err := c.retryRun(ctx, r.ID)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{
		Target:     plan.Target,
		TargetKind: kindRun,
		Summary:    fmt.Sprintf("Started run %d retrying run %d", retried.ID, r.ID),
		Before:     plan.Before,
		After:      rawJSON(map[string]any{"retried_run_id": r.ID, "new_run": map[string]any{"id": retried.ID, "status": statusName(retried.Status), "href": retried.Href}}),
	}, nil
}
