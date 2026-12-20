package temporal

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const origin = "task_run:3f6c1f2a-0000-0000-0000-000000000001"

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: origin}
}

// planAndExecute plans a write, then executes it with the plan's precondition, each through a Source of its own as the host does.
func planAndExecute(t *testing.T, raw pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult, error) {
	t.Helper()
	plan, err := (&Source{}).PlanTool(context.Background(), raw, req)
	if err != nil {
		return nil, nil, err
	}
	req.Precondition = plan.Precondition
	res, err := (&Source{}).ExecuteTool(context.Background(), raw, req)
	return plan, res, err
}

func toolsConfig(f *fakeTemporal, t *testing.T, kv ...any) pluginsdk.RawConfig {
	return with(f.start(t), append([]any{"namespaces", []any{"orders"}, "tools", map[string]any{"namespaces": []any{"orders"}}}, kv...)...)
}

func TestManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	risk := map[string]pluginsdk.RiskTier{}
	for _, s := range ToolSpecs() {
		risk[s.Name] = s.Risk
	}
	assert.Equal(t, pluginsdk.RiskDestructive, risk[toolTerminate])
	assert.Equal(t, pluginsdk.RiskCostly, risk[toolCancelWorkflow])
	assert.Equal(t, pluginsdk.RiskCostly, risk[toolTriggerSchedule])
	assert.Equal(t, pluginsdk.RiskBounded, risk[toolPauseSchedule])
	assert.Equal(t, pluginsdk.RiskRead, risk[toolDescribeWorkflow])
}

func TestPauseAndUndo(t *testing.T) {
	f, _ := seeded()
	raw := toolsConfig(f, t)
	plan, res, err := planAndExecute(t, raw, toolReq(toolPauseSchedule, map[string]any{"namespace": "orders", "schedule_id": "nightly", "reason": "upstream outage"}))
	require.NoError(t, err)
	assert.Equal(t, "Pause schedule nightly in namespace orders", plan.Summary)
	assert.JSONEq(t, `{"paused":false,"notes":""}`, string(plan.Before))
	notes := "upstream outage [Marmot " + origin + "]"
	assert.JSONEq(t, `{"paused":true,"notes":"`+notes+`"}`, string(plan.After))

	require.Len(t, f.patches, 1)
	assert.Equal(t, notes, f.patches[0].GetPatch().GetPause())
	assert.Equal(t, "marmot "+origin+" user:alice@example.com", f.patches[0].GetIdentity())
	assert.NotEmpty(t, f.patches[0].GetRequestId())
	assert.Empty(t, res.Warnings)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolUnpauseSchedule, res.Undo.Tool)

	// Pausing again is refused: it is already paused.
	_, err = (&Source{}).PlanTool(context.Background(), raw, toolReq(toolPauseSchedule, map[string]any{"namespace": "orders", "schedule_id": "nightly"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	_, _, err = planAndExecute(t, raw, toolReq(res.Undo.Tool, res.Undo.Params))
	require.NoError(t, err)
	require.Len(t, f.patches, 2)
	assert.Equal(t, "[Marmot "+origin+"]", f.patches[1].GetPatch().GetUnpause())
	assert.NotEqual(t, f.patches[0].GetRequestId(), f.patches[1].GetRequestId(), "a pause and its undo must not be deduplicated as one request")
	assert.False(t, f.schedules["orders/nightly"].GetSchedule().GetState().GetPaused())
}

func TestStalePlanIsRefused(t *testing.T) {
	f, _ := seeded()
	raw := toolsConfig(f, t)
	req := toolReq(toolTriggerSchedule, map[string]any{"namespace": "orders", "schedule_id": "nightly"})
	plan, err := (&Source{}).PlanTool(context.Background(), raw, req)
	require.NoError(t, err)
	assert.Contains(t, plan.Summary, "OrdersETL")

	// Someone else changes the schedule between plan and execute.
	f.schedules["orders/nightly"].ConflictToken = []byte("t2")
	req.Precondition = plan.Precondition
	_, err = (&Source{}).ExecuteTool(context.Background(), raw, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.patches)

	req.Precondition = ""
	plan, err = (&Source{}).PlanTool(context.Background(), raw, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	res, err := (&Source{}).ExecuteTool(context.Background(), raw, req)
	require.NoError(t, err)
	assert.Nil(t, res.Undo)
	require.Len(t, f.patches, 1)
	assert.NotNil(t, f.patches[0].GetPatch().GetTriggerImmediately())
}

func TestCancelAndTerminate(t *testing.T) {
	f, _ := seeded()
	raw := toolsConfig(f, t)
	params := map[string]any{"namespace": "orders", "workflow_id": "inv-1", "reason": "stuck"}

	plan, _, err := planAndExecute(t, raw, toolReq(toolCancelWorkflow, params))
	require.NoError(t, err)
	assert.Equal(t, "run=r3;status=running", plan.Precondition)
	require.Len(t, f.cancels, 1)
	assert.Equal(t, "r3", f.cancels[0].GetWorkflowExecution().GetRunId(), "the planned run is named, never just the workflow ID")
	assert.Equal(t, "stuck [Marmot "+origin+"]", f.cancels[0].GetReason())

	// Off unless the runner allows it.
	_, err = (&Source{}).PlanTool(context.Background(), raw, toolReq(toolTerminate, params))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Empty(t, f.terms)

	allowed := with(raw, "tools", map[string]any{"namespaces": []any{"orders"}, "allow_terminate": true})
	plan, _, err = planAndExecute(t, allowed, toolReq(toolTerminate, params))
	require.NoError(t, err)
	assert.Len(t, plan.Warnings, 2)
	require.Len(t, f.terms, 1)
	assert.Equal(t, "r3", f.terms[0].GetWorkflowExecution().GetRunId())

	// A closed workflow cannot be cancelled.
	_, err = (&Source{}).PlanTool(context.Background(), raw, toolReq(toolCancelWorkflow, map[string]any{"namespace": "orders", "workflow_id": "etl-1", "reason": "x"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestWritesNeedAnAllowedNamespace(t *testing.T) {
	f, _ := seeded()
	raw := with(f.start(t), "namespaces", []any{"orders"})
	_, err := (&Source{}).PlanTool(context.Background(), raw, toolReq(toolPauseSchedule, map[string]any{"namespace": "orders", "schedule_id": "nightly"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Empty(t, f.patches)

	// Reads need no tools entry, only a catalogued namespace.
	res, err := (&Source{}).ExecuteTool(context.Background(), raw, toolReq(toolDescribeSchedule, map[string]any{"namespace": "orders", "schedule_id": "nightly"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	_, err = (&Source{}).ExecuteTool(context.Background(), raw, toolReq(toolDescribeSchedule, map[string]any{"namespace": "billing", "schedule_id": "nightly"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestReadTools(t *testing.T) {
	f, _ := seeded()
	raw := toolsConfig(f, t)

	res, err := (&Source{}).ExecuteTool(context.Background(), raw, toolReq(toolDescribeWorkflow, map[string]any{"namespace": "orders", "workflow_id": "inv-1"}))
	require.NoError(t, err)
	var wf map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &wf))
	assert.Equal(t, "running", wf["status"])
	assert.Equal(t, "billing", wf["task_queue"])
	assert.Equal(t, []any{map[string]any{"activity_id": "1", "activity_type": "Charge", "state": "scheduled", "attempt": float64(3)}}, wf["pending_activities"])

	res, err = (&Source{}).ExecuteTool(context.Background(), raw, toolReq(toolListExecutions, map[string]any{"namespace": "orders", "workflow_type": "OrdersETL", "status": "failed", "limit": 5}))
	require.NoError(t, err)
	assert.Contains(t, f.queries, "WorkflowType = 'OrdersETL' AND ExecutionStatus = 'Failed'")
	var list struct {
		Executions []executionOut `json:"executions"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &list))
	require.Len(t, list.Executions, 1)
	assert.Equal(t, "etl-2", list.Executions[0].WorkflowID)
	assert.Equal(t, "failed", list.Executions[0].Status)

	res, err = (&Source{}).ExecuteTool(context.Background(), raw, toolReq(toolDescribeSchedule, map[string]any{"namespace": "orders", "schedule_id": "nightly"}))
	require.NoError(t, err)
	var sched map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &sched))
	assert.Equal(t, []any{"0 6 * * *"}, sched["spec"])
	assert.Equal(t, "buffer_one", sched["overlap_policy"])
	assert.Equal(t, float64(4), sched["action_count"])

	// A read is never planned.
	_, err = (&Source{}).PlanTool(context.Background(), raw, toolReq(toolDescribeSchedule, map[string]any{"namespace": "orders", "schedule_id": "nightly"}))
	assert.Error(t, err)
}
