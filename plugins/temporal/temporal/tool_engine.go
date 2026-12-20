package temporal

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	commonpb "go.temporal.io/api/common/v1"
	enumspb "go.temporal.io/api/enums/v1"
	schedulepb "go.temporal.io/api/schedule/v1"
	"go.temporal.io/api/workflowservice/v1"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	defaultListLimit = 20
	// maxPending and maxMessage bound describe_workflow's answer well inside pluginsdk.MaxReadOutputBytes.
	maxPending = 50
	maxMessage = 1024
	maxRecent  = 10
	// scheduleSettle bounds the wait for a schedule to apply a pause or unpause.
	scheduleSettle = 10 * time.Second
)

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	origin string
}

func newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*engine, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an identity or origin that is not printable ASCII without spaces. Temporal records the identity on every change it makes, so the change names the task run.
	c, err := dial(ctx, config, fmt.Sprintf("marmot %s %s", req.Origin, req.Identity))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: config, origin: req.Origin}, nil
}

func (e *engine) close() { _ = e.c.Close() }

// stamp appends the task run to text the plugin writes into Temporal.
func (e *engine) stamp(text string) string {
	text = oneLine(text)
	tag := "[Marmot " + e.origin + "]"
	if text == "" {
		return tag
	}
	return text + " " + tag
}

// readable refuses a namespace outside the catalogued ones when the config names them, so tools read only what the pipeline points at.
func (e *engine) readable(namespace string) error {
	if len(e.config.Namespaces) > 0 && !slices.Contains(e.config.Namespaces, namespace) && !e.config.Tools.writable(namespace) {
		return fmt.Errorf("namespace %s is not one this pipeline catalogs: %w", namespace, ErrOutOfScope)
	}
	return nil
}

func (e *engine) writable(namespace string) error {
	if !e.config.Tools.writable(namespace) {
		return fmt.Errorf("namespace %s is %w: allow it in the tools settings", namespace, ErrOutOfScope)
	}
	return nil
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	target       string
	kind         pluginsdk.TargetKind
	summary      string
	before       any
	after        any
	precondition string
	warnings     []string
	// run makes the change; only Execute calls it.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, err error)
}

// Plan previews a write. Every call it makes is a read.
func (e *engine) Plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its target is still in the state its plan saw. Temporal's pause, unpause, trigger, cancel and terminate calls take no version, so the check is a fresh read just before the write, and cancel and terminate name the planned run so a newer run of the same workflow is never the one stopped.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true)
	if err != nil {
		return nil, err
	}
	if spec.ReadOnly() {
		return e.read(ctx, req)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.precondition != req.Precondition {
		return nil, fmt.Errorf("%s %w (planned at %s, now %s)", p.target, ErrStale, req.Precondition, p.precondition)
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target: p.target, TargetKind: p.kind, Summary: p.summary,
		Before: before, After: after, Undo: undo, Warnings: p.warnings,
	}, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	b, err := json.Marshal(before)
	if err != nil {
		return nil, nil, err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return nil, nil, err
	}
	return b, a, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	namespace := req.StringParam("namespace")
	if err := e.writable(namespace); err != nil {
		return nil, err
	}
	switch req.Tool {
	case toolTriggerSchedule:
		return e.triggerSchedule(ctx, req)
	case toolPauseSchedule:
		return e.setPaused(ctx, req, true)
	case toolUnpauseSchedule:
		return e.setPaused(ctx, req, false)
	case toolCancelWorkflow:
		return e.stopWorkflow(ctx, req, false)
	case toolTerminate:
		if !e.config.Tools.AllowTerminate {
			return nil, ErrTerminateOff
		}
		return e.stopWorkflow(ctx, req, true)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

func (e *engine) schedule(ctx context.Context, namespace, id string) (*workflowservice.DescribeScheduleResponse, error) {
	cctx, cancel := e.c.call(ctx, namespace)
	defer cancel()
	resp, err := e.c.wf.DescribeSchedule(cctx, &workflowservice.DescribeScheduleRequest{Namespace: namespace, ScheduleId: id})
	return resp, describeErr(fmt.Sprintf("describing schedule %s in namespace %s", id, namespace), err)
}

// scheduleState is the precondition for a change to a schedule: whether it is paused and its conflict token, which the server moves on every update.
func scheduleState(resp *workflowservice.DescribeScheduleResponse) string {
	sum := sha256.Sum256(resp.GetConflictToken())
	return fmt.Sprintf("paused=%t;token=%s", resp.GetSchedule().GetState().GetPaused(), hex.EncodeToString(sum[:8]))
}

func (e *engine) patch(ctx context.Context, namespace, id string, p *schedulepb.SchedulePatch) error {
	cctx, cancel := e.c.call(ctx, namespace)
	defer cancel()
	_, err := e.c.wf.PatchSchedule(cctx, &workflowservice.PatchScheduleRequest{
		Namespace: namespace, ScheduleId: id, Patch: p, Identity: e.c.identity, RequestId: newRequestID(),
	})
	return describeErr(fmt.Sprintf("changing schedule %s in namespace %s", id, namespace), err)
}

// newRequestID returns a fresh request ID for one change. Temporal deduplicates changes by it, so two different changes must never share one, such as a pause and its undo made within the same second.
func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// awaitPaused reads a schedule until it shows the paused state asked for, for up to scheduleSettle. The schedule applies a patch asynchronously, so without the wait an undo planned at once could still see the old state.
func (e *engine) awaitPaused(ctx context.Context, namespace, id string, paused bool) bool {
	deadline := time.Now().Add(scheduleSettle)
	for {
		resp, err := e.schedule(ctx, namespace, id)
		if err == nil && resp.GetSchedule().GetState().GetPaused() == paused {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (e *engine) triggerSchedule(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	namespace, id := req.StringParam("namespace"), req.StringParam("schedule_id")
	resp, err := e.schedule(ctx, namespace, id)
	if err != nil {
		return nil, err
	}
	start := resp.GetSchedule().GetAction().GetStartWorkflow()
	p := &prepared{
		target:       "schedule/" + namespace + "/" + id,
		kind:         kindSchedule,
		summary:      fmt.Sprintf("Start workflow type %s on task queue %s now from schedule %s in namespace %s", start.GetWorkflowType().GetName(), start.GetTaskQueue().GetName(), id, namespace),
		before:       map[string]any{"action_count": resp.GetInfo().GetActionCount()},
		after:        map[string]any{"action_count": resp.GetInfo().GetActionCount() + 1},
		precondition: scheduleState(resp),
		warnings:     []string{"The started workflow cannot be unstarted; cancel it to stop it."},
	}
	if resp.GetSchedule().GetState().GetPaused() {
		p.warnings = append(p.warnings, "The schedule is paused; triggering starts the workflow anyway and leaves it paused.")
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		err := e.patch(ctx, namespace, id, &schedulepb.SchedulePatch{TriggerImmediately: &schedulepb.TriggerImmediatelyRequest{}})
		if err != nil {
			return nil, nil, err
		}
		return map[string]any{"triggered": true}, nil, nil
	}
	return p, nil
}

func (e *engine) setPaused(ctx context.Context, req pluginsdk.ToolRequest, pause bool) (*prepared, error) {
	namespace, id := req.StringParam("namespace"), req.StringParam("schedule_id")
	resp, err := e.schedule(ctx, namespace, id)
	if err != nil {
		return nil, err
	}
	state := resp.GetSchedule().GetState()
	if state.GetPaused() == pause {
		word := map[bool]string{true: "paused", false: "not paused"}[pause]
		return nil, fmt.Errorf("schedule %s is already %s: %w", id, word, ErrState)
	}
	notes := e.stamp(req.StringParam("reason"))
	verb, inverse := "Unpause", toolPauseSchedule
	if pause {
		verb, inverse = "Pause", toolUnpauseSchedule
	}
	p := &prepared{
		target:       "schedule/" + namespace + "/" + id,
		kind:         kindSchedule,
		summary:      fmt.Sprintf("%s schedule %s in namespace %s", verb, id, namespace),
		before:       map[string]any{"paused": state.GetPaused(), "notes": state.GetNotes()},
		after:        map[string]any{"paused": pause, "notes": notes},
		precondition: scheduleState(resp),
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		patch := &schedulepb.SchedulePatch{Unpause: notes}
		if pause {
			patch = &schedulepb.SchedulePatch{Pause: notes}
		}
		if err := e.patch(ctx, namespace, id, patch); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: inverse, Params: map[string]any{"namespace": namespace, "schedule_id": id}}
		if !e.awaitPaused(ctx, namespace, id, pause) {
			p.warnings = append(p.warnings, "Temporal accepted the change but had not applied it when last read; it applies within moments.")
		}
		return map[string]any{"paused": pause, "notes": notes}, undo, nil
	}
	return p, nil
}

func (e *engine) execution(ctx context.Context, namespace, workflowID, runID string) (*workflowservice.DescribeWorkflowExecutionResponse, error) {
	cctx, cancel := e.c.call(ctx, namespace)
	defer cancel()
	resp, err := e.c.wf.DescribeWorkflowExecution(cctx, &workflowservice.DescribeWorkflowExecutionRequest{
		Namespace: namespace, Execution: &commonpb.WorkflowExecution{WorkflowId: workflowID, RunId: runID},
	})
	return resp, describeErr(fmt.Sprintf("describing workflow %s in namespace %s", workflowID, namespace), err)
}

func (e *engine) stopWorkflow(ctx context.Context, req pluginsdk.ToolRequest, terminate bool) (*prepared, error) {
	namespace, workflowID := req.StringParam("namespace"), req.StringParam("workflow_id")
	resp, err := e.execution(ctx, namespace, workflowID, req.StringParam("run_id"))
	if err != nil {
		return nil, err
	}
	info := resp.GetWorkflowExecutionInfo()
	runID := info.GetExecution().GetRunId()
	st := executionStatus(info.GetStatus())
	if info.GetStatus() != enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING {
		return nil, fmt.Errorf("workflow %s run %s is %s: %w", workflowID, runID, st, ErrState)
	}
	reason := e.stamp(req.StringParam("reason"))
	verb, to := "Cancel", "cancel_requested"
	if terminate {
		verb, to = "Terminate", "terminated"
	}
	p := &prepared{
		target:       "workflow/" + namespace + "/" + workflowID,
		kind:         kindWorkflow,
		summary:      fmt.Sprintf("%s workflow %s (type %s, run %s) in namespace %s", verb, workflowID, info.GetType().GetName(), runID, namespace),
		before:       map[string]any{"run_id": runID, "status": st},
		after:        map[string]any{"run_id": runID, "status": to, "reason": reason},
		precondition: "run=" + runID + ";status=" + st,
		warnings:     []string{"Temporal cannot undo this."},
	}
	if terminate {
		p.warnings = append(p.warnings, "Terminating runs none of the workflow's cleanup; its activities are abandoned.")
	}
	if n := len(resp.GetPendingChildren()); n > 0 {
		p.warnings = append(p.warnings, fmt.Sprintf("The workflow has %d pending child workflows; their parent close policy decides what happens to them.", n))
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		cctx, cancel := e.c.call(ctx, namespace)
		defer cancel()
		exec := &commonpb.WorkflowExecution{WorkflowId: workflowID, RunId: runID}
		var err error
		if terminate {
			_, err = e.c.wf.TerminateWorkflowExecution(cctx, &workflowservice.TerminateWorkflowExecutionRequest{
				Namespace: namespace, WorkflowExecution: exec, Reason: reason, Identity: e.c.identity,
			})
		} else {
			_, err = e.c.wf.RequestCancelWorkflowExecution(cctx, &workflowservice.RequestCancelWorkflowExecutionRequest{
				Namespace: namespace, WorkflowExecution: exec, Reason: reason, Identity: e.c.identity, RequestId: newRequestID(),
			})
		}
		if err != nil {
			return nil, nil, describeErr(fmt.Sprintf("%s workflow %s in namespace %s", strings.ToLower(verb)+"ing", workflowID, namespace), err)
		}
		return map[string]any{"run_id": runID, "status": to, "reason": reason}, nil, nil
	}
	return p, nil
}

func executionStatus(s enumspb.WorkflowExecutionStatus) string {
	return snake(s.String())
}

func timeIf(t *timestamppb.Timestamp) string {
	if t == nil || t.AsTime().IsZero() || t.AsTime().Unix() <= 0 {
		return ""
	}
	return t.AsTime().UTC().Format(time.RFC3339)
}

func capText(s string) string {
	if len(s) <= maxMessage {
		return s
	}
	cut := maxMessage
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut]
}

// read runs a read tool.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	namespace := req.StringParam("namespace")
	if err := e.readable(namespace); err != nil {
		return nil, err
	}
	var out any
	var target string
	var kind pluginsdk.TargetKind
	var err error
	switch req.Tool {
	case toolDescribeWorkflow:
		target, kind = "workflow/"+namespace+"/"+req.StringParam("workflow_id"), kindWorkflow
		out, err = e.describeWorkflow(ctx, namespace, req.StringParam("workflow_id"), req.StringParam("run_id"))
	case toolListExecutions:
		target, kind = "namespace/"+namespace, kindNamespace
		out, err = e.listExecutions(ctx, req)
	case toolDescribeSchedule:
		target, kind = "schedule/"+namespace+"/"+req.StringParam("schedule_id"), kindSchedule
		out, err = e.describeSchedule(ctx, namespace, req.StringParam("schedule_id"))
	default:
		return nil, fmt.Errorf("unknown tool %q", req.Tool)
	}
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: target, TargetKind: kind, Summary: "Read " + target, Output: data, Untrusted: true}, nil
}

type executionOut struct {
	WorkflowID   string `json:"workflow_id"`
	RunID        string `json:"run_id"`
	WorkflowType string `json:"workflow_type"`
	Status       string `json:"status"`
	TaskQueue    string `json:"task_queue,omitempty"`
	StartTime    string `json:"start_time,omitempty"`
	CloseTime    string `json:"close_time,omitempty"`
}

func (e *engine) describeWorkflow(ctx context.Context, namespace, workflowID, runID string) (any, error) {
	resp, err := e.execution(ctx, namespace, workflowID, runID)
	if err != nil {
		return nil, err
	}
	info := resp.GetWorkflowExecutionInfo()
	type activity struct {
		ActivityID  string `json:"activity_id"`
		Type        string `json:"activity_type"`
		State       string `json:"state"`
		Attempt     int32  `json:"attempt"`
		MaxAttempts int32  `json:"maximum_attempts,omitempty"`
		LastFailure string `json:"last_failure,omitempty"`
	}
	type child struct {
		WorkflowID   string `json:"workflow_id"`
		RunID        string `json:"run_id"`
		WorkflowType string `json:"workflow_type"`
	}
	out := struct {
		executionOut
		ExecutionTime     string     `json:"execution_time,omitempty"`
		HistoryLength     int64      `json:"history_length"`
		ParentWorkflowID  string     `json:"parent_workflow_id,omitempty"`
		ParentRunID       string     `json:"parent_run_id,omitempty"`
		PendingActivities []activity `json:"pending_activities,omitempty"`
		PendingChildren   []child    `json:"pending_children,omitempty"`
		Truncated         bool       `json:"truncated,omitempty"`
	}{
		executionOut:     toExecution(info),
		ExecutionTime:    timeIf(info.GetExecutionTime()),
		HistoryLength:    info.GetHistoryLength(),
		ParentWorkflowID: info.GetParentExecution().GetWorkflowId(),
		ParentRunID:      info.GetParentExecution().GetRunId(),
	}
	for i, a := range resp.GetPendingActivities() {
		if i == maxPending {
			out.Truncated = true
			break
		}
		out.PendingActivities = append(out.PendingActivities, activity{
			ActivityID: a.GetActivityId(), Type: a.GetActivityType().GetName(), State: snake(a.GetState().String()),
			Attempt: a.GetAttempt(), MaxAttempts: a.GetMaximumAttempts(), LastFailure: capText(a.GetLastFailure().GetMessage()),
		})
	}
	for i, c := range resp.GetPendingChildren() {
		if i == maxPending {
			out.Truncated = true
			break
		}
		out.PendingChildren = append(out.PendingChildren, child{WorkflowID: c.GetWorkflowId(), RunID: c.GetRunId(), WorkflowType: c.GetWorkflowTypeName()})
	}
	return out, nil
}

type executionInfo interface {
	GetExecution() *commonpb.WorkflowExecution
	GetType() *commonpb.WorkflowType
	GetStatus() enumspb.WorkflowExecutionStatus
	GetTaskQueue() string
	GetStartTime() *timestamppb.Timestamp
	GetCloseTime() *timestamppb.Timestamp
}

func toExecution(info executionInfo) executionOut {
	return executionOut{
		WorkflowID:   info.GetExecution().GetWorkflowId(),
		RunID:        info.GetExecution().GetRunId(),
		WorkflowType: info.GetType().GetName(),
		Status:       executionStatus(info.GetStatus()),
		TaskQueue:    info.GetTaskQueue(),
		StartTime:    timeIf(info.GetStartTime()),
		CloseTime:    timeIf(info.GetCloseTime()),
	}
}

func (e *engine) listExecutions(ctx context.Context, req pluginsdk.ToolRequest) (any, error) {
	namespace := req.StringParam("namespace")
	limit, ok := req.IntParam("limit")
	if !ok {
		limit = defaultListLimit
	}
	query := "WorkflowType = " + quote(req.StringParam("workflow_type"))
	if s := req.StringParam("status"); s != "" {
		query += " AND ExecutionStatus = " + quote(statusNames[s])
	}
	cctx, cancel := e.c.call(ctx, namespace)
	defer cancel()
	resp, err := e.c.wf.ListWorkflowExecutions(cctx, &workflowservice.ListWorkflowExecutionsRequest{Namespace: namespace, PageSize: int32(limit), Query: query})
	if err != nil {
		return nil, describeErr("listing workflow executions in namespace "+namespace, err)
	}
	executions := make([]executionOut, 0, len(resp.GetExecutions()))
	for i, x := range resp.GetExecutions() {
		if int64(i) == limit {
			break
		}
		executions = append(executions, toExecution(x))
	}
	return map[string]any{"executions": executions, "more": len(resp.GetNextPageToken()) > 0}, nil
}

func (e *engine) describeSchedule(ctx context.Context, namespace, id string) (any, error) {
	resp, err := e.schedule(ctx, namespace, id)
	if err != nil {
		return nil, err
	}
	sched, info := resp.GetSchedule(), resp.GetInfo()
	fires, excludes := scheduleSpec(sched.GetSpec())
	start := sched.GetAction().GetStartWorkflow()
	type action struct {
		ScheduleTime string `json:"schedule_time"`
		ActualTime   string `json:"actual_time,omitempty"`
		WorkflowID   string `json:"workflow_id,omitempty"`
		RunID        string `json:"run_id,omitempty"`
		Status       string `json:"status,omitempty"`
	}
	out := struct {
		ScheduleID       string   `json:"schedule_id"`
		WorkflowType     string   `json:"workflow_type,omitempty"`
		WorkflowID       string   `json:"workflow_id,omitempty"`
		TaskQueue        string   `json:"task_queue,omitempty"`
		Spec             []string `json:"spec,omitempty"`
		Exclude          []string `json:"exclude,omitempty"`
		TimeZone         string   `json:"time_zone,omitempty"`
		Paused           bool     `json:"paused"`
		Notes            string   `json:"notes,omitempty"`
		OverlapPolicy    string   `json:"overlap_policy"`
		ActionCount      int64    `json:"action_count"`
		MissedCatchup    int64    `json:"missed_catchup_window"`
		OverlapSkipped   int64    `json:"overlap_skipped"`
		RecentActions    []action `json:"recent_actions,omitempty"`
		NextActionTimes  []string `json:"next_action_times,omitempty"`
		RunningWorkflows []string `json:"running_workflows,omitempty"`
		InvalidSchedule  string   `json:"invalid_schedule_error,omitempty"`
	}{
		ScheduleID:      id,
		WorkflowType:    start.GetWorkflowType().GetName(),
		WorkflowID:      start.GetWorkflowId(),
		TaskQueue:       start.GetTaskQueue().GetName(),
		Spec:            fires,
		Exclude:         excludes,
		TimeZone:        sched.GetSpec().GetTimezoneName(),
		Paused:          sched.GetState().GetPaused(),
		Notes:           capText(sched.GetState().GetNotes()),
		OverlapPolicy:   overlapPolicy(sched.GetPolicies().GetOverlapPolicy()),
		ActionCount:     info.GetActionCount(),
		MissedCatchup:   info.GetMissedCatchupWindow(),
		OverlapSkipped:  info.GetOverlapSkipped(),
		InvalidSchedule: capText(info.GetInvalidScheduleError()),
	}
	recent := info.GetRecentActions()
	if len(recent) > maxRecent {
		recent = recent[len(recent)-maxRecent:]
	}
	for _, a := range recent {
		out.RecentActions = append(out.RecentActions, action{
			ScheduleTime: timeIf(a.GetScheduleTime()), ActualTime: timeIf(a.GetActualTime()),
			WorkflowID: a.GetStartWorkflowResult().GetWorkflowId(), RunID: a.GetStartWorkflowResult().GetRunId(),
			Status: strings.TrimPrefix(executionStatus(a.GetStartWorkflowStatus()), "unspecified"),
		})
	}
	for i, t := range info.GetFutureActionTimes() {
		if i == maxRecent {
			break
		}
		out.NextActionTimes = append(out.NextActionTimes, timeIf(t))
	}
	for i, w := range info.GetRunningWorkflows() {
		if i == maxPending {
			break
		}
		out.RunningWorkflows = append(out.RunningWorkflows, w.GetWorkflowId())
	}
	return out, nil
}
