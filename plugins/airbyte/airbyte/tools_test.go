package airbyte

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

func toolConfig(url string, tools map[string]any) pluginsdk.RawConfig {
	raw := baseConfig(url)
	if tools != nil {
		raw["tools"] = tools
	}
	return raw
}

func req(tool string, params map[string]any) pluginsdk.ToolRequest {
	return pluginsdk.ToolRequest{Tool: tool, Params: params, Identity: "user:alice@example.com", Origin: "task_run:0b6f3c9e"}
}

func TestToolManifest(t *testing.T) {
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
	risks := map[string]pluginsdk.RiskTier{}
	for _, s := range ToolSpecs() {
		risks[s.Name] = s.Risk
	}
	assert.Equal(t, pluginsdk.RiskRead, risks[toolGetJob])
	assert.Equal(t, pluginsdk.RiskDestructive, risks[toolClearConnection])
	assert.Equal(t, pluginsdk.RiskBounded, risks[toolTriggerSync])
}

func planAndExecute(t *testing.T, raw pluginsdk.RawConfig, r pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, *pluginsdk.ToolResult) {
	t.Helper()
	s := &Source{}
	plan, err := s.PlanTool(context.Background(), raw, r)
	require.NoError(t, err)
	r.Precondition = plan.Precondition
	result, err := s.ExecuteTool(context.Background(), raw, r)
	require.NoError(t, err)
	return plan, result
}

func TestTriggerSync(t *testing.T) {
	f, srv := newFake(t)
	raw := toolConfig(srv.URL, map[string]any{"connections": []any{connID}})
	plan, result := planAndExecute(t, raw, req(toolTriggerSync, map[string]any{"connection_id": connID}))
	assert.Equal(t, "connection/"+connID, plan.Target)
	assert.NotEmpty(t, plan.Warnings)
	assert.Contains(t, f.writes, "POST /jobs")
	var j job
	require.NoError(t, json.Unmarshal(result.After, &j))
	assert.Equal(t, "sync", j.JobType)
	assert.Nil(t, result.Undo)

	// The new job is pending, so a second sync is refused at planning.
	_, err := (&Source{}).PlanTool(context.Background(), raw, req(toolTriggerSync, map[string]any{"connection_id": connID}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestToolScope(t *testing.T) {
	f, srv := newFake(t)
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig(srv.URL, nil), req(toolTriggerSync, map[string]any{"connection_id": connID}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
	assert.NotContains(t, f.requests, "GET /connections/"+connID, "refused before anything is read")

	// A connection outside the configured workspaces is refused even when listed in tools.connections.
	raw := toolConfig(srv.URL, map[string]any{"connections": []any{connID}})
	raw["workspaces"] = []any{"99999999-9999-4999-8999-999999999999"}
	_, err = (&Source{}).PlanTool(context.Background(), raw, req(toolDisableConnection, map[string]any{"connection_id": connID}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))
}

func TestClearNeedsAllowClear(t *testing.T) {
	f, srv := newFake(t)
	_, err := (&Source{}).PlanTool(context.Background(), toolConfig(srv.URL, map[string]any{"connections": []any{connID}}), req(toolClearConnection, map[string]any{"connection_id": connID}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	plan, _ := planAndExecute(t, toolConfig(srv.URL, map[string]any{"connections": []any{connID}, "allow_clear": true}), req(toolClearConnection, map[string]any{"connection_id": connID}))
	assert.Contains(t, plan.Warnings[0], "cannot be undone")
	last := f.jobs[len(f.jobs)-1]
	assert.Equal(t, "clear", last["jobType"])
}

func TestDisableAndEnable(t *testing.T) {
	f, srv := newFake(t)
	raw := toolConfig(srv.URL, map[string]any{"connections": []any{connID}})
	_, result := planAndExecute(t, raw, req(toolDisableConnection, map[string]any{"connection_id": connID}))
	assert.Equal(t, "inactive", f.connections[0]["status"])
	require.NotNil(t, result.Undo)
	assert.Equal(t, toolEnableConnection, result.Undo.Tool)
	assert.Equal(t, map[string]any{"connection_id": connID}, result.Undo.Params)

	// Disabling again is refused: the connection is no longer active.
	_, err := (&Source{}).PlanTool(context.Background(), raw, req(toolDisableConnection, map[string]any{"connection_id": connID}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	_, result = planAndExecute(t, raw, req(toolEnableConnection, map[string]any{"connection_id": connID}))
	assert.Equal(t, "active", f.connections[0]["status"])
	assert.Equal(t, toolDisableConnection, result.Undo.Tool)
}

// A write whose target moved on after the plan is refused, and nothing is written.
func TestStalePrecondition(t *testing.T) {
	f, srv := newFake(t)
	raw := toolConfig(srv.URL, map[string]any{"connections": []any{connID}})
	s := &Source{}
	r := req(toolTriggerSync, map[string]any{"connection_id": connID})
	plan, err := s.PlanTool(context.Background(), raw, r)
	require.NoError(t, err)
	f.jobs = append(f.jobs, map[string]any{"jobId": 8, "status": "failed", "jobType": "sync", "startTime": "2026-12-01T01:00:00Z", "connectionId": connID})
	r.Precondition = plan.Precondition
	_, err = s.ExecuteTool(context.Background(), raw, r)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.NotContains(t, f.writes, "POST /jobs")
}

func TestCancelJob(t *testing.T) {
	f, srv := newFake(t)
	f.jobs = append(f.jobs, map[string]any{"jobId": 9, "status": "running", "jobType": "sync", "startTime": "2026-12-01T02:00:00Z", "connectionId": connID})
	raw := toolConfig(srv.URL, map[string]any{"connections": []any{connID}})
	plan, _ := planAndExecute(t, raw, req(toolCancelJob, map[string]any{"job_id": 9}))
	assert.Equal(t, "job/9", plan.Target)
	assert.Contains(t, f.writes, "DELETE /jobs/9")

	_, err := (&Source{}).PlanTool(context.Background(), raw, req(toolCancelJob, map[string]any{"job_id": 7}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "a finished job cannot be cancelled")
}

func TestReadTools(t *testing.T) {
	f, srv := newFake(t)
	f.jobs = append(f.jobs, map[string]any{"jobId": 8, "status": "failed", "jobType": "sync", "startTime": "2026-12-01T01:00:00Z", "connectionId": connID})
	s := &Source{}
	raw := toolConfig(srv.URL, nil)

	result, err := s.ExecuteTool(context.Background(), raw, req(toolGetJob, map[string]any{"job_id": 7}))
	require.NoError(t, err)
	var j job
	require.NoError(t, json.Unmarshal(result.Output, &j))
	assert.Equal(t, int64(7), j.JobID)
	assert.Equal(t, int64(10), j.RowsSynced)

	result, err = s.ExecuteTool(context.Background(), raw, req(toolListJobs, map[string]any{"connection_id": connID, "limit": 5, "status": "failed"}))
	require.NoError(t, err)
	var out struct {
		Jobs []job `json:"jobs"`
	}
	require.NoError(t, json.Unmarshal(result.Output, &out))
	require.Len(t, out.Jobs, 1)
	assert.Equal(t, int64(8), out.Jobs[0].JobID)
	assert.Equal(t, []string{"POST /applications/token", "POST /applications/token"}, f.writes, "reads write nothing")

	// A read is never planned.
	_, err = s.PlanTool(context.Background(), raw, req(toolGetJob, map[string]any{"job_id": 7}))
	assert.Error(t, err)
}
