package dataform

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

const origin = "task_run:5e1f0000-0000-4000-8000-000000000001"

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin}
}

func toolsConfig() pluginsdk.RawConfig {
	return baseConfig(map[string]any{"tools": map[string]any{"workflow_configs": []string{"analytics/nightly"}}})
}

func withInvocations(f *fake, invs ...any) {
	f.set("GET /v1/"+testRepo+"/workflowInvocations", map[string]any{"workflowInvocations": invs})
}

func invocation(id, wc, state, start, end string) map[string]any {
	m := map[string]any{"name": testRepo + "/workflowInvocations/" + id, "state": state, "resolvedCompilationResult": testCR,
		"invocationTiming": map[string]any{"startTime": start}}
	if end != "" {
		m["invocationTiming"].(map[string]any)["endTime"] = end
	}
	if wc != "" {
		m["workflowConfig"] = testRepo + "/workflowConfigs/" + wc
	}
	return m
}

func withWorkflowGets(f *fake) {
	f.set("GET /v1/"+testRepo+"/workflowConfigs/nightly", map[string]any{
		"name": testRepo + "/workflowConfigs/nightly", "releaseConfig": testRepo + "/releaseConfigs/production",
		"invocationConfig": map[string]any{"includedTags": []any{"daily"}},
	})
	f.set("GET /v1/"+testRepo+"/workflowConfigs/hourly", map[string]any{"name": testRepo + "/workflowConfigs/hourly", "releaseConfig": testRepo + "/releaseConfigs/production"})
	f.set("GET /v1/"+testRepo+"/releaseConfigs/production", map[string]any{"name": testRepo + "/releaseConfigs/production", "releaseCompilationResult": testCR})
}

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	byName := map[string]pluginsdk.ToolSpec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	for _, read := range []string{toolGetInvocation, toolListInvocations, toolInvocationActions} {
		assert.True(t, byName[read].ReadOnly(), read)
	}
	for _, write := range []string{toolRunWorkflow, toolCancelInvocation} {
		assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[write].Reversibility, write)
		assert.Equal(t, pluginsdk.RiskCostly, byName[write].Risk, write)
	}
	// An ID cannot carry a path.
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolGetInvocation, map[string]any{"repository": "analytics", "invocation": "../workflowConfigs/x"}), true)
	assert.Error(t, err)
}

func TestGetInvocation(t *testing.T) {
	f := newFake(t)
	f.set("GET /v1/"+testRepo+"/workflowInvocations/inv-1", invocation("inv-1", "nightly", "FAILED", "2026-12-19T02:00:00Z", "2026-12-19T02:05:00Z"))
	res, err := f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolGetInvocation, map[string]any{"repository": "analytics", "invocation": "inv-1"}))
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, map[string]any{"invocation": "inv-1", "state": "FAILED", "workflow_config": "nightly", "start_time": "2026-12-19T02:00:00Z", "end_time": "2026-12-19T02:05:00Z", "compilation_result": "prod-1"}, out)

	_, err = f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolGetInvocation, map[string]any{"repository": "analytics", "invocation": "missing"}))
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestListInvocations(t *testing.T) {
	f := newFake(t)
	withInvocations(f,
		invocation("a", "nightly", "SUCCEEDED", "2026-12-17T02:00:00Z", "2026-12-17T02:04:00Z"),
		invocation("b", "hourly", "SUCCEEDED", "2026-12-19T01:15:00Z", "2026-12-19T01:16:00Z"),
		invocation("c", "nightly", "FAILED", "2026-12-19T02:00:00Z", "2026-12-19T02:05:00Z"),
		invocation("d", "nightly", "SUCCEEDED", "2026-12-18T02:00:00Z", "2026-12-18T02:04:00Z"),
	)
	res, err := f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolListInvocations, map[string]any{"repository": "analytics", "workflow_config": "nightly", "limit": int64(2)}))
	require.NoError(t, err)
	var out struct {
		Invocations []map[string]any `json:"invocations"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Invocations, 2)
	assert.Equal(t, "c", out.Invocations[0]["invocation"])
	assert.Equal(t, "d", out.Invocations[1]["invocation"])
}

func TestInvocationActions(t *testing.T) {
	f := newFake(t)
	f.set("GET /v1/"+testRepo+"/workflowInvocations/inv-1:query", map[string]any{"workflowInvocationActions": []any{
		map[string]any{"target": tgt(testProject, "staging", "stg_orders"), "state": "SUCCEEDED"},
		map[string]any{"target": tgt(testProject, "marts", "fct_orders"), "state": "FAILED", "failureReason": "Query error: division by zero", "bigqueryAction": map[string]any{"jobId": "job_123"}},
		map[string]any{"target": tgt(testProject, "marts", "orders_v"), "state": "SKIPPED"},
	}})
	res, err := f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolInvocationActions, map[string]any{"repository": "analytics", "invocation": "inv-1"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, map[string]any{"SUCCEEDED": 1.0, "FAILED": 1.0, "SKIPPED": 1.0}, out["by_state"])
	assert.Equal(t, []any{map[string]any{"target": "acme-analytics.marts.fct_orders", "failure_reason": "Query error: division by zero", "bigquery_job_id": "job_123"}}, out["failed"])
	assert.Equal(t, false, out["truncated"])
}

func TestRunWorkflowConfig(t *testing.T) {
	f := newFake(t)
	withWorkflowGets(f)
	withInvocations(f, invocation("old", "nightly", "SUCCEEDED", "2026-12-18T02:00:00Z", "2026-12-18T02:04:00Z"))
	f.set("POST /v1/"+testRepo+"/workflowInvocations", invocation("new", "nightly", "RUNNING", "2026-12-19T10:00:00Z", ""))
	req := toolReq(toolRunWorkflow, map[string]any{"repository": "analytics", "workflow_config": "nightly"})

	plan, err := f.source().PlanTool(context.Background(), toolsConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, kindWorkflowConfig, plan.TargetKind)
	assert.Contains(t, plan.Summary, "prod-1")
	assert.Zero(t, f.count("POST /v1/"+testRepo+"/workflowInvocations"), "planning changes nothing")

	req.Precondition = plan.Precondition
	res, err := f.source().ExecuteTool(context.Background(), toolsConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, 1, f.count("POST /v1/"+testRepo+"/workflowInvocations"))
	assert.JSONEq(t, `{"workflowConfig":"`+testRepo+`/workflowConfigs/nightly"}`, f.bodies["POST /v1/"+testRepo+"/workflowInvocations"])
	assert.JSONEq(t, `{"invocation":"new","state":"RUNNING","compilation_result":"prod-1"}`, string(res.After))

	// Once it runs, a second execute of the same plan is stale, not a second run.
	withInvocations(f, invocation("new", "nightly", "RUNNING", "2026-12-19T10:00:00Z", ""))
	_, err = f.source().ExecuteTool(context.Background(), toolsConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, 1, f.count("POST /v1/"+testRepo+"/workflowInvocations"))
}

func TestRunWorkflowConfigRefusals(t *testing.T) {
	f := newFake(t)
	withWorkflowGets(f)
	withInvocations(f)
	src := f.source()

	// Not in the allow-list, or no allow-list at all.
	_, err := src.PlanTool(context.Background(), toolsConfig(), toolReq(toolRunWorkflow, map[string]any{"repository": "analytics", "workflow_config": "hourly"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = src.PlanTool(context.Background(), baseConfig(nil), toolReq(toolRunWorkflow, map[string]any{"repository": "analytics", "workflow_config": "nightly"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	// Already running.
	withInvocations(f, invocation("live", "nightly", "RUNNING", "2026-12-19T10:00:00Z", ""))
	_, err = src.PlanTool(context.Background(), toolsConfig(), toolReq(toolRunWorkflow, map[string]any{"repository": "analytics", "workflow_config": "nightly"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	// Nothing released.
	withInvocations(f)
	f.set("GET /v1/"+testRepo+"/releaseConfigs/production", map[string]any{"name": testRepo + "/releaseConfigs/production"})
	_, err = src.PlanTool(context.Background(), toolsConfig(), toolReq(toolRunWorkflow, map[string]any{"repository": "analytics", "workflow_config": "nightly"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	// A plan whose release moved on is stale.
	f.set("GET /v1/"+testRepo+"/releaseConfigs/production", map[string]any{"name": testRepo + "/releaseConfigs/production", "releaseCompilationResult": testCR})
	req := toolReq(toolRunWorkflow, map[string]any{"repository": "analytics", "workflow_config": "nightly"})
	plan, err := src.PlanTool(context.Background(), toolsConfig(), req)
	require.NoError(t, err)
	f.set("GET /v1/"+testRepo+"/releaseConfigs/production", map[string]any{"name": testRepo + "/releaseConfigs/production", "releaseCompilationResult": testRepo + "/compilationResults/prod-2"})
	req.Precondition = plan.Precondition
	_, err = src.ExecuteTool(context.Background(), toolsConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Zero(t, f.count("POST /v1/"+testRepo+"/workflowInvocations"))
}

func TestCancelInvocation(t *testing.T) {
	f := newFake(t)
	f.set("GET /v1/"+testRepo+"/workflowInvocations/live", invocation("live", "nightly", "RUNNING", "2026-12-19T10:00:00Z", ""))
	f.set("POST /v1/"+testRepo+"/workflowInvocations/live:cancel", map[string]any{})
	req := toolReq(toolCancelInvocation, map[string]any{"repository": "analytics", "invocation": "live"})
	plan, err := f.source().PlanTool(context.Background(), toolsConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, "- state: RUNNING\n+ state: CANCELING\n", plan.Diff)
	req.Precondition = plan.Precondition
	_, err = f.source().ExecuteTool(context.Background(), toolsConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, 1, f.count("POST /v1/"+testRepo+"/workflowInvocations/live:cancel"))

	// Finished, or of a workflow config tools may not touch.
	f.set("GET /v1/"+testRepo+"/workflowInvocations/done", invocation("done", "nightly", "SUCCEEDED", "2026-12-19T10:00:00Z", "2026-12-19T10:01:00Z"))
	_, err = f.source().PlanTool(context.Background(), toolsConfig(), toolReq(toolCancelInvocation, map[string]any{"repository": "analytics", "invocation": "done"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	f.set("GET /v1/"+testRepo+"/workflowInvocations/other", invocation("other", "hourly", "RUNNING", "2026-12-19T10:00:00Z", ""))
	_, err = f.source().PlanTool(context.Background(), toolsConfig(), toolReq(toolCancelInvocation, map[string]any{"repository": "analytics", "invocation": "other"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	f.set("GET /v1/"+testRepo+"/workflowInvocations/adhoc", invocation("adhoc", "", "RUNNING", "2026-12-19T10:00:00Z", ""))
	_, err = f.source().PlanTool(context.Background(), toolsConfig(), toolReq(toolCancelInvocation, map[string]any{"repository": "analytics", "invocation": "adhoc"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}
