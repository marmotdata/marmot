package databricks

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const testOrigin = "task_run:7f3c"

func toolConfig(f *fakeWorkspace) pluginsdk.RawConfig {
	return f.config(map[string]any{"tools": map[string]any{
		"job_ids": []any{1001}, "warehouse_ids": []any{fixtureWarehouse}, "pipeline_ids": []any{fixturePipeline},
	}})
}

func warehouseRoute(state string) route {
	return route{Name: "get warehouse", Method: http.MethodGet, Path: "/api/2.0/sql/warehouses/" + fixtureWarehouse,
		Response: json.RawMessage(`{"id":"` + fixtureWarehouse + `","name":"Shop warehouse","state":"` + state + `","health":{"status":"HEALTHY"},"num_clusters":1,"num_active_sessions":3,"cluster_size":"Small","creator_name":"ada@example.com"}`)}
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	for _, spec := range ToolSpecs() {
		if spec.ReadOnly() {
			assert.Equal(t, pluginsdk.RiskRead, spec.Risk, spec.Name)
			continue
		}
		assert.GreaterOrEqual(t, spec.Risk, pluginsdk.RiskCostly, spec.Name)
		if spec.Reversibility == pluginsdk.ReversibilityReversible {
			assert.NotEmpty(t, spec.Inverse, spec.Name)
		}
	}
}

// stop_warehouse plans against the state it reads, refuses a stale plan, and returns the start that undoes it.
func TestStopWarehouse(t *testing.T) {
	f := newFake(t)
	f.override(warehouseRoute("RUNNING"))
	f.override(route{Name: "stop", Method: http.MethodPost, Path: "/api/2.0/sql/warehouses/" + fixtureWarehouse + "/stop", Response: json.RawMessage(`{}`)})
	s := f.source()
	req := pluginsdk.ToolRequest{Tool: toolStopWarehouse, Origin: testOrigin, Params: map[string]any{"warehouse_id": fixtureWarehouse}}

	plan, err := s.PlanTool(context.Background(), toolConfig(f), req)
	require.NoError(t, err)
	assert.Equal(t, "warehouse:"+fixtureWarehouse+":RUNNING", plan.Precondition)
	assert.Equal(t, "warehouse/"+fixtureWarehouse+": RUNNING -> STOPPED", plan.Diff)
	assert.Empty(t, f.calls(http.MethodPost, "/api/2.0/sql/warehouses/"+fixtureWarehouse+"/stop"), "planning changes nothing")

	req.Precondition = "warehouse:" + fixtureWarehouse + ":STARTING"
	_, err = s.ExecuteTool(context.Background(), toolConfig(f), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.calls(http.MethodPost, "/api/2.0/sql/warehouses/"+fixtureWarehouse+"/stop"))

	req.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), toolConfig(f), req)
	require.NoError(t, err)
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolStartWarehouse, result.Undo.Tool)
	assert.Equal(t, map[string]any{"warehouse_id": fixtureWarehouse}, result.Undo.Params)
	calls := f.calls(http.MethodPost, "/api/2.0/sql/warehouses/"+fixtureWarehouse+"/stop")
	require.Len(t, calls, 1)
	assert.Contains(t, calls[0].Header.Get("User-Agent"), testOrigin)
	f.checkMatched(t)
}

func TestToolsRefuseWhatIsOutOfScopeOrInTheWrongState(t *testing.T) {
	f := newFake(t)
	f.override(warehouseRoute("STOPPED"))
	s := f.source()

	_, err := s.PlanTool(context.Background(), toolConfig(f), pluginsdk.ToolRequest{Tool: toolStopWarehouse, Origin: testOrigin, Params: map[string]any{"warehouse_id": fixtureWarehouse}})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.ErrorContains(t, err, "STOPPED")

	_, err = s.PlanTool(context.Background(), toolConfig(f), pluginsdk.ToolRequest{Tool: toolRunJob, Origin: testOrigin, Params: map[string]any{"job_id": int64(1002)}})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	// With no allow list nothing is in scope.
	reads := len(f.calls(http.MethodGet, "/api/2.0/sql/warehouses/"+fixtureWarehouse))
	_, err = s.PlanTool(context.Background(), f.config(nil), pluginsdk.ToolRequest{Tool: toolStartWarehouse, Origin: testOrigin, Params: map[string]any{"warehouse_id": fixtureWarehouse}})
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.Len(t, f.calls(http.MethodGet, "/api/2.0/sql/warehouses/"+fixtureWarehouse), reads, "an out-of-scope target is not even read")
}

// run_job's precondition covers every setting of the job, so a plan made before someone edited the job does not run.
func TestRunJob(t *testing.T) {
	f := newFake(t)
	jobBody := `{"job_id":1001,"creator_user_name":"ada@example.com","settings":{"name":"load_orders","max_concurrent_runs":1,"tasks":[{"task_key":"load","notebook_task":{"notebook_path":"/Repos/etl/load_orders"}}],"some_new_field":"a"}}`
	f.override(route{Name: "get job", Method: http.MethodGet, Path: "/api/2.2/jobs/get", Query: map[string]string{"job_id": "1001"}, Response: json.RawMessage(jobBody)})
	f.override(route{Name: "active runs", Method: http.MethodGet, Path: "/api/2.2/jobs/runs/list", Query: map[string]string{"job_id": "1001", "limit": "25", "active_only": "true"}, Response: json.RawMessage(`{"has_more":false}`)})
	f.override(route{Name: "run now", Method: http.MethodPost, Path: "/api/2.2/jobs/run-now", Response: json.RawMessage(`{"run_id":5003,"number_in_job":5003}`)})
	s := f.source()
	req := pluginsdk.ToolRequest{Tool: toolRunJob, Origin: testOrigin, Params: map[string]any{"job_id": int64(1001)}}

	plan, err := s.PlanTool(context.Background(), toolConfig(f), req)
	require.NoError(t, err)
	assert.Regexp(t, `^job:1001:[0-9a-f]{16}$`, plan.Precondition)

	f.override(route{Name: "get job", Method: http.MethodGet, Path: "/api/2.2/jobs/get", Query: map[string]string{"job_id": "1001"},
		Response: json.RawMessage(`{"job_id":1001,"creator_user_name":"ada@example.com","settings":{"name":"load_orders","max_concurrent_runs":1,"tasks":[{"task_key":"load","notebook_task":{"notebook_path":"/Repos/etl/load_orders"}}],"some_new_field":"b"}}`)})
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), toolConfig(f), req)
	assert.ErrorIs(t, err, status.Error(codes.FailedPrecondition, ErrStale.Error()))
	assert.Empty(t, f.calls(http.MethodPost, "/api/2.2/jobs/run-now"))

	f.override(route{Name: "get job", Method: http.MethodGet, Path: "/api/2.2/jobs/get", Query: map[string]string{"job_id": "1001"}, Response: json.RawMessage(jobBody)})
	result, err := s.ExecuteTool(context.Background(), toolConfig(f), req)
	require.NoError(t, err)
	assert.Equal(t, "Started run 5003 of job 1001", result.Summary)
	assert.Nil(t, result.Undo)

	calls := f.calls(http.MethodPost, "/api/2.2/jobs/run-now")
	require.Len(t, calls, 1)
	var body map[string]any
	require.NoError(t, json.Unmarshal(calls[0].Body, &body))
	assert.Equal(t, float64(1001), body["job_id"])
	assert.Equal(t, idempotencyToken(testOrigin, plan.Precondition), body["idempotency_token"])
	assert.LessOrEqual(t, len(body["idempotency_token"].(string)), 64)
}

func TestRepairJobRun(t *testing.T) {
	f := newFake(t)
	f.override(route{Name: "get run", Method: http.MethodGet, Path: "/api/2.2/jobs/runs/get", Query: map[string]string{"run_id": "5002", "include_history": "true"},
		Response: json.RawMessage(`{"job_id":1001,"run_id":5002,"state":{"life_cycle_state":"TERMINATED","result_state":"FAILED"},"start_time":1766196000000,
		"tasks":[{"task_key":"load","run_id":6002,"state":{"life_cycle_state":"TERMINATED","result_state":"FAILED"}},{"task_key":"check","run_id":6003,"state":{"life_cycle_state":"TERMINATED","result_state":"SUCCESS"}}],
		"repair_history":[{"type":"ORIGINAL","id":0},{"type":"REPAIR","id":734650698524280}]}`)})
	f.override(route{Name: "repair", Method: http.MethodPost, Path: "/api/2.2/jobs/runs/repair", Response: json.RawMessage(`{"repair_id":734650698524281}`)})
	s := f.source()
	req := pluginsdk.ToolRequest{Tool: toolRepairJobRun, Origin: testOrigin, Params: map[string]any{"run_id": int64(5002)}}

	plan, err := s.PlanTool(context.Background(), toolConfig(f), req)
	require.NoError(t, err)
	assert.Equal(t, "run:5002:repair:734650698524280:FAILED", plan.Precondition)
	assert.JSONEq(t, `{"rerun_tasks":["load"]}`, string(plan.After))

	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), toolConfig(f), req)
	require.NoError(t, err)
	calls := f.calls(http.MethodPost, "/api/2.2/jobs/runs/repair")
	require.Len(t, calls, 1)
	assert.JSONEq(t, `{"run_id":5002,"rerun_all_failed_tasks":true,"latest_repair_id":734650698524280}`, string(calls[0].Body))

	_, err = s.PlanTool(context.Background(), toolConfig(f), pluginsdk.ToolRequest{Tool: toolCancelJobRun, Origin: testOrigin, Params: map[string]any{"run_id": int64(5002)}})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "a finished run cannot be cancelled")
}

func TestStartPipelineUpdateNeverFullRefreshes(t *testing.T) {
	f := newFake(t)
	f.override(route{Name: "start update", Method: http.MethodPost, Path: "/api/2.0/pipelines/" + fixturePipeline + "/updates", Response: json.RawMessage(`{"update_id":"b2c3d4e5-f6a7-4b8c-9d0e-1f2a3b4c5d6e"}`)})
	s := f.source()
	req := pluginsdk.ToolRequest{Tool: toolStartPipelineUpdate, Origin: testOrigin, Params: map[string]any{"pipeline_id": fixturePipeline}}
	plan, err := s.PlanTool(context.Background(), toolConfig(f), req)
	require.NoError(t, err)
	assert.Equal(t, "pipeline:"+fixturePipeline+":IDLE:1767312000000", plan.Precondition)
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), toolConfig(f), req)
	require.NoError(t, err)
	calls := f.calls(http.MethodPost, "/api/2.0/pipelines/"+fixturePipeline+"/updates")
	require.Len(t, calls, 1)
	assert.JSONEq(t, `{"full_refresh":false}`, string(calls[0].Body))

	_, err = s.PlanTool(context.Background(), toolConfig(f), pluginsdk.ToolRequest{Tool: toolStopPipeline, Origin: testOrigin, Params: map[string]any{"pipeline_id": fixturePipeline}})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "an idle pipeline has nothing to stop")
}

// get_job_run reads the run and the error of each failed task, and marks its output untrusted.
func TestGetJobRun(t *testing.T) {
	f := newFake(t)
	f.override(route{Name: "get run", Method: http.MethodGet, Path: "/api/2.2/jobs/runs/get", Query: map[string]string{"run_id": "5002", "include_history": "true"},
		Response: json.RawMessage(`{"job_id":1001,"run_id":5002,"run_name":"load_orders","state":{"life_cycle_state":"TERMINATED","result_state":"FAILED","state_message":"Task load failed"},"start_time":1766196000000,"end_time":1766196300000,
		"tasks":[{"task_key":"load","run_id":6002,"state":{"life_cycle_state":"TERMINATED","result_state":"FAILED"}},{"task_key":"check","run_id":6003,"state":{"life_cycle_state":"TERMINATED","result_state":"SUCCESS"}}]}`)})
	f.override(route{Name: "task output", Method: http.MethodGet, Path: "/api/2.2/jobs/runs/get-output", Query: map[string]string{"run_id": "6002"},
		Response: json.RawMessage(`{"error":"AnalysisException: [TABLE_OR_VIEW_NOT_FOUND] shop.sales.orderz","metadata":{"run_id":6002}}`)})

	result, err := f.source().ExecuteTool(context.Background(), f.config(nil), pluginsdk.ToolRequest{Tool: toolGetJobRun, Origin: testOrigin, Params: map[string]any{"run_id": int64(5002)}})
	require.NoError(t, err, "reads need no allow list")
	assert.True(t, result.Untrusted)
	assert.Equal(t, "Run 5002 of job 1001 is TERMINATED FAILED", result.Summary)
	var out struct {
		StartTime string           `json:"start_time"`
		Tasks     []map[string]any `json:"tasks"`
	}
	require.NoError(t, json.Unmarshal(result.Output, &out))
	assert.Equal(t, "2025-12-20T02:00:00Z", out.StartTime)
	require.Len(t, out.Tasks, 2)
	assert.Equal(t, "AnalysisException: [TABLE_OR_VIEW_NOT_FOUND] shop.sales.orderz", out.Tasks[0]["error"])
	assert.NotContains(t, out.Tasks[1], "error")
	assert.Len(t, f.calls(http.MethodGet, "/api/2.2/jobs/runs/get-output"), 1)
	f.checkMatched(t)
}

func TestGetWarehouse(t *testing.T) {
	f := newFake(t)
	f.override(warehouseRoute("RUNNING"))
	result, err := f.source().ExecuteTool(context.Background(), f.config(nil), pluginsdk.ToolRequest{Tool: toolGetWarehouse, Origin: testOrigin, Params: map[string]any{"warehouse_id": fixtureWarehouse}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"warehouse_id":"`+fixtureWarehouse+`","name":"Shop warehouse","state":"RUNNING","health":{"status":"HEALTHY"},"num_clusters":1,"num_active_sessions":3,"cluster_size":"Small"}`, string(result.Output))
}

func TestTruncateKeepsValidUTF8(t *testing.T) {
	assert.Equal(t, "ab", truncate("abé", 3))
	assert.Equal(t, "abc", truncate("abc", 3))
}
