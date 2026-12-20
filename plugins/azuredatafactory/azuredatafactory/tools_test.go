package azuredatafactory

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testOrigin = "task_run:0f2d"

func toolConfig() pluginsdk.RawConfig {
	return secretConfig(map[string]any{"tools": map[string]any{"factories": []any{testRG + "/" + testFactory}}})
}

func toolReq(tool string, extra map[string]any) pluginsdk.ToolRequest {
	params := map[string]any{"resource_group": testRG, "factory": testFactory}
	for k, v := range extra {
		params[k] = v
	}
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: testOrigin}
}

func code(err error) codes.Code { return status.Code(err) }

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	for _, spec := range ToolSpecs() {
		switch spec.Name {
		case toolGetRun, toolListRuns, toolActivityRuns:
			assert.True(t, spec.ReadOnly(), spec.Name)
		case toolRunPipeline, toolCancelRun:
			assert.Equal(t, pluginsdk.ReversibilityIrreversible, spec.Reversibility, spec.Name)
			assert.Equal(t, pluginsdk.RiskCostly, spec.Risk, spec.Name)
		case toolStartTrigger, toolStopTrigger:
			assert.Equal(t, pluginsdk.ReversibilityReversible, spec.Reversibility, spec.Name)
			assert.Equal(t, pluginsdk.RiskBounded, spec.Risk, spec.Name)
		default:
			t.Errorf("tool %s is not covered", spec.Name)
		}
	}
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestReadPipelineRun(t *testing.T) {
	f := newFake(t)
	// Reads need no tools.factories entry.
	result, err := f.source().ExecuteTool(context.Background(), secretConfig(nil), toolReq(toolGetRun, map[string]any{"run_id": testRun}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	var out pipelineRun
	require.NoError(t, json.Unmarshal(result.Output, &out))
	assert.Equal(t, runStatusRunning, out.Status)
	assert.Nil(t, out.Parameters, "run parameters may hold secure values and are left out")
	assert.NotContains(t, string(result.Output), "hunter2")
	assert.Contains(t, f.agents, "marmot-plugin-azuredatafactory ("+testOrigin+")", "the run is stamped on every call")
}

func TestListPipelineRuns(t *testing.T) {
	f := newFake(t)
	for i := 0; i < 5; i++ {
		f.runs = append(f.runs, pipelineRun{RunID: testRun, PipelineName: "load_orders", Status: "Succeeded", Parameters: map[string]string{"api_key": "hunter2"}})
	}
	s := f.source()
	s.now = func() time.Time { return time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC) }
	result, err := s.ExecuteTool(context.Background(), secretConfig(nil), toolReq(toolListRuns, map[string]any{"pipeline": "load_orders", "days": int64(2), "top": int64(3)}))
	require.NoError(t, err)
	var out struct {
		Runs []pipelineRun `json:"runs"`
		More bool          `json:"more"`
	}
	require.NoError(t, json.Unmarshal(result.Output, &out))
	assert.Len(t, out.Runs, 3)
	assert.True(t, out.More)
	assert.NotContains(t, string(result.Output), "hunter2")
	bodies := f.bodies["POST "+factoryBase+"/queryPipelineRuns"]
	require.Len(t, bodies, 1)
	assert.JSONEq(t, `{"lastUpdatedAfter":"2026-12-18T09:00:00.000Z","lastUpdatedBefore":"2026-12-20T09:01:00.000Z","filters":[{"operand":"PipelineName","operator":"Equals","values":["load_orders"]}],"orderBy":[{"orderBy":"RunStart","order":"DESC"}]}`, bodies[0])
}

func TestListActivityRunsLeavesOutInputsAndOutputs(t *testing.T) {
	f := newFake(t)
	result, err := f.source().ExecuteTool(context.Background(), secretConfig(nil), toolReq(toolActivityRuns, map[string]any{"run_id": testRun}))
	require.NoError(t, err)
	assert.True(t, result.Untrusted)
	assert.NotContains(t, string(result.Output), "leaked")
	assert.NotContains(t, string(result.Output), "sqlReaderQuery")
	var out struct {
		ActivityRuns []activityRun `json:"activity_runs"`
	}
	require.NoError(t, json.Unmarshal(result.Output, &out))
	require.Len(t, out.ActivityRuns, 2)
	assert.Nil(t, out.ActivityRuns[0].Error, "an empty error is dropped")
	assert.Equal(t, "2200", out.ActivityRuns[1].Error.ErrorCode)
	bodies := f.bodies["POST "+factoryBase+"/pipelineruns/"+testRun+"/queryActivityruns"]
	require.Len(t, bodies, 1)
	assert.Contains(t, bodies[0], `"lastUpdatedAfter":"2026-12-20T07:00:00.000Z"`, "the window starts an hour before the run")
}

func TestRunPipelinePlansThenRunsOnTheStateItSaw(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := toolReq(toolRunPipeline, map[string]any{"pipeline": "load_orders", "parameters": `{"run_date":"2026-12-19","batch_size":500,"ratio":0.25,"full":true,"regions":["eu"],"options":{"a":1},"api_key":"hunter2"}`})

	plan, err := s.PlanTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Empty(t, f.createRuns, "a plan changes nothing")
	assert.NotEmpty(t, plan.Warnings)
	assert.NotContains(t, string(plan.After), "hunter2", "a SecureString value is masked in the plan")

	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	require.Len(t, f.createRuns, 1)
	assert.Equal(t, map[string]any{"run_date": "2026-12-19", "batch_size": float64(500), "ratio": 0.25, "full": true, "regions": []any{"eu"}, "options": map[string]any{"a": float64(1)}, "api_key": "hunter2"}, f.createRuns[0])
	assert.JSONEq(t, `{"run_id":"`+testChildRun+`"}`, string(result.After))
	assert.Nil(t, result.Undo)

	// The pipeline was published again after the plan: the run is refused.
	f.pipelineEtag = "changed"
	_, err = s.ExecuteTool(context.Background(), toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Len(t, f.createRuns, 1)
}

func TestRunPipelineChecksParameterTypes(t *testing.T) {
	f := newFake(t)
	for name, params := range map[string]string{
		"undeclared":       `{"run_date":"x","nope":1}`,
		"string as int":    `{"run_date":"x","batch_size":"500"}`,
		"fraction as int":  `{"run_date":"x","batch_size":1.5}`,
		"bool as string":   `{"run_date":"x","full":"true"}`,
		"array as object":  `{"run_date":"x","regions":{}}`,
		"missing required": `{"batch_size":1}`,
		"not an object":    `["run_date"]`,
		"two values":       `{"run_date":"x"} {}`,
		"string as number": `{"run_date":5}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := f.source().PlanTool(context.Background(), toolConfig(), toolReq(toolRunPipeline, map[string]any{"pipeline": "load_orders", "parameters": params}))
			assert.Equal(t, codes.InvalidArgument, code(err), "%v", err)
		})
	}
	assert.Empty(t, f.createRuns)
}

func TestWritesStayInTheToolsScope(t *testing.T) {
	f := newFake(t)
	for _, req := range []pluginsdk.ToolRequest{
		toolReq(toolRunPipeline, map[string]any{"pipeline": "load_orders", "parameters": `{"run_date":"x"}`}),
		toolReq(toolCancelRun, map[string]any{"run_id": testRun}),
		toolReq(toolStopTrigger, map[string]any{"trigger": "daily"}),
	} {
		_, err := f.source().PlanTool(context.Background(), secretConfig(nil), req)
		assert.Equal(t, codes.PermissionDenied, code(err), req.Tool)
	}
	assert.Empty(t, f.requests, "nothing is read for a factory out of scope")
}

func TestCancelRun(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := toolReq(toolCancelRun, map[string]any{"run_id": testRun, "recursive": true})
	plan, err := s.PlanTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Empty(t, f.cancels)
	req.Precondition = plan.Precondition

	// The run finished between plan and execute.
	f.run.Status = "Succeeded"
	_, err = s.ExecuteTool(context.Background(), toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.cancels)

	f.run.Status = runStatusRunning
	result, err := s.ExecuteTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"isRecursive=true"}, f.cancels)
	assert.Nil(t, result.Undo)
}

func TestStopAndStartTriggerUndoEachOther(t *testing.T) {
	f := newFake(t)
	s := f.source()
	req := toolReq(toolStopTrigger, map[string]any{"trigger": "daily"})
	plan, err := s.PlanTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Contains(t, plan.Diff, "+ runtime_state: Stopped")
	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"stop"}, f.triggerCalls)
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolStartTrigger, result.Undo.Tool)

	f.triggerState, f.triggerEtag = triggerStopped, "after-stop"
	undo := toolReq(result.Undo.Tool, result.Undo.Params)
	plan, err = s.PlanTool(context.Background(), toolConfig(), undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), toolConfig(), undo)
	require.NoError(t, err)
	assert.Equal(t, []string{"stop", "start"}, f.triggerCalls)

	// Already started: nothing to do.
	f.triggerState = triggerStarted
	_, err = s.PlanTool(context.Background(), toolConfig(), toolReq(toolStartTrigger, map[string]any{"trigger": "daily"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestToolErrorsMapToCodes(t *testing.T) {
	f := newFake(t)
	_, err := f.source().PlanTool(context.Background(), toolConfig(), toolReq(toolRunPipeline, map[string]any{"pipeline": "missing"}))
	assert.Equal(t, codes.NotFound, code(err))
	f.failPath = factoryBase + "/pipelineruns/" + testRun
	_, err = f.source().ExecuteTool(context.Background(), secretConfig(nil), toolReq(toolGetRun, map[string]any{"run_id": testRun}))
	assert.Equal(t, codes.PermissionDenied, code(err))
}
