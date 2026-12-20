package tableau

import (
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const origin = "task_run:6f1c2d3e-0000-4000-8000-000000000001"

func toolReq(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: origin}
}

func TestToolManifestIsValid(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestReadTools(t *testing.T) {
	f := newFake(t)
	f.failedJobs = []map[string]any{{"id": jobID, "status": "Failed", "jobType": "refresh_extracts", "title": "Orders", "endedAt": "2026-12-19T10:05:00Z"}}
	s := &Source{}

	res, err := s.ExecuteTool(t.Context(), f.config(), toolReq(toolListRefreshJobs, map[string]any{"status": "Failed", "limit": float64(5)}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var jobs struct {
		Jobs []backgroundJob `json:"jobs"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &jobs))
	require.Len(t, jobs.Jobs, 1)
	assert.Equal(t, "Orders", jobs.Jobs[0].Title)

	res, err = s.ExecuteTool(t.Context(), f.config(), toolReq(toolGetJob, map[string]any{"job_id": jobID}))
	require.NoError(t, err)
	var j job
	require.NoError(t, json.Unmarshal(res.Output, &j))
	assert.Equal(t, "RefreshExtract", j.Type)

	res, err = s.ExecuteTool(t.Context(), f.config(), toolReq(toolGetRefreshSchedules, map[string]any{"content_type": "datasource", "content_id": dsID}))
	require.NoError(t, err)
	var tasks struct {
		Tasks []extractRefreshTask `json:"tasks"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &tasks))
	require.Len(t, tasks.Tasks, 1)
	assert.Equal(t, 1, tasks.Tasks[0].ConsecutiveFailedCount)

	assert.Empty(t, f.refreshed)
	assert.Empty(t, f.cancelled)
	assert.Contains(t, f.userAgents, "marmot-plugin-tableau ("+origin+")", "every call carries the task run")
}

func TestReadToolsAreNeverPlanned(t *testing.T) {
	f := newFake(t)
	_, err := (&Source{}).PlanTool(t.Context(), f.config(), toolReq(toolGetJob, map[string]any{"job_id": jobID}))
	require.Error(t, err)
	assert.Equal(t, 0, f.signIns)
}

func TestRefreshExtractPlansThenRuns(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	req := toolReq(toolRefreshExtract, map[string]any{"content_type": "datasource", "content_id": dsID})

	plan, err := s.PlanTool(t.Context(), f.config(), req)
	require.NoError(t, err)
	assert.Equal(t, kindDatasource, plan.TargetKind)
	assert.NotEmpty(t, plan.Precondition)
	assert.Empty(t, f.refreshed, "planning changes nothing")

	// Executing without the plan's precondition is refused before anything runs.
	_, err = s.ExecuteTool(t.Context(), f.config(), req)
	require.Error(t, err)

	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(t.Context(), f.config(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{dsID}, f.refreshed)
	assert.Nil(t, res.Undo)
	assert.JSONEq(t, `{"job_id":"`+jobID+`","job_type":"RefreshExtract","created_at":"2026-12-19T10:00:00Z"}`, string(res.After))
}

func TestWriteRefusesStalePrecondition(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	req := toolReq(toolAddWorkbookTag, map[string]any{"workbook_id": wbID, "tag": "reviewed"})
	plan, err := s.PlanTool(t.Context(), f.config(), req)
	require.NoError(t, err)

	f.tags[wbID] = append(f.tags[wbID], "someone-else")
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(t.Context(), f.config(), req)
	require.Error(t, err)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.NotContains(t, f.tags[wbID], "reviewed")
}

func TestWriteRefusesContentOutsideToolsProjects(t *testing.T) {
	f := newFake(t)
	f.wbProject = reference{ID: projOther, Name: "Finance"}
	_, err := (&Source{}).PlanTool(t.Context(), f.config(), toolReq(toolAddWorkbookTag, map[string]any{"workbook_id": wbID, "tag": "reviewed"}))
	require.Error(t, err)
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	// No projects configured allows no writes at all.
	raw := f.config()
	delete(raw, "tools")
	f.wbProject = reference{ID: projSales, Name: "Sales"}
	_, err = (&Source{}).PlanTool(t.Context(), raw, toolReq(toolAddWorkbookTag, map[string]any{"workbook_id": wbID, "tag": "reviewed"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestAddWorkbookTagReturnsItsUndo(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	req := toolReq(toolAddWorkbookTag, map[string]any{"workbook_id": wbID, "tag": "reviewed"})
	plan, err := s.PlanTool(t.Context(), f.config(), req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"tags":["kpi"]}`, string(plan.Before))
	assert.JSONEq(t, `{"tags":["kpi","reviewed"]}`, string(plan.After))

	req.Precondition = plan.Precondition
	res, err := s.ExecuteTool(t.Context(), f.config(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{"kpi", "reviewed"}, f.tags[wbID])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolRemoveWorkbookTag, res.Undo.Tool)

	// The undo plans and runs as it is.
	undo := toolReq(res.Undo.Tool, res.Undo.Params)
	plan, err = s.PlanTool(t.Context(), f.config(), undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = s.ExecuteTool(t.Context(), f.config(), undo)
	require.NoError(t, err)
	assert.Equal(t, []string{"kpi"}, f.tags[wbID])

	// Adding a tag the workbook already has changes nothing and is refused.
	_, err = s.PlanTool(t.Context(), f.config(), toolReq(toolAddWorkbookTag, map[string]any{"workbook_id": wbID, "tag": "KPI"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestToolParamsAreBounded(t *testing.T) {
	f := newFake(t)
	for name, params := range map[string]map[string]any{
		"not a luid":       {"workbook_id": "../../auth/signout", "tag": "x"},
		"tag with a slash": {"workbook_id": wbID, "tag": "a/b"},
		"extra parameter":  {"workbook_id": wbID, "tag": "x", "project": "y"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := (&Source{}).PlanTool(t.Context(), f.config(), toolReq(toolAddWorkbookTag, params))
			assert.Error(t, err)
		})
	}
	assert.Equal(t, 0, f.signIns, "a refused request never reaches Tableau")
}

func TestCancelJob(t *testing.T) {
	f := newFake(t)
	s := &Source{}
	req := toolReq(toolCancelJob, map[string]any{"job_id": jobID})
	plan, err := s.PlanTool(t.Context(), f.config(), req)
	require.NoError(t, err)
	assert.Equal(t, kindJob, plan.TargetKind)

	// Progress moving on does not make the plan stale.
	f.job["progress"] = "80"
	req.Precondition = plan.Precondition
	_, err = s.ExecuteTool(t.Context(), f.config(), req)
	require.NoError(t, err)
	assert.Equal(t, []string{jobID}, f.cancelled)
}

func TestCancelJobRefusesAFinishedJob(t *testing.T) {
	f := newFake(t)
	f.job["completedAt"] = "2026-12-19T10:06:00Z"
	f.job["finishCode"] = "0"
	_, err := (&Source{}).PlanTool(t.Context(), f.config(), toolReq(toolCancelJob, map[string]any{"job_id": jobID}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Empty(t, f.cancelled)
}
