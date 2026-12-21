package dagster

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

const origin = "task_run:5e1f0000-0000-4000-8000-000000000001"

const (
	failedRun  = "aaaaaaaa-0000-4000-8000-000000000001"
	runningRun = "aaaaaaaa-0000-4000-8000-000000000002"
	okRun      = "aaaaaaaa-0000-4000-8000-000000000003"
)

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:ada@example.com", Origin: origin}
}

var writeJobs = map[string]any{"tools": map[string]any{"jobs": []any{"etl_*"}}}

// planAndRun plans a write, executes it against the plan's precondition and returns both.
func planAndRun(t *testing.T, cfg pluginsdk.RawConfig, tool string, params map[string]any) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	s := &Source{}
	p, err := s.PlanTool(context.Background(), cfg, toolReq(tool, params))
	require.NoError(t, err, tool)
	req := toolReq(tool, params)
	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(context.Background(), cfg, req)
	require.NoError(t, err, tool)
	return p, res
}

func output(t *testing.T, res *pluginsdk.ToolResult) map[string]any {
	t.Helper()
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	return out
}

func code(err error) codes.Code { return status.Code(err) }

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	byName := map[string]pluginsdk.ToolSpec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	for _, read := range []string{toolListRuns, toolGetRunLogs, toolGetAssetMaterializations} {
		assert.True(t, byName[read].ReadOnly(), read)
	}
	for _, costly := range []string{toolLaunchRun, toolReexecuteFailed, toolTerminateRun} {
		assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[costly].Reversibility, costly)
		assert.Equal(t, pluginsdk.RiskCostly, byName[costly].Risk, costly)
	}
	for tool, inverse := range map[string]string{toolStartSchedule: toolStopSchedule, toolStopSchedule: toolStartSchedule, toolStartSensor: toolStopSensor, toolStopSensor: toolStartSensor} {
		assert.Equal(t, inverse, byName[tool].Inverse, tool)
		assert.Equal(t, pluginsdk.RiskBounded, byName[tool].Risk, tool)
	}

	for _, params := range []map[string]any{{"job": "../x"}, {"job": "a b"}, {"job": "a/b"}, {"job": ""}} {
		_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolListRuns, params), true)
		assert.Error(t, err, params)
	}
	for _, runID := range []string{"..", "not-a-uuid", "AAAAAAAA-0000-4000-8000-000000000001"} {
		_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolGetRunLogs, map[string]any{"run_id": runID}), true)
		assert.Error(t, err, runID)
	}
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolGetRunLogs, map[string]any{"run_id": failedRun}), true)
	assert.NoError(t, err)
	_, err = pluginsdk.CheckToolRequest(specs, toolReq(toolGetAssetMaterializations, map[string]any{"asset_key": "analytics//x"}), true)
	assert.Error(t, err)
}

func TestToolsConfigValidate(t *testing.T) {
	_, err := (&Source{}).Validate(pluginsdk.RawConfig{"host": "http://dagster:3000", "tools": map[string]any{"jobs": []any{"etl_["}}})
	assert.ErrorContains(t, err, "tools.jobs")
	_, err = (&Source{}).Validate(pluginsdk.RawConfig{"host": "http://dagster:3000", "tools": map[string]any{"jobs": []any{"etl_*", "orders_job"}}})
	assert.NoError(t, err)
	assert.True(t, writable([]string{"etl_*"}, "etl_job"))
	assert.False(t, writable([]string{"etl_*"}, "orders_job"))
	assert.False(t, writable(nil, "etl_job"))
}

func TestListRuns(t *testing.T) {
	f := newFakeTools(t)
	f.run("etl_job", okRun, "SUCCESS", 1797790010, nil)
	f.run("etl_job", failedRun, "FAILURE", 1797790020, map[string]any{"stepStats": []any{map[string]any{"stepKey": "load", "status": "FAILURE"}, map[string]any{"stepKey": "extract", "status": "SUCCESS"}}})
	f.run("orders_job", runningRun, "FAILURE", 1797790030, nil)

	res, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolListRuns, map[string]any{"job": "etl_job", "status": "FAILURE"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.Equal(t, "mrn://asset/pipeline/dagster@prod/etl_job", res.Target)
	runs := output(t, res)["runs"].([]any)
	require.Len(t, runs, 1)
	r := runs[0].(map[string]any)
	assert.Equal(t, failedRun, r["run_id"])
	assert.Equal(t, []any{"load"}, r["failed_steps"])
	assert.Equal(t, []any{"ops.load.config.limit", "ops.load.config.password"}, r["run_config_keys"])
	assert.Equal(t, "2026-12-20T18:07:00Z", r["end_time"])
	assert.Equal(t, "defs.py", r["code_location"])
	assert.NotContains(t, string(res.Output), "s3cr3t", "run config values are not returned")

	call := f.callsTo("MarmotToolRuns")[0]
	assert.Equal(t, map[string]any{"pipelineName": "etl_job", "statuses": []any{"FAILURE"}}, call.Vars["filter"])
	assert.Equal(t, float64(defaultRunLimit), call.Vars["limit"])

	// Runs from a code location the plugin does not read are left out.
	res, err = (&Source{}).ExecuteTool(context.Background(), f.config(map[string]any{"code_locations": []any{"other"}}), toolReq(toolListRuns, map[string]any{"job": "etl_job"}))
	require.NoError(t, err)
	assert.Empty(t, output(t, res)["runs"])
}

func TestGetRunLogsReturnsTheTail(t *testing.T) {
	f := newFakeTools(t)
	f.run("etl_job", failedRun, "FAILURE", 1797790020, nil)
	var evs []map[string]any
	for i := 0; i < 1500; i++ {
		evs = append(evs, map[string]any{"__typename": "LogMessageEvent", "message": "line", "timestamp": "1797790010000", "level": "INFO", "eventType": nil, "stepKey": "load"})
	}
	evs = append(evs, map[string]any{"__typename": "ExecutionStepFailureEvent", "message": "Execution of step \"load\" failed.", "timestamp": "1797790019500", "level": "ERROR", "eventType": "STEP_FAILURE", "stepKey": "load", "error": map[string]any{"message": "dagster._core.errors.DagsterExecutionStepExecutionError: Error occurred while executing op \"load\":\n", "className": "DagsterExecutionStepExecutionError", "cause": map[string]any{"message": "Exception: boom\n", "className": "Exception"}}})
	f.events[failedRun] = evs

	res, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolGetRunLogs, map[string]any{"run_id": failedRun, "events": 3}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.Equal(t, "run/etl_job/"+failedRun, res.Target)
	out := output(t, res)
	events := out["events"].([]any)
	require.Len(t, events, 3)
	last := events[2].(map[string]any)
	assert.Equal(t, "ExecutionStepFailureEvent", last["type"])
	assert.Contains(t, last["error"], `executing op "load"`)
	assert.Equal(t, "Exception: boom\n", last["error_cause"])
	assert.Equal(t, "Exception", last["error_cause_class"])
	assert.Equal(t, "2026-12-20T18:06:59.5Z", last["time"])
	assert.Equal(t, true, out["truncated"])
	assert.Equal(t, true, out["complete"])
	assert.Len(t, f.callsTo("MarmotRunLogs"), 2, "the log is paged to its end")

	_, err = (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolGetRunLogs, map[string]any{"run_id": okRun}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestGetAssetMaterializations(t *testing.T) {
	f := newFakeTools(t)
	f.materializations[`["analytics","orders_clean"]`] = []map[string]any{
		{"runId": okRun, "timestamp": "1797790010000", "partition": nil, "stepKey": "orders_clean", "metadataEntries": []any{
			map[string]any{"__typename": "IntMetadataEntry", "label": "row_count"},
			map[string]any{"__typename": "TextMetadataEntry", "label": "dagster/uri"},
		}},
	}
	res, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolGetAssetMaterializations, map[string]any{"asset_key": "analytics/orders_clean"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	cfg, err := parseConfig(f.config(nil))
	require.NoError(t, err)
	assert.Equal(t, (&Source{config: cfg}).datasetMRN(AssetKey{Path: []string{"analytics", "orders_clean"}}), res.Target, "the same MRN discovery gives the asset")
	mats := output(t, res)["materializations"].([]any)
	require.Len(t, mats, 1)
	m := mats[0].(map[string]any)
	assert.Equal(t, okRun, m["run_id"])
	assert.Equal(t, []any{"dagster/uri", "row_count"}, m["metadata_keys"])
	assert.Equal(t, map[string]any{"path": []any{"analytics", "orders_clean"}}, f.callsTo("MarmotMaterializations")[0].Vars["assetKey"])

	_, err = (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolGetAssetMaterializations, map[string]any{"asset_key": "missing"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestWritesNeedTheAllowList(t *testing.T) {
	f := newFakeTools(t)
	f.run("etl_job", failedRun, "FAILURE", 1797790020, nil)
	for tool, params := range map[string]map[string]any{
		toolLaunchRun:       {"job": "etl_job"},
		toolReexecuteFailed: {"run_id": failedRun},
		toolStartSensor:     {"sensor": "etl_sensor"},
		toolStopSchedule:    {"schedule": "etl_schedule"},
	} {
		_, err := (&Source{}).PlanTool(context.Background(), f.config(nil), toolReq(tool, params))
		assert.Equal(t, codes.PermissionDenied, code(err), tool)
		_, err = (&Source{}).PlanTool(context.Background(), f.config(map[string]any{"tools": map[string]any{"jobs": []any{"orders_job"}}}), toolReq(tool, params))
		assert.Equal(t, codes.PermissionDenied, code(err), tool)
	}
	assert.Empty(t, f.callsTo("MarmotLaunchRun"))
	assert.Empty(t, f.callsTo("MarmotStartSensor"))
}

func TestLaunchRun(t *testing.T) {
	f := newFakeTools(t)
	cfg := f.config(writeJobs)
	f.run("etl_job", okRun, "SUCCESS", 1797790010, nil)

	params := map[string]any{"job": "etl_job", "run_config": `{"ops": {"load": {"config": {"limit": 10}}}}`}
	p, res := planAndRun(t, cfg, toolLaunchRun, params)
	assert.Equal(t, "mrn://asset/pipeline/dagster@prod/etl_job", p.Target)
	assert.Contains(t, p.Summary, "code location defs.py")
	assert.JSONEq(t, `{"run_config": {"ops": {"load": {"config": {"limit": 10}}}}}`, string(p.After))
	var after map[string]any
	require.NoError(t, json.Unmarshal(res.After, &after))
	assert.Equal(t, "STARTING", after["status"])

	valid := f.callsTo("MarmotConfigValid")
	require.NotEmpty(t, valid)
	assert.Equal(t, map[string]any{"pipelineName": "etl_job", "repositoryName": "__repository__", "repositoryLocationName": "defs.py"}, valid[0].Vars["pipeline"])
	launch := f.callsTo("MarmotLaunchRun")
	require.Len(t, launch, 1)
	ep := launch[0].Vars["executionParams"].(map[string]any)
	assert.Equal(t, map[string]any{"jobName": "etl_job", "repositoryName": "__repository__", "repositoryLocationName": "defs.py"}, ep["selector"])
	assert.Equal(t, []any{map[string]any{"key": "marmot/origin", "value": origin}, map[string]any{"key": "marmot/identity", "value": "user:ada@example.com"}}, ep["executionMetadata"].(map[string]any)["tags"])

	// The run just launched moved the job on, so the old plan no longer holds.
	req := toolReq(toolLaunchRun, params)
	req.Precondition = p.Precondition
	_, err := (&Source{}).ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Len(t, f.callsTo("MarmotLaunchRun"), 1)

	// Dagster's own check of the config refuses a plan.
	_, err = (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolLaunchRun, map[string]any{"job": "etl_job", "run_config": `{"bad": 1}`}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.ErrorContains(t, err, `unexpected config entry "bad"`)
	for _, text := range []string{`[1]`, `{"a": 1} {"b": 2}`, `nope`} {
		_, err = (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolLaunchRun, map[string]any{"job": "etl_job", "run_config": text}))
		assert.Equal(t, codes.FailedPrecondition, code(err), text)
	}
	_, err = (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolLaunchRun, map[string]any{"job": "etl_missing"}))
	assert.Equal(t, codes.NotFound, code(err))
	_, err = (&Source{}).PlanTool(context.Background(), f.config(map[string]any{"tools": writeJobs["tools"], "code_locations": []any{"other"}}), toolReq(toolLaunchRun, map[string]any{"job": "etl_job"}))
	assert.Equal(t, codes.NotFound, code(err), "a code location the plugin does not read is out of reach")
}

func TestReexecuteFailed(t *testing.T) {
	f := newFakeTools(t)
	cfg := f.config(writeJobs)
	f.run("etl_job", failedRun, "FAILURE", 1797790020, map[string]any{"stepStats": []any{map[string]any{"stepKey": "load", "status": "FAILURE"}}})
	f.run("etl_job", okRun, "SUCCESS", 1797790030, nil)

	p, res := planAndRun(t, cfg, toolReexecuteFailed, map[string]any{"run_id": failedRun})
	assert.Equal(t, "run/etl_job/"+failedRun, p.Target)
	assert.Contains(t, p.Summary, "failed steps load")
	assert.Contains(t, res.Summary, "re-executing")
	call := f.callsTo("MarmotReexecute")[0].Vars["reexecutionParams"].(map[string]any)
	assert.Equal(t, failedRun, call["parentRunId"])
	assert.Equal(t, "FROM_FAILURE", call["strategy"])

	_, err := (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolReexecuteFailed, map[string]any{"run_id": okRun}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolReexecuteFailed, map[string]any{"run_id": runningRun}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestTerminateRun(t *testing.T) {
	f := newFakeTools(t)
	cfg := f.config(writeJobs)
	f.run("etl_job", runningRun, "STARTED", 0, nil)
	f.run("etl_job", okRun, "SUCCESS", 1797790030, nil)

	p, _ := planAndRun(t, cfg, toolTerminateRun, map[string]any{"run_id": runningRun})
	assert.Contains(t, p.Summary, "STARTED")
	assert.Len(t, f.callsTo("MarmotTerminate"), 1)

	// Dagster now says the run cannot be terminated, so neither a new plan nor the old one goes through.
	_, err := (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolTerminateRun, map[string]any{"run_id": runningRun}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	req := toolReq(toolTerminateRun, map[string]any{"run_id": runningRun})
	req.Precondition = p.Precondition
	_, err = (&Source{}).ExecuteTool(context.Background(), cfg, req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	_, err = (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolTerminateRun, map[string]any{"run_id": okRun}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Len(t, f.callsTo("MarmotTerminate"), 1)
}

func TestScheduleAndSensorPairs(t *testing.T) {
	f := newFakeTools(t)
	cfg := f.config(writeJobs)

	p, res := planAndRun(t, cfg, toolStopSchedule, map[string]any{"schedule": "etl_schedule"})
	assert.Equal(t, "schedule/defs.py/etl_schedule", p.Target)
	assert.Equal(t, "- status: RUNNING\n+ status: STOPPED\n", p.Diff)
	assert.Equal(t, "STOPPED", f.schedules["etl_schedule"])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolStartSchedule, res.Undo.Tool)
	_, err := (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolStopSchedule, map[string]any{"schedule": "etl_schedule"}))
	assert.Equal(t, codes.FailedPrecondition, code(err), "already stopped")
	planAndRun(t, cfg, res.Undo.Tool, res.Undo.Params)
	assert.Equal(t, "RUNNING", f.schedules["etl_schedule"])

	_, res = planAndRun(t, cfg, toolStartSensor, map[string]any{"sensor": "etl_sensor"})
	assert.Equal(t, "RUNNING", f.sensors["etl_sensor"])
	assert.Equal(t, toolStopSensor, res.Undo.Tool)
	planAndRun(t, cfg, res.Undo.Tool, res.Undo.Params)
	assert.Equal(t, "STOPPED", f.sensors["etl_sensor"])
	assert.Equal(t, "sensor-etl_sensor", f.callsTo("MarmotStopSensor")[0].Vars["id"])

	// A sensor that targets no job is outside every allow-list.
	_, err = (&Source{}).PlanTool(context.Background(), f.config(map[string]any{"tools": map[string]any{"jobs": []any{"*"}}}), toolReq(toolStartSensor, map[string]any{"sensor": "orphan_sensor"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	_, err = (&Source{}).PlanTool(context.Background(), cfg, toolReq(toolStartSensor, map[string]any{"sensor": "missing"}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestToolErrorsKeepTheirCodes(t *testing.T) {
	f := newFakeTools(t)
	f.fail["MarmotToolRuns"] = http.StatusUnauthorized
	_, err := (&Source{}).ExecuteTool(context.Background(), f.config(nil), toolReq(toolListRuns, map[string]any{"job": "etl_job"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	assert.Equal(t, codes.PermissionDenied, code(wireError(&gqlError{Typename: "UnauthorizedError", Message: "no"})))
}
