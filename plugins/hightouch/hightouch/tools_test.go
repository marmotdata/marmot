package hightouch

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

func writable(extra map[string]any) pluginsdk.RawConfig {
	tools := map[string]any{"syncs": []any{"30", "32"}}
	for k, v := range extra {
		tools[k] = v
	}
	return baseConfig(map[string]any{"tools": tools})
}

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	byName := map[string]pluginsdk.ToolSpec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	assert.True(t, byName[toolSyncStatus].ReadOnly())
	assert.True(t, byName[toolListRuns].ReadOnly())
	assert.Equal(t, pluginsdk.RiskBounded, byName[toolTriggerSync].Risk)
	assert.Equal(t, pluginsdk.ReversibilitySelfHealing, byName[toolTriggerSync].Reversibility)
	assert.Equal(t, pluginsdk.RiskCostly, byName[toolFullResync].Risk)
	assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[toolFullResync].Reversibility)
	assert.Equal(t, toolEnableSync, byName[toolDisableSync].Inverse)
	assert.Equal(t, toolDisableSync, byName[toolEnableSync].Inverse)

	// A sync ID cannot carry a path.
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolSyncStatus, map[string]any{"sync_id": "../models"}), true)
	assert.Error(t, err)
}

func TestReadSyncStatus(t *testing.T) {
	f := newFake(t)
	f.set("GET /syncs/30/runs", map[string]any{"hasMore": false, "data": []any{
		map[string]any{"id": 501, "status": "failed", "createdAt": "2026-12-01T10:00:00.000Z", "startedAt": "2026-12-01T10:00:00.000Z", "finishedAt": "2026-12-01T10:01:00.000Z",
			"querySize": 10, "completionRatio": 1, "plannedRows": map[string]any{"addedCount": 10, "changedCount": 0, "removedCount": 0},
			"successfulRows": map[string]any{"addedCount": 8, "changedCount": 0, "removedCount": 0}, "failedRows": map[string]any{"addedCount": 2, "changedCount": 0, "removedCount": 0},
			"error": "INVALID_EMAIL_ADDRESS"},
	}})
	res, err := f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolSyncStatus, map[string]any{"sync_id": "30", "run_id": int64(501)}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "success", out["status"])
	assert.Equal(t, false, out["disabled"])
	assert.Equal(t, "every 1 day", out["schedule"])
	run := out["run"].(map[string]any)
	assert.Equal(t, float64(501), run["id"])
	assert.Equal(t, "INVALID_EMAIL_ADDRESS", run["error"])
	assert.Contains(t, f.queries["GET /syncs/30/runs"][0], "runId=501")

	_, err = f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolSyncStatus, map[string]any{"sync_id": "30", "run_id": int64(9)}))
	assert.Equal(t, codes.NotFound, status.Code(err), "a run the sync does not have")
	_, err = f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolSyncStatus, map[string]any{"sync_id": "99"}))
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestListSyncRunsNewestFirst(t *testing.T) {
	f := newFake(t)
	f.set("GET /syncs/30/runs", map[string]any{"hasMore": false, "data": []any{
		map[string]any{"id": 1, "status": "success"},
		map[string]any{"id": 3, "status": "failed", "error": "boom"},
		map[string]any{"id": 2, "status": "warning"},
	}})
	res, err := f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolListRuns, map[string]any{"sync_id": "30", "limit": int64(2), "within_hours": int64(24)}))
	require.NoError(t, err)
	var out struct {
		Runs []runView `json:"runs"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Runs, 2)
	assert.Equal(t, int64(3), out.Runs[0].ID)
	assert.Equal(t, "boom", out.Runs[0].Error)
	assert.Equal(t, int64(2), out.Runs[1].ID)
	assert.Contains(t, f.queries["GET /syncs/30/runs"][0], "within=1440")
}

func TestWritesNeedTheSyncInScope(t *testing.T) {
	f := newFake(t)
	for _, tool := range []string{toolTriggerSync, toolFullResync, toolDisableSync, toolEnableSync} {
		_, err := f.source().PlanTool(context.Background(), baseConfig(nil), toolReq(tool, map[string]any{"sync_id": "30"}))
		assert.Equal(t, codes.PermissionDenied, status.Code(err), tool)
	}
	assert.Equal(t, 0, f.calls("GET /syncs/30"), "a sync out of scope is never read")

	_, err := f.source().PlanTool(context.Background(), writable(nil), toolReq(toolTriggerSync, map[string]any{"sync_id": "31"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "sync 31 is not in tools.syncs")

	_, err = f.source().PlanTool(context.Background(), writable(nil), toolReq(toolFullResync, map[string]any{"sync_id": "30"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "full resyncs are off unless allowed")
}

func TestTriggerSync(t *testing.T) {
	f := newFake(t)
	f.set("POST /syncs/30/trigger", map[string]any{"id": "777"})
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolTriggerSync, map[string]any{"sync_id": "30"})

	p, err := s.PlanTool(ctx, writable(nil), req)
	require.NoError(t, err)
	assert.Equal(t, "sync/30", p.Target)
	assert.NotEmpty(t, p.Precondition)
	assert.Equal(t, 0, f.calls("POST /syncs/30/trigger"), "planning changes nothing")

	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(ctx, writable(nil), req)
	require.NoError(t, err)
	assert.Contains(t, res.Summary, "777")
	assert.JSONEq(t, `{}`, f.body("POST /syncs/30/trigger"), "a plain run asks for no resync")

	// A run that finished since the plan makes it stale.
	moved := testSync(30)
	moved["lastRunAt"] = "2026-12-02T10:00:00.000Z"
	f.set("GET /syncs/30", moved)
	_, err = s.ExecuteTool(ctx, writable(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, 1, f.calls("POST /syncs/30/trigger"))

	// A run in progress or a disabled sync is refused.
	running := testSync(30)
	running["status"] = "processing"
	f.set("GET /syncs/30", running)
	_, err = s.PlanTool(ctx, writable(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	_, err = s.PlanTool(ctx, writable(nil), toolReq(toolTriggerSync, map[string]any{"sync_id": "32"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "sync 32 is disabled")
}

func TestFullResync(t *testing.T) {
	f := newFake(t)
	f.set("POST /syncs/30/trigger", map[string]any{"id": "778"})
	s := f.source()
	ctx := context.Background()
	cfg := writable(map[string]any{"allow_full_resync": true})
	req := toolReq(toolFullResync, map[string]any{"sync_id": "30"})
	p, err := s.PlanTool(ctx, cfg, req)
	require.NoError(t, err)
	assert.NotEmpty(t, p.Warnings)
	req.Precondition = p.Precondition
	_, err = s.ExecuteTool(ctx, cfg, req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"fullResync": true}`, f.body("POST /syncs/30/trigger"))
}

func TestDisableAndUndo(t *testing.T) {
	f := newFake(t)
	disabled := testSync(30)
	disabled["disabled"] = true
	f.set("PATCH /syncs/30", disabled)
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolDisableSync, map[string]any{"sync_id": "30"})

	p, err := s.PlanTool(ctx, writable(nil), req)
	require.NoError(t, err)
	assert.Equal(t, "- disabled: false\n+ disabled: true\n", p.Diff)
	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(ctx, writable(nil), req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"disabled": true}`, f.body("PATCH /syncs/30"))
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolEnableSync, res.Undo.Tool)
	assert.Equal(t, map[string]any{"sync_id": "30"}, res.Undo.Params)

	// Disabling a disabled sync is refused; enabling it is the undo.
	f.set("GET /syncs/30", disabled)
	_, err = s.PlanTool(ctx, writable(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	enabled := testSync(30)
	f.set("PATCH /syncs/30", enabled)
	undo := toolReq(toolEnableSync, map[string]any{"sync_id": "30"})
	p, err = s.PlanTool(ctx, writable(nil), undo)
	require.NoError(t, err)
	undo.Precondition = p.Precondition
	_, err = s.ExecuteTool(ctx, writable(nil), undo)
	require.NoError(t, err)
	assert.JSONEq(t, `{"disabled": false}`, f.body("PATCH /syncs/30"))
}
