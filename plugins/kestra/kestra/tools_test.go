package kestra

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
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

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	byName := map[string]pluginsdk.ToolSpec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	for _, read := range []string{toolGetExecution, toolListExecutions, toolExecutionLogs} {
		assert.True(t, byName[read].ReadOnly(), read)
	}
	assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[toolTriggerExecution].Reversibility)
	assert.Equal(t, pluginsdk.RiskCostly, byName[toolTriggerExecution].Risk)
	assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[toolKillExecution].Reversibility)
	assert.Equal(t, pluginsdk.RiskCostly, byName[toolKillExecution].Risk)
	assert.Equal(t, pluginsdk.ReversibilitySelfHealing, byName[toolRestartExecution].Reversibility)
	assert.Equal(t, toolEnableFlow, byName[toolDisableFlow].Inverse)
	assert.Equal(t, toolDisableFlow, byName[toolEnableFlow].Inverse)
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))

	// IDs cannot carry a path.
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolGetExecution, map[string]any{"execution_id": "../flows"}), true)
	assert.Error(t, err)
	_, err = pluginsdk.CheckToolRequest(specs, toolReq(toolDisableFlow, map[string]any{"namespace": "a/b", "flow_id": "x"}), false)
	assert.Error(t, err)
}

func runningExecution(id, state string) map[string]any {
	return map[string]any{
		"id": id, "namespace": "marmot.ops", "flowId": "slow", "flowRevision": 1,
		"state":       map[string]any{"current": state, "histories": []any{map[string]any{"state": "CREATED"}, map[string]any{"state": state}}, "startDate": "2026-12-20T10:00:00Z"},
		"labels":      []any{map[string]any{"key": "team", "value": "ops"}},
		"inputs":      map[string]any{"should_fail": true},
		"taskRunList": []any{map[string]any{"id": "tr1", "taskId": "wait", "state": map[string]any{"current": state, "startDate": "2026-12-20T10:00:01Z"}, "attempts": []any{map[string]any{}}}},
	}
}

func TestReadExecution(t *testing.T) {
	f := newFake(t)
	f.set("GET /api/v1/main/executions/ex1", runningExecution("ex1", "RUNNING"))
	res, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolGetExecution, map[string]any{"execution_id": "ex1"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "RUNNING", out["state"])
	assert.Equal(t, []any{"should_fail"}, out["inputs"], "input values are not returned")
	assert.Equal(t, map[string]any{"team": "ops"}, out["labels"])
	assert.Len(t, out["task_runs"], 1)

	_, err = (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolGetExecution, map[string]any{"execution_id": "missing"}))
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestListExecutions(t *testing.T) {
	f := newFake(t)
	f.set("GET /api/v1/main/executions/search", map[string]any{"results": []any{
		runningExecution("ex2", "FAILED"),
		map[string]any{"id": "other", "namespace": "marmot.ops", "flowId": "different", "state": map[string]any{"current": "FAILED"}},
	}, "total": 2})
	res, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolListExecutions, map[string]any{"namespace": "marmot.ops", "flow_id": "slow", "state": "FAILED", "limit": 5}))
	require.NoError(t, err)
	var out struct {
		Executions []map[string]any `json:"executions"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Executions, 1, "an execution of another flow is dropped even when the server ignores the filter")
	assert.Equal(t, "ex2", out.Executions[0]["execution_id"])
	q := f.calls("GET /api/v1/main/executions/search")[0].Query
	assert.Equal(t, "marmot.ops", q.Get("filters[namespace][EQUALS]"))
	assert.Equal(t, "slow", q.Get("filters[flowId][EQUALS]"))
	assert.Equal(t, "FAILED", q.Get("filters[state][IN]"))
	assert.Equal(t, "5", q.Get("size"))
	assert.Equal(t, "state.startDate:desc", q.Get("sort"))
}

func TestReadLogs(t *testing.T) {
	f := newFake(t)
	long := strings.Repeat("x", 3000)
	f.set("GET /api/v1/main/logs/ex1", []any{
		map[string]any{"timestamp": "2026-12-20T10:00:02Z", "level": "ERROR", "taskId": "wait", "message": long},
		map[string]any{"timestamp": "2026-12-20T10:00:01Z", "level": "WARN", "taskId": "wait", "message": "first"},
		map[string]any{"timestamp": "2026-12-20T10:00:03Z", "level": "INFO", "taskId": "wait", "message": "below the level"},
	})
	res, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolExecutionLogs, map[string]any{"execution_id": "ex1"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Lines     []map[string]any `json:"lines"`
		Truncated bool             `json:"truncated"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Lines, 2)
	assert.Equal(t, "first", out.Lines[0]["message"])
	assert.Len(t, []rune(out.Lines[1]["message"].(string)), maxLogMessage+3)
	assert.False(t, out.Truncated)
	q := f.calls("GET /api/v1/main/logs/ex1")[0].Query
	assert.Equal(t, "WARN", q.Get("filters[level][GREATER_THAN_OR_EQUAL_TO]"))
	assert.Equal(t, "50", q.Get("size"))

	// Kestra 1 takes minLevel instead.
	f.set("GET /api/v1/configs", map[string]any{"version": "1.3.52"})
	_, err = (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolExecutionLogs, map[string]any{"execution_id": "ex1", "min_level": "ERROR", "limit": 1}))
	require.NoError(t, err)
	assert.Equal(t, "ERROR", f.calls("GET /api/v1/main/logs/ex1")[1].Query.Get("minLevel"))
}

func planAndExecute(t *testing.T, f *fake, tool string, params map[string]any) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult, error) {
	t.Helper()
	s := &Source{}
	p, err := s.PlanTool(context.Background(), f.config(nil), toolReq(tool, params))
	if err != nil {
		return nil, nil, err
	}
	req := toolReq(tool, params)
	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(context.Background(), f.config(nil), req)
	return p, res, err
}

func flowByID(id string) map[string]any {
	for _, fl := range testFlows() {
		if m := fl.(map[string]any); m["id"] == id {
			return m
		}
	}
	return nil
}

func TestTriggerExecution(t *testing.T) {
	f := newFake(t)
	f.set("GET /api/v1/main/flows/marmot.sales/extract_orders", flowByID("extract_orders"))
	f.set("POST /api/v1/main/executions/marmot.sales/extract_orders/validate", map[string]any{"inputs": []any{
		map[string]any{"input": map[string]any{"id": "limit"}, "value": 5, "enabled": true, "errors": []any{}},
		map[string]any{"input": map[string]any{"id": "region"}, "value": "eu", "enabled": true, "errors": []any{}},
	}, "checks": []any{}})
	f.set("POST /api/v1/main/executions/marmot.sales/extract_orders", map[string]any{"id": "newex", "flowRevision": 1, "state": map[string]any{"current": "CREATED"}})

	p, res, err := planAndExecute(t, f, toolTriggerExecution, map[string]any{"namespace": "marmot.sales", "flow_id": "extract_orders", "inputs": `{"limit": 5}`})
	require.NoError(t, err)
	assert.Contains(t, p.Summary, "revision 1")
	assert.JSONEq(t, `{"revision":1,"inputs":{"limit":5,"region":"eu"}}`, string(p.After))
	assert.Contains(t, string(res.After), "newex")
	assert.Nil(t, res.Undo)

	created := f.calls("POST /api/v1/main/executions/marmot.sales/extract_orders")
	require.Len(t, created, 1)
	assert.Equal(t, []string{"5"}, created[0].Form["limit"])
	assert.Equal(t, "false", created[0].Query.Get("wait"))
	assert.Equal(t, "1", created[0].Query.Get("revision"))
	assert.Equal(t, []string{"marmot.origin:" + origin, "marmot.identity:user:ada@example.com"}, created[0].Query["labels"])
	assert.Len(t, f.calls("POST /api/v1/main/executions/marmot.sales/extract_orders/validate"), 2, "planned, then checked again before running")

	// Inputs the flow does not declare, or of the wrong type, are refused before Kestra is asked.
	_, err = (&Source{}).PlanTool(context.Background(), f.config(nil), toolReq(toolTriggerExecution, map[string]any{"namespace": "marmot.sales", "flow_id": "extract_orders", "inputs": `{"limit": "lots"}`}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	// Kestra's own refusal is a refusal too.
	f.set("POST /api/v1/main/executions/marmot.sales/extract_orders/validate", map[string]any{"inputs": []any{
		map[string]any{"input": map[string]any{"id": "limit"}, "value": 5, "enabled": true, "errors": []any{map[string]any{"message": "Invalid value for input `limit`"}}},
	}})
	_, err = (&Source{}).PlanTool(context.Background(), f.config(nil), toolReq(toolTriggerExecution, map[string]any{"namespace": "marmot.sales", "flow_id": "extract_orders", "inputs": `{"limit": 5}`}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.ErrorContains(t, err, "Invalid value for input")
}

func TestTriggerExecutionStaleAndDisabled(t *testing.T) {
	f := newFake(t)
	fl := flowByID("extract_orders")
	f.set("GET /api/v1/main/flows/marmot.sales/extract_orders", fl)
	f.set("POST /api/v1/main/executions/marmot.sales/extract_orders/validate", map[string]any{"inputs": []any{}})
	s := &Source{}
	params := map[string]any{"namespace": "marmot.sales", "flow_id": "extract_orders"}
	p, err := s.PlanTool(context.Background(), f.config(nil), toolReq(toolTriggerExecution, params))
	require.NoError(t, err)

	// The flow was edited after the plan: the approved execution is stale.
	fl["revision"] = 2
	f.set("GET /api/v1/main/flows/marmot.sales/extract_orders", fl)
	req := toolReq(toolTriggerExecution, params)
	req.Precondition = p.Precondition
	_, err = s.ExecuteTool(context.Background(), f.config(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.calls("POST /api/v1/main/executions/marmot.sales/extract_orders"))

	fl["disabled"] = true
	f.set("GET /api/v1/main/flows/marmot.sales/extract_orders", fl)
	_, err = s.PlanTool(context.Background(), f.config(nil), toolReq(toolTriggerExecution, params))
	assert.ErrorContains(t, err, "is disabled")
}

func TestKillExecution(t *testing.T) {
	f := newFake(t)
	f.set("GET /api/v1/main/executions/ex1", runningExecution("ex1", "RUNNING"))
	f.set("DELETE /api/v1/main/executions/ex1/actions/kill", runningExecution("ex1", "KILLING"))
	p, res, err := planAndExecute(t, f, toolKillExecution, map[string]any{"execution_id": "ex1"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"state":"RUNNING"}`, string(p.Before))
	assert.Nil(t, res.Undo)
	require.Len(t, f.calls("DELETE /api/v1/main/executions/ex1/actions/kill"), 1)
	assert.Equal(t, "true", f.calls("DELETE /api/v1/main/executions/ex1/actions/kill")[0].Query.Get("isOnKillCascade"))

	// Kestra 1 kills at the older path.
	f.set("GET /api/v1/configs", map[string]any{"version": "1.3.52"})
	f.set("DELETE /api/v1/main/executions/ex1/kill", map[string]any{})
	_, _, err = planAndExecute(t, f, toolKillExecution, map[string]any{"execution_id": "ex1"})
	require.NoError(t, err)
	assert.Len(t, f.calls("DELETE /api/v1/main/executions/ex1/kill"), 1)

	f.set("GET /api/v1/main/executions/ex1", runningExecution("ex1", "SUCCESS"))
	_, err = (&Source{}).PlanTool(context.Background(), f.config(nil), toolReq(toolKillExecution, map[string]any{"execution_id": "ex1"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestKillExecutionStale(t *testing.T) {
	f := newFake(t)
	f.set("GET /api/v1/main/executions/ex1", runningExecution("ex1", "RUNNING"))
	s := &Source{}
	p, err := s.PlanTool(context.Background(), f.config(nil), toolReq(toolKillExecution, map[string]any{"execution_id": "ex1"}))
	require.NoError(t, err)
	f.set("GET /api/v1/main/executions/ex1", runningExecution("ex1", "PAUSED"))
	req := toolReq(toolKillExecution, map[string]any{"execution_id": "ex1"})
	req.Precondition = p.Precondition
	_, err = s.ExecuteTool(context.Background(), f.config(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.calls("DELETE /api/v1/main/executions/ex1/actions/kill"))
}

func TestRestartExecution(t *testing.T) {
	f := newFake(t)
	f.set("GET /api/v1/main/executions/ex1", runningExecution("ex1", "FAILED"))
	f.set("POST /api/v1/main/executions/ex1/actions/restart", runningExecution("ex1", "RESTARTED"))
	_, res, err := planAndExecute(t, f, toolRestartExecution, map[string]any{"execution_id": "ex1"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"state":"RESTARTED","execution_id":"ex1"}`, string(res.After))

	f.set("GET /api/v1/main/executions/ex1", runningExecution("ex1", "SUCCESS"))
	_, err = (&Source{}).PlanTool(context.Background(), f.config(nil), toolReq(toolRestartExecution, map[string]any{"execution_id": "ex1"}))
	assert.ErrorContains(t, err, "only a failed execution is restarted")

	// A conflict from Kestra, such as a restart racing another, is a failed precondition.
	f.set("GET /api/v1/main/executions/ex1", runningExecution("ex1", "FAILED"))
	f.setStatus("POST /api/v1/main/executions/ex1/actions/restart", http.StatusConflict, "Cannot restart execution")
	_, _, err = planAndExecute(t, f, toolRestartExecution, map[string]any{"execution_id": "ex1"})
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestDisableEnableFlow(t *testing.T) {
	f := newFake(t)
	fl := flowByID("load_orders")
	f.set("GET /api/v1/main/flows/marmot.sales/load_orders", fl)
	f.set("POST /api/v1/main/flows/disable/by-ids", map[string]any{"count": 1})
	params := map[string]any{"namespace": "marmot.sales", "flow_id": "load_orders"}

	p, res, err := planAndExecute(t, f, toolDisableFlow, params)
	require.NoError(t, err)
	assert.Equal(t, "- disabled: false\n+ disabled: true\n", p.Diff)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolEnableFlow, res.Undo.Tool)
	assert.Equal(t, params, res.Undo.Params)
	assert.JSONEq(t, `[{"namespace":"marmot.sales","id":"load_orders"}]`, f.calls("POST /api/v1/main/flows/disable/by-ids")[0].Body)

	_, err = (&Source{}).PlanTool(context.Background(), f.config(nil), toolReq(toolEnableFlow, params))
	assert.ErrorContains(t, err, "already enabled")

	fl["disabled"] = true
	f.set("GET /api/v1/main/flows/marmot.sales/load_orders", fl)
	f.set("POST /api/v1/main/flows/enable/by-ids", map[string]any{"count": 0})
	_, _, err = planAndExecute(t, f, toolEnableFlow, params)
	assert.ErrorContains(t, err, "changed 0 flows")
}

func TestWritesNeedAllowList(t *testing.T) {
	f := newFake(t)
	f.set("GET /api/v1/main/flows/marmot.ops/notify_on_load", flowByID("notify_on_load"))
	f.set("GET /api/v1/main/executions/ex9", map[string]any{"id": "ex9", "namespace": "marmot.ops", "flowId": "flaky", "state": map[string]any{"current": "FAILED"}})

	// marmot.ops/notify_on_load is not in tools.flows, so neither is it nor its executions.
	_, err := (&Source{}).PlanTool(context.Background(), f.config(nil), toolReq(toolEnableFlow, map[string]any{"namespace": "marmot.ops", "flow_id": "notify_on_load"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	_, err = (&Source{}).PlanTool(context.Background(), f.config(nil), toolReq(toolRestartExecution, map[string]any{"execution_id": "ex9"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	// With no tools.flows at all, no write is allowed; reads still are.
	cfg := f.config(nil)
	delete(cfg, "tools")
	_, err = (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolDisableFlow, map[string]any{"namespace": "marmot.sales", "flow_id": "load_orders"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	f.set("GET /api/v1/main/executions/ex1", runningExecution("ex1", "RUNNING"))
	_, err = (&Source{}).ExecuteTool(context.Background(), cfg, toolReq(toolGetExecution, map[string]any{"execution_id": "ex1"}))
	assert.NoError(t, err)

	assert.True(t, writable([]string{"marmot/*"}, "marmot.ops", "x"))
	assert.False(t, writable([]string{"marmot/*"}, "marmotx", "x"))
	assert.False(t, writable([]string{"marmot.ops/a"}, "marmot.ops", "b"))
	_, err = (&Source{}).Validate(pluginsdk.RawConfig{"url": "http://k:8080", "tools": map[string]any{"flows": []any{"no-slash"}}})
	assert.Error(t, err)
}
