package databricks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may change, on top of what the principal may do. It is the runner's own config, so a caller choosing a tool cannot widen it. Reads need no entry.
type ToolsConfig struct {
	JobIDs       []int64  `json:"job_ids,omitempty" label:"Job IDs" description:"Jobs that tools may run, cancel and repair. Empty allows none"`
	PipelineIDs  []string `json:"pipeline_ids,omitempty" label:"Pipeline IDs" description:"Pipelines that tools may start and stop. Empty allows none"`
	WarehouseIDs []string `json:"warehouse_ids,omitempty" label:"SQL warehouse IDs" description:"SQL warehouses that tools may start and stop. Empty allows none"`
}

// idPattern is the shape of a pipeline or warehouse id: letters, digits and hyphens, so a parameter that passes it can only ever be one path segment.
const idPattern = `[A-Za-z0-9-]+`

var idRegexp = regexp.MustCompile(`^` + idPattern + `$`)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, id := range c.JobIDs {
		if id < 1 {
			return fmt.Errorf("tools.job_ids: %d is not a job ID", id)
		}
	}
	for _, id := range c.PipelineIDs {
		if !idRegexp.MatchString(id) || len(id) > 64 {
			return fmt.Errorf("tools.pipeline_ids: %q is not a pipeline ID", id)
		}
	}
	for _, id := range c.WarehouseIDs {
		if !idRegexp.MatchString(id) || len(id) > 64 {
			return fmt.Errorf("tools.warehouse_ids: %q is not a SQL warehouse ID", id)
		}
	}
	return nil
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindJob       pluginsdk.TargetKind = "databricks/job"
	kindJobRun    pluginsdk.TargetKind = "databricks/jobrun"
	kindPipeline  pluginsdk.TargetKind = "databricks/pipeline"
	kindWarehouse pluginsdk.TargetKind = "databricks/warehouse"
)

// Tool names.
const (
	toolRunJob              = "run_job"
	toolCancelJobRun        = "cancel_job_run"
	toolRepairJobRun        = "repair_job_run"
	toolStartWarehouse      = "start_warehouse"
	toolStopWarehouse       = "stop_warehouse"
	toolStartPipelineUpdate = "start_pipeline_update"
	toolStopPipeline        = "stop_pipeline"
	toolGetJobRun           = "get_job_run"
	toolListJobRuns         = "list_job_runs"
	toolGetPipelineUpdate   = "get_pipeline_update"
	toolGetWarehouse        = "get_warehouse"
)

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("the target changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for a target the runner's tools config does not allow.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrWrongState is returned when the target is not in a state the tool acts on, such as stopping a stopped warehouse.
	ErrWrongState = errors.New("not in a state this tool acts on")
)

const maxSafeID = 1<<53 - 1

var (
	jobIDParam       = pluginsdk.ToolParam{Name: "job_id", Description: "The job's ID", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxSafeID}
	runIDParam       = pluginsdk.ToolParam{Name: "run_id", Description: "The job run's ID", Type: pluginsdk.ParamInt, Required: true, Min: 1, Max: maxSafeID}
	warehouseIDParam = pluginsdk.ToolParam{
		Name: "warehouse_id", Description: "The SQL warehouse's ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idPattern,
	}
	pipelineIDParam = pluginsdk.ToolParam{
		Name: "pipeline_id", Description: "The pipeline's ID", Type: pluginsdk.ParamString, Required: true, MaxLength: 64, Pattern: idPattern,
	}
)

// ToolSpecs is the plugin's tool manifest. Every write acts on one job, run, pipeline or warehouse that the runner's tools config names, through a fixed API call: none creates, edits or deletes anything, runs SQL or starts a full refresh. The reads, at the end, return run, update and warehouse status and change nothing.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name: toolRunJob, Version: 1, Title: "Run a job now",
			Description: "Starts a run of a job with its saved settings, as Run now does in the workspace. Asking again from the same task run with the same plan starts no second run.",
			Targets:     []pluginsdk.TargetKind{kindJob}, Params: []pluginsdk.ToolParam{jobIDParam},
			// A run cannot be taken back once it has written, and it spends compute.
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolCancelJobRun, Version: 1, Title: "Cancel a job run",
			Description: "Cancels a job run that has not finished. Work the run already did stays done.",
			Targets:     []pluginsdk.TargetKind{kindJobRun}, Params: []pluginsdk.ToolParam{runIDParam},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolRepairJobRun, Version: 1, Title: "Repair a failed job run",
			Description: "Re-runs the failed and skipped tasks of a finished job run, as Repair run does in the workspace.",
			Targets:     []pluginsdk.TargetKind{kindJobRun}, Params: []pluginsdk.ToolParam{runIDParam},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolStartWarehouse, Version: 1, Title: "Start a SQL warehouse",
			Description: "Starts a stopped SQL warehouse. Undone by stopping it.",
			Targets:     []pluginsdk.TargetKind{kindWarehouse}, Params: []pluginsdk.ToolParam{warehouseIDParam},
			// Reversible, but a running warehouse is billed.
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: toolStopWarehouse,
		},
		{
			Name: toolStopWarehouse, Version: 1, Title: "Stop a SQL warehouse",
			Description: "Stops a running SQL warehouse, ending the queries running on it. Undone by starting it.",
			Targets:     []pluginsdk.TargetKind{kindWarehouse}, Params: []pluginsdk.ToolParam{warehouseIDParam},
			// Reversible, but queries and dashboards on it fail until it starts again.
			Reversibility: pluginsdk.ReversibilityReversible, Risk: pluginsdk.RiskCostly, Inverse: toolStartWarehouse,
		},
		{
			Name: toolStartPipelineUpdate, Version: 1, Title: "Start a pipeline update",
			Description: "Starts an update of an idle or failed pipeline, refreshing its tables incrementally. It never starts a full refresh.",
			Targets:     []pluginsdk.TargetKind{kindPipeline}, Params: []pluginsdk.ToolParam{pipelineIDParam},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolStopPipeline, Version: 1, Title: "Stop a pipeline",
			Description: "Stops a pipeline's running update. Tables it already refreshed keep the new data.",
			Targets:     []pluginsdk.TargetKind{kindPipeline}, Params: []pluginsdk.ToolParam{pipelineIDParam},
			Reversibility: pluginsdk.ReversibilityIrreversible, Risk: pluginsdk.RiskCostly,
		},
		{
			Name: toolGetJobRun, Version: 1, Title: "Get a job run",
			Description: "Returns a job run's state and each task's state, with the error each failed task reported.",
			Targets:     []pluginsdk.TargetKind{kindJobRun}, Params: []pluginsdk.ToolParam{runIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolListJobRuns, Version: 1, Title: "List a job's recent runs",
			Description: "Returns a job's most recent runs, newest first, with their states and times.",
			Targets:     []pluginsdk.TargetKind{kindJob},
			Params: []pluginsdk.ToolParam{
				jobIDParam,
				{Name: "limit", Description: "Runs to return, from 1 to 25. Defaults to 10", Type: pluginsdk.ParamInt, Min: 1, Max: 25},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolGetPipelineUpdate, Version: 1, Title: "Get a pipeline update",
			Description: "Returns the state of one pipeline update, or the pipeline's state and its latest updates when no update is named.",
			Targets:     []pluginsdk.TargetKind{kindPipeline},
			Params: []pluginsdk.ToolParam{
				pipelineIDParam,
				{Name: "update_id", Description: "The update's ID. Leave it out for the latest updates", Type: pluginsdk.ParamString, MaxLength: 64, Pattern: idPattern},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
		{
			Name: toolGetWarehouse, Version: 1, Title: "Get a SQL warehouse",
			Description: "Returns a SQL warehouse's state, health, cluster count and open sessions.",
			Targets:     []pluginsdk.TargetKind{kindWarehouse}, Params: []pluginsdk.ToolParam{warehouseIDParam},
			Reversibility: pluginsdk.ReversibilityReadOnly, Risk: pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// PlanTool previews a write: it reads the target, checks the tool applies to it, and returns a precondition naming the state it saw.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	engine, err := s.toolEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	p, err := engine.plan(ctx, req)
	if err != nil {
		return nil, wireError(err)
	}
	return &p.ToolPlan, nil
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	engine, err := s.toolEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	var result *pluginsdk.ToolResult
	if isReadTool(req.Tool) {
		result, err = engine.read(ctx, req)
	} else {
		result, err = engine.execute(ctx, req)
	}
	return result, wireError(err)
}

func isReadTool(name string) bool {
	i := slices.IndexFunc(ToolSpecs(), func(s pluginsdk.ToolSpec) bool { return s.Name == name })
	return i >= 0 && ToolSpecs()[i].ReadOnly()
}

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" and "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	var he *httpError
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrWrongState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.As(err, &he):
		switch he.Status {
		case http.StatusNotFound:
			return status.Error(codes.NotFound, err.Error())
		case http.StatusForbidden, http.StatusUnauthorized:
			return status.Error(codes.PermissionDenied, err.Error())
		case http.StatusConflict, http.StatusBadRequest:
			return status.Error(codes.FailedPrecondition, err.Error())
		}
	}
	return err
}

// toolEngine plans and runs tools against one workspace.
type toolEngine struct {
	client *client
	config ToolsConfig
	origin string
}

func (s *Source) toolEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*toolEngine, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newClient(ctx, config, rawConfig, origin)
	if err != nil {
		return nil, err
	}
	return &toolEngine{client: c, config: config.Tools, origin: origin}, nil
}

// planned is a plan and what executing it needs: the precondition is recomputed from the live target and compared before anything changes.
type planned struct {
	pluginsdk.ToolPlan
	// latestRepairID is the repair a repair_job_run builds on, which Databricks requires to match.
	latestRepairID int64
}

func (e *toolEngine) plan(ctx context.Context, req pluginsdk.ToolRequest) (*planned, error) {
	switch req.Tool {
	case toolRunJob:
		return e.planRunJob(ctx, req)
	case toolCancelJobRun, toolRepairJobRun:
		return e.planRun(ctx, req)
	case toolStartWarehouse, toolStopWarehouse:
		return e.planWarehouse(ctx, req)
	case toolStartPipelineUpdate, toolStopPipeline:
		return e.planPipeline(ctx, req)
	}
	return nil, fmt.Errorf("%s is not a tool that changes anything", req.Tool)
}

func (e *toolEngine) execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	p, err := e.plan(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.Precondition != req.Precondition {
		return nil, ErrStale
	}
	result := &pluginsdk.ToolResult{Target: p.Target, TargetKind: p.TargetKind, Before: p.Before, After: p.After}

	switch req.Tool {
	case toolRunJob:
		jobID, _ := req.IntParam("job_id")
		var out struct {
			RunID       int64 `json:"run_id"`
			NumberInJob int64 `json:"number_in_job"`
		}
		body := map[string]any{"job_id": jobID, "idempotency_token": idempotencyToken(e.origin, req.Precondition)}
		if err := e.client.post(ctx, "/api/2.2/jobs/run-now", body, &out); err != nil {
			return nil, err
		}
		result.After = mustJSON(map[string]any{"run_id": out.RunID})
		result.Summary = fmt.Sprintf("Started run %d of job %d", out.RunID, jobID)
	case toolCancelJobRun:
		runID, _ := req.IntParam("run_id")
		if err := e.client.post(ctx, "/api/2.2/jobs/runs/cancel", map[string]any{"run_id": runID}, nil); err != nil {
			return nil, err
		}
		result.Summary = fmt.Sprintf("Asked Databricks to cancel run %d", runID)
	case toolRepairJobRun:
		runID, _ := req.IntParam("run_id")
		body := map[string]any{"run_id": runID, "rerun_all_failed_tasks": true}
		if p.latestRepairID > 0 {
			body["latest_repair_id"] = p.latestRepairID
		}
		var out struct {
			RepairID int64 `json:"repair_id"`
		}
		if err := e.client.post(ctx, "/api/2.2/jobs/runs/repair", body, &out); err != nil {
			return nil, err
		}
		result.After = mustJSON(map[string]any{"repair_id": out.RepairID})
		result.Summary = fmt.Sprintf("Started repair %d of run %d", out.RepairID, runID)
	case toolStartWarehouse, toolStopWarehouse:
		id := req.StringParam("warehouse_id")
		action, inverse, verb := "start", toolStopWarehouse, "Starting"
		if req.Tool == toolStopWarehouse {
			action, inverse, verb = "stop", toolStartWarehouse, "Stopping"
		}
		if err := e.client.post(ctx, "/api/2.0/sql/warehouses/"+url.PathEscape(id)+"/"+action, nil, nil); err != nil {
			return nil, err
		}
		result.Summary = fmt.Sprintf("%s SQL warehouse %s", verb, id)
		result.Undo = &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"warehouse_id": id}}
	case toolStartPipelineUpdate:
		id := req.StringParam("pipeline_id")
		var out struct {
			UpdateID string `json:"update_id"`
		}
		if err := e.client.post(ctx, "/api/2.0/pipelines/"+url.PathEscape(id)+"/updates", map[string]any{"full_refresh": false}, &out); err != nil {
			return nil, err
		}
		result.After = mustJSON(map[string]any{"update_id": out.UpdateID})
		result.Summary = fmt.Sprintf("Started update %s of pipeline %s", out.UpdateID, id)
	case toolStopPipeline:
		id := req.StringParam("pipeline_id")
		if err := e.client.post(ctx, "/api/2.0/pipelines/"+url.PathEscape(id)+"/stop", nil, nil); err != nil {
			return nil, err
		}
		result.Summary = fmt.Sprintf("Stopping pipeline %s", id)
	}
	return result, nil
}

// getJob reads a job, and a digest of all of its settings, including those the plugin does not decode.
func (e *toolEngine) getJob(ctx context.Context, jobID int64) (*job, string, error) {
	var raw json.RawMessage
	if err := e.client.get(ctx, "/api/2.2/jobs/get", url.Values{"job_id": {strconv.FormatInt(jobID, 10)}}, &raw); err != nil {
		return nil, "", err
	}
	var j job
	var settings struct {
		Settings json.RawMessage `json:"settings"`
	}
	if err := json.Unmarshal(raw, &j); err != nil {
		return nil, "", fmt.Errorf("parsing job %d: %w", jobID, err)
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil, "", fmt.Errorf("parsing job %d: %w", jobID, err)
	}
	sum := sha256.Sum256(settings.Settings)
	return &j, hex.EncodeToString(sum[:]), nil
}

func (e *toolEngine) getRun(ctx context.Context, runID int64) (*jobRun, error) {
	var r jobRun
	q := url.Values{"run_id": {strconv.FormatInt(runID, 10)}, "include_history": {"true"}}
	if err := e.client.get(ctx, "/api/2.2/jobs/runs/get", q, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

func (e *toolEngine) planRunJob(ctx context.Context, req pluginsdk.ToolRequest) (*planned, error) {
	jobID, _ := req.IntParam("job_id")
	if !slices.Contains(e.config.JobIDs, jobID) {
		return nil, fmt.Errorf("job %d is %w: add it to tools.job_ids", jobID, ErrOutOfScope)
	}
	j, settingsDigest, err := e.getJob(ctx, jobID)
	if err != nil {
		return nil, err
	}
	active, err := e.client.listRuns(ctx, jobID, 25, true)
	if err != nil {
		return nil, err
	}
	p := &planned{ToolPlan: pluginsdk.ToolPlan{
		Target: fmt.Sprintf("job/%d", jobID), TargetKind: kindJob,
		Summary:      fmt.Sprintf("Run job %q (%d) now", j.Settings.Name, jobID),
		Before:       mustJSON(map[string]any{"active_runs": len(active)}),
		After:        mustJSON(map[string]any{"active_runs": len(active) + 1}),
		Diff:         fmt.Sprintf("job/%d: active runs %d -> %d", jobID, len(active), len(active)+1),
		Precondition: "job:" + strconv.FormatInt(jobID, 10) + ":" + settingsDigest[:16],
	}}
	if j.Settings.MaxConcurrentRuns > 0 && len(active) >= j.Settings.MaxConcurrentRuns {
		p.Warnings = append(p.Warnings, fmt.Sprintf("the job already has %d active runs, its maximum, so Databricks queues or skips this run", len(active)))
	}
	return p, nil
}

// failedResults are the run results a repair re-runs.
var failedResults = []string{"FAILED", "TIMEDOUT", "CANCELED", "MAXIMUM_CONCURRENT_RUNS_REACHED", "UPSTREAM_FAILED", "UPSTREAM_CANCELED", "INTERNAL_ERROR"}

func (e *toolEngine) planRun(ctx context.Context, req pluginsdk.ToolRequest) (*planned, error) {
	runID, _ := req.IntParam("run_id")
	r, err := e.getRun(ctx, runID)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(e.config.JobIDs, r.JobID) {
		return nil, fmt.Errorf("run %d belongs to job %d, which is %w: add it to tools.job_ids", runID, r.JobID, ErrOutOfScope)
	}
	target := fmt.Sprintf("jobrun/%d", runID)
	before := mustJSON(map[string]any{"life_cycle_state": r.State.LifeCycleState, "result_state": r.State.ResultState})

	if req.Tool == toolCancelJobRun {
		if !r.active() {
			return nil, fmt.Errorf("run %d has finished (%s), so it is %w", runID, r.State.LifeCycleState, ErrWrongState)
		}
		return &planned{ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindJobRun,
			Summary: fmt.Sprintf("Cancel run %d of job %d, which is %s", runID, r.JobID, r.State.LifeCycleState),
			Before:  before, After: mustJSON(map[string]any{"life_cycle_state": "TERMINATING"}),
			Diff:         fmt.Sprintf("%s: %s -> TERMINATING", target, r.State.LifeCycleState),
			Precondition: fmt.Sprintf("run:%d:%d:active", runID, r.StartTime),
		}}, nil
	}

	if r.active() || !slices.Contains(failedResults, r.State.ResultState) {
		return nil, fmt.Errorf("run %d is %s %s, and only a finished run that failed can be repaired, so it is %w", runID, r.State.LifeCycleState, r.State.ResultState, ErrWrongState)
	}
	var latestRepair int64
	for _, h := range r.RepairHistory {
		if h.Type == "REPAIR" && h.ID > latestRepair {
			latestRepair = h.ID
		}
	}
	var rerun []string
	for _, t := range r.Tasks {
		if t.State.ResultState != "SUCCESS" {
			rerun = append(rerun, t.TaskKey)
		}
	}
	return &planned{
		ToolPlan: pluginsdk.ToolPlan{
			Target: target, TargetKind: kindJobRun,
			Summary: fmt.Sprintf("Repair run %d of job %d, re-running %d failed or skipped tasks", runID, r.JobID, len(rerun)),
			Before:  before, After: mustJSON(map[string]any{"rerun_tasks": rerun}),
			Diff:         fmt.Sprintf("%s: re-run %v", target, rerun),
			Precondition: fmt.Sprintf("run:%d:repair:%d:%s", runID, latestRepair, r.State.ResultState),
		},
		latestRepairID: latestRepair,
	}, nil
}

func (e *toolEngine) planWarehouse(ctx context.Context, req pluginsdk.ToolRequest) (*planned, error) {
	id := req.StringParam("warehouse_id")
	if !slices.Contains(e.config.WarehouseIDs, id) {
		return nil, fmt.Errorf("SQL warehouse %s is %w: add it to tools.warehouse_ids", id, ErrOutOfScope)
	}
	w, err := e.client.getWarehouse(ctx, id)
	if err != nil {
		return nil, err
	}
	want, after, verb := []string{"STOPPED"}, "RUNNING", "Start"
	if req.Tool == toolStopWarehouse {
		want, after, verb = []string{"RUNNING", "STARTING"}, "STOPPED", "Stop"
	}
	if !slices.Contains(want, w.State) {
		return nil, fmt.Errorf("SQL warehouse %s is %s, so it is %w", id, w.State, ErrWrongState)
	}
	target := "warehouse/" + id
	return &planned{ToolPlan: pluginsdk.ToolPlan{
		Target: target, TargetKind: kindWarehouse,
		Summary: fmt.Sprintf("%s SQL warehouse %q (%s)", verb, w.Name, id),
		Before:  mustJSON(map[string]any{"state": w.State}), After: mustJSON(map[string]any{"state": after}),
		Diff:         fmt.Sprintf("%s: %s -> %s", target, w.State, after),
		Precondition: "warehouse:" + id + ":" + w.State,
	}}, nil
}

// pipelineStopped are the states in which a pipeline has no update running.
var pipelineStopped = []string{"IDLE", "FAILED"}

func (e *toolEngine) planPipeline(ctx context.Context, req pluginsdk.ToolRequest) (*planned, error) {
	id := req.StringParam("pipeline_id")
	if !slices.Contains(e.config.PipelineIDs, id) {
		return nil, fmt.Errorf("pipeline %s is %w: add it to tools.pipeline_ids", id, ErrOutOfScope)
	}
	p, err := e.client.getPipeline(ctx, id)
	if err != nil {
		return nil, err
	}
	stopped := slices.Contains(pipelineStopped, p.State)
	target := "pipeline/" + id
	plan := &planned{ToolPlan: pluginsdk.ToolPlan{
		Target: target, TargetKind: kindPipeline,
		Before:       mustJSON(map[string]any{"state": p.State}),
		Precondition: fmt.Sprintf("pipeline:%s:%s:%d", id, p.State, p.LastModified),
	}}
	if req.Tool == toolStartPipelineUpdate {
		if !stopped || p.State == "DELETED" {
			return nil, fmt.Errorf("pipeline %s is %s, and an update starts only on an idle or failed pipeline, so it is %w", id, p.State, ErrWrongState)
		}
		plan.Summary = fmt.Sprintf("Start an incremental update of pipeline %q (%s)", p.Name, id)
		plan.After = mustJSON(map[string]any{"state": "RUNNING"})
		plan.Diff = fmt.Sprintf("%s: %s -> RUNNING", target, p.State)
		if p.Spec.Continuous {
			plan.Warnings = append(plan.Warnings, "the pipeline is continuous, so the update keeps running until it is stopped")
		}
		return plan, nil
	}
	if stopped || p.State == "DELETED" || p.State == "STOPPING" {
		return nil, fmt.Errorf("pipeline %s is %s, so there is no update to stop and it is %w", id, p.State, ErrWrongState)
	}
	plan.Summary = fmt.Sprintf("Stop pipeline %q (%s), which is %s", p.Name, id, p.State)
	plan.After = mustJSON(map[string]any{"state": "IDLE"})
	plan.Diff = fmt.Sprintf("%s: %s -> IDLE", target, p.State)
	return plan, nil
}

// maxErrorText caps the error text of one failed task in get_job_run's output.
const maxErrorText = 2000

// read runs a read tool. Its output holds text the workspace's code writes, such as task errors, so it is marked untrusted.
func (e *toolEngine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolGetJobRun:
		runID, _ := req.IntParam("run_id")
		r, err := e.getRun(ctx, runID)
		if err != nil {
			return nil, err
		}
		tasks := make([]map[string]any, 0, len(r.Tasks))
		for _, t := range r.Tasks {
			task := map[string]any{
				"task_key": t.TaskKey, "run_id": t.RunID,
				"life_cycle_state": t.State.LifeCycleState, "result_state": t.State.ResultState,
				"state_message": t.State.StateMessage,
			}
			if slices.Contains(failedResults, t.State.ResultState) && t.RunID > 0 {
				var out struct {
					Error string `json:"error"`
				}
				if err := e.client.get(ctx, "/api/2.2/jobs/runs/get-output", url.Values{"run_id": {strconv.FormatInt(t.RunID, 10)}}, &out); err != nil {
					return nil, fmt.Errorf("reading the output of task %s: %w", t.TaskKey, err)
				}
				task["error"] = truncate(out.Error, maxErrorText)
			}
			tasks = append(tasks, task)
		}
		output := map[string]any{
			"job_id": r.JobID, "run_id": r.RunID, "run_name": r.RunName,
			"life_cycle_state": r.State.LifeCycleState, "result_state": r.State.ResultState, "state_message": r.State.StateMessage,
			"start_time": millisTime(r.StartTime), "end_time": millisTime(r.EndTime), "run_page_url": r.RunPageURL,
			"tasks": tasks,
		}
		return readResult(fmt.Sprintf("jobrun/%d", runID), kindJobRun, fmt.Sprintf("Run %d of job %d is %s %s", runID, r.JobID, r.State.LifeCycleState, r.State.ResultState), output)
	case toolListJobRuns:
		jobID, _ := req.IntParam("job_id")
		limit := int64(10)
		if n, ok := req.IntParam("limit"); ok {
			limit = n
		}
		runs, err := e.client.listRuns(ctx, jobID, int(limit), false)
		if err != nil {
			return nil, err
		}
		list := make([]map[string]any, 0, len(runs))
		for _, r := range runs {
			list = append(list, map[string]any{
				"run_id": r.RunID, "life_cycle_state": r.State.LifeCycleState, "result_state": r.State.ResultState,
				"state_message": r.State.StateMessage, "start_time": millisTime(r.StartTime), "end_time": millisTime(r.EndTime),
				"trigger": r.Trigger, "run_page_url": r.RunPageURL,
			})
		}
		return readResult(fmt.Sprintf("job/%d", jobID), kindJob, fmt.Sprintf("%d recent runs of job %d", len(list), jobID), map[string]any{"job_id": jobID, "runs": list})
	case toolGetPipelineUpdate:
		id := req.StringParam("pipeline_id")
		if updateID := req.StringParam("update_id"); updateID != "" {
			var out struct {
				Update map[string]any `json:"update"`
			}
			if err := e.client.get(ctx, "/api/2.0/pipelines/"+url.PathEscape(id)+"/updates/"+url.PathEscape(updateID), nil, &out); err != nil {
				return nil, err
			}
			state, _ := out.Update["state"].(string)
			return readResult("pipeline/"+id, kindPipeline, fmt.Sprintf("Update %s of pipeline %s is %s", updateID, id, state), map[string]any{"pipeline_id": id, "update": out.Update})
		}
		p, err := e.client.getPipeline(ctx, id)
		if err != nil {
			return nil, err
		}
		return readResult("pipeline/"+id, kindPipeline, fmt.Sprintf("Pipeline %s is %s", id, p.State), map[string]any{
			"pipeline_id": id, "name": p.Name, "state": p.State, "latest_updates": p.LatestUpdates,
		})
	case toolGetWarehouse:
		id := req.StringParam("warehouse_id")
		var w map[string]any
		if err := e.client.get(ctx, "/api/2.0/sql/warehouses/"+url.PathEscape(id), nil, &w); err != nil {
			return nil, err
		}
		output := map[string]any{"warehouse_id": id}
		for _, key := range []string{"name", "state", "health", "num_clusters", "num_active_sessions", "cluster_size", "min_num_clusters", "max_num_clusters", "auto_stop_mins"} {
			if v, ok := w[key]; ok {
				output[key] = v
			}
		}
		state, _ := w["state"].(string)
		return readResult("warehouse/"+id, kindWarehouse, fmt.Sprintf("SQL warehouse %s is %s", id, state), output)
	}
	return nil, fmt.Errorf("%s is not a read tool", req.Tool)
}

func readResult(target string, kind pluginsdk.TargetKind, summary string, output any) (*pluginsdk.ToolResult, error) {
	data, err := json.Marshal(output)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: summary, Output: data, Untrusted: true}, nil
}

// idempotencyToken binds a run_job to the task run and plan that asked for it, so a retried execute starts no second run. Databricks accepts up to 64 characters.
func idempotencyToken(origin, precondition string) string {
	sum := sha256.Sum256([]byte(origin + "\x00" + precondition))
	return "marmot-" + hex.EncodeToString(sum[:])[:57]
}

func mustJSON(v any) json.RawMessage {
	data, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("encoding %T: %v", v, err))
	}
	return data
}

func millisTime(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return formatMillis(ms)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
