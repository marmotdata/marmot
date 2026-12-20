package fabric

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
	return secretConfig(map[string]any{"tools": map[string]any{"workspaces": []any{testWS}}})
}

func toolReq(tool string, extra map[string]any) pluginsdk.ToolRequest {
	params := map[string]any{"workspace_id": testWS, "item_id": testPipeline}
	for k, v := range extra {
		params[k] = v
	}
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: testOrigin}
}

func code(err error) codes.Code { return status.Code(err) }

func finished(id, st, start string) jobInstance {
	return jobInstance{ID: id, ItemID: testPipeline, JobType: "Pipeline", InvokeType: "Scheduled", Status: st, StartTimeUtc: start, EndTimeUtc: start}
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	for _, spec := range ToolSpecs() {
		switch spec.Name {
		case toolGetJob, toolListJobs:
			assert.True(t, spec.ReadOnly(), spec.Name)
		case toolRunJob, toolCancelJob:
			assert.Equal(t, pluginsdk.ReversibilityIrreversible, spec.Reversibility, spec.Name)
			assert.Equal(t, pluginsdk.RiskCostly, spec.Risk, spec.Name)
		case toolRefreshSQLMeta:
			assert.Equal(t, pluginsdk.RiskBounded, spec.Risk)
		}
	}
}

func TestListJobsReadsNewestFirst(t *testing.T) {
	f := newFake(t)
	f.jobs = []jobInstance{
		finished("44444444-4444-4444-8444-000000000002", "Completed", "2026-12-18T06:35:00.7812154"),
		finished(testJob, "Failed", "2026-12-19T06:35:00.7812154"),
		finished("44444444-4444-4444-8444-000000000003", "Completed", "2026-12-17T06:35:00.7812154"),
	}
	// Reads need no tools.workspaces entry.
	res, err := f.source().ExecuteTool(context.Background(), secretConfig(nil), toolReq(toolListJobs, map[string]any{"top": int64(2)}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out struct {
		Jobs []jobInstance `json:"job_instances"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Jobs, 2)
	assert.Equal(t, testJob, out.Jobs[0].ID)
	assert.Contains(t, f.agents, "marmot-plugin-fabric ("+testOrigin+")", "the run is stamped on every call")
}

func TestGetJob(t *testing.T) {
	f := newFake(t)
	j := finished(testJob, "Failed", "2026-12-19T06:35:00Z")
	j.FailureReason = json.RawMessage(`{"errorCode":"NotebookFailed","message":"boom"}`)
	f.jobs = []jobInstance{j}
	res, err := f.source().ExecuteTool(context.Background(), secretConfig(nil), toolReq(toolGetJob, map[string]any{"job_instance_id": testJob}))
	require.NoError(t, err)
	assert.Contains(t, string(res.Output), "NotebookFailed")
	assert.Equal(t, "Job instance "+testJob+" is Failed", res.Summary)

	_, err = f.source().ExecuteTool(context.Background(), secretConfig(nil), toolReq(toolGetJob, map[string]any{"job_instance_id": testNewJob}))
	assert.Equal(t, codes.NotFound, code(err))
}

func TestRunPipelineWithParameters(t *testing.T) {
	f := newFake(t)
	f.jobs = []jobInstance{finished(testJob, "Completed", "2026-12-19T06:35:00Z")}
	req := toolReq(toolRunJob, map[string]any{"item_type": "DataPipeline", "parameters": `{"run_date":"2026-12-01","full":false,"days":3,"ratio":0.5}`})
	plan, err := f.source().PlanTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, "Run DataPipeline \"nightly\" ("+testPipeline+") once", plan.Summary)
	assert.Contains(t, string(plan.After), `"run_date"`)
	assert.Empty(t, f.runs, "planning changes nothing")

	req.Precondition = plan.Precondition
	res, err := f.source().ExecuteTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	require.Len(t, f.runs, 1)
	assert.Equal(t, "/workspaces/"+testWS+"/items/"+testPipeline+"/jobs/Pipeline/instances?", f.runs[0].Path)
	assert.Equal(t, []any{
		map[string]any{"name": "days", "type": "Integer", "value": float64(3)},
		map[string]any{"name": "full", "type": "Boolean", "value": false},
		map[string]any{"name": "ratio", "type": "Number", "value": 0.5},
		map[string]any{"name": "run_date", "type": "Text", "value": "2026-12-01"},
	}, f.runs[0].Body["parameters"])
	assert.Contains(t, res.Summary, testNewJob)
	assert.JSONEq(t, `{"job_instance_id":"`+testNewJob+`"}`, string(res.After))
}

func TestRunNotebookAndSparkJob(t *testing.T) {
	f := newFake(t)
	nb := toolReq(toolRunJob, map[string]any{"item_id": testNotebook, "item_type": "Notebook", "parameters": `{"p":"x"}`})
	plan, err := f.source().PlanTool(context.Background(), toolConfig(), nb)
	require.NoError(t, err)
	nb.Precondition = plan.Precondition
	_, err = f.source().ExecuteTool(context.Background(), toolConfig(), nb)
	require.NoError(t, err)

	sj := toolReq(toolRunJob, map[string]any{"item_id": testSJD, "item_type": "SparkJobDefinition"})
	plan, err = f.source().PlanTool(context.Background(), toolConfig(), sj)
	require.NoError(t, err)
	sj.Precondition = plan.Precondition
	_, err = f.source().ExecuteTool(context.Background(), toolConfig(), sj)
	require.NoError(t, err)

	require.Len(t, f.runs, 2)
	assert.Equal(t, "/workspaces/"+testWS+"/notebooks/"+testNotebook+"/jobs/execute/instances?beta=false", f.runs[0].Path)
	assert.Equal(t, "/workspaces/"+testWS+"/sparkJobDefinitions/"+testSJD+"/jobs/sparkjob/instances?", f.runs[1].Path)
	assert.Nil(t, f.runs[1].Body)

	_, err = f.source().PlanTool(context.Background(), toolConfig(), toolReq(toolRunJob, map[string]any{"item_id": testSJD, "item_type": "SparkJobDefinition", "parameters": `{"a":1}`}))
	assert.Equal(t, codes.InvalidArgument, code(err))
}

func TestRunRefusals(t *testing.T) {
	f := newFake(t)
	// Outside tools.workspaces.
	_, err := f.source().PlanTool(context.Background(), secretConfig(nil), toolReq(toolRunJob, map[string]any{"item_type": "DataPipeline"}))
	assert.Equal(t, codes.PermissionDenied, code(err))
	// The item is not of the type asked for.
	_, err = f.source().PlanTool(context.Background(), toolConfig(), toolReq(toolRunJob, map[string]any{"item_type": "Notebook"}))
	assert.Equal(t, codes.InvalidArgument, code(err))
	// A run is already in progress.
	f.jobs = []jobInstance{finished(testJob, jobInProgress, "2026-12-19T06:35:00Z")}
	_, err = f.source().PlanTool(context.Background(), toolConfig(), toolReq(toolRunJob, map[string]any{"item_type": "DataPipeline"}))
	assert.Equal(t, codes.FailedPrecondition, code(err))
	for _, bad := range []string{`[1]`, `{"a":{"b":1}}`, `{"a":[1]}`, `{"bad name":1}`, `{"a":"x\ny"}`, `{"a":1}{"b":2}`, `{"A":1,"a":2}`} {
		_, err = parseParameters(bad)
		assert.Equal(t, codes.InvalidArgument, code(err), bad)
	}
	assert.Empty(t, f.runs)
}

func TestRunIsStaleWhenAnotherRunFinished(t *testing.T) {
	f := newFake(t)
	f.jobs = []jobInstance{finished(testJob, "Completed", "2026-12-19T06:35:00Z")}
	req := toolReq(toolRunJob, map[string]any{"item_type": "DataPipeline"})
	plan, err := f.source().PlanTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	f.jobs = append(f.jobs, finished("44444444-4444-4444-8444-000000000005", "Completed", "2026-12-20T06:35:00Z"))
	req.Precondition = plan.Precondition
	_, err = f.source().ExecuteTool(context.Background(), toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
	assert.Empty(t, f.runs)
}

func TestCancelJob(t *testing.T) {
	f := newFake(t)
	f.jobs = []jobInstance{finished(testJob, jobInProgress, "2026-12-19T06:35:00Z")}
	req := toolReq(toolCancelJob, map[string]any{"job_instance_id": testJob})
	plan, err := f.source().PlanTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, kindJob, plan.TargetKind)
	req.Precondition = plan.Precondition
	_, err = f.source().ExecuteTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"/workspaces/" + testWS + "/items/" + testPipeline + "/jobs/instances/" + testJob + "/cancel"}, f.cancelled)

	f.jobs[0].Status = "Completed"
	_, err = f.source().PlanTool(context.Background(), toolConfig(), req)
	assert.Equal(t, codes.FailedPrecondition, code(err))
}

func TestRefreshSQLEndpointMetadata(t *testing.T) {
	f := newFake(t)
	req := pluginsdk.ToolRequest{Tool: toolRefreshSQLMeta, Params: map[string]any{"workspace_id": testWS, "sql_endpoint_id": testLakeSQL}, Origin: testOrigin}
	plan, err := f.source().PlanTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	res, err := f.source().ExecuteTool(context.Background(), toolConfig(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"/workspaces/" + testWS + "/sqlEndpoints/" + testLakeSQL + "/refreshMetadata"}, f.refreshed)
	assert.JSONEq(t, `{"operation_id":"`+testOp+`"}`, string(res.After))

	// A lakehouse is not a SQL analytics endpoint.
	req.Params["sql_endpoint_id"] = testLake
	_, err = f.source().PlanTool(context.Background(), toolConfig(), req)
	assert.Equal(t, codes.InvalidArgument, code(err))
}

func TestParseJobTime(t *testing.T) {
	for _, s := range []string{"2024-06-22T06:35:00.8033333", "2024-06-22T06:35:00.8033333Z", "2024-06-22T06:35:00"} {
		got, ok := parseJobTime(s)
		assert.True(t, ok, s)
		assert.Equal(t, time.Date(2024, 6, 22, 6, 35, 0, 0, time.UTC), got.Truncate(time.Second), s)
	}
	_, ok := parseJobTime("")
	assert.False(t, ok)
}
