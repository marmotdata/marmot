package census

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

func run(id int, st string, extra map[string]any) map[string]any {
	r := map[string]any{"id": id, "sync_id": 30, "status": st, "created_at": "2026-12-01T10:00:00.000Z", "updated_at": "2026-12-01T10:01:00.000Z",
		"completed_at": "2026-12-01T10:01:00.000Z", "full_sync": false, "canceled": false, "records_processed": 10, "records_updated": 8, "records_failed": 2,
		"sync_trigger_reason": map[string]any{"ui_tag": "Manual", "ui_detail": "Manually triggered by ada@example.com"}}
	for k, v := range extra {
		r[k] = v
	}
	return r
}

func syncWith(n int, changes map[string]any) map[string]any {
	s := testSync(n)
	for k, v := range changes {
		s[k] = v
	}
	return map[string]any{"status": "success", "data": s}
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
	assert.Equal(t, toolUnpauseSync, byName[toolPauseSync].Inverse)
	assert.Equal(t, toolPauseSync, byName[toolUnpauseSync].Inverse)

	// A sync ID cannot carry a path.
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolSyncStatus, map[string]any{"sync_id": "../datasets"}), true)
	assert.Error(t, err)
}

func TestReadSyncStatus(t *testing.T) {
	f := newFake(t)
	f.set("GET /syncs/30/sync_runs", page(run(502, "completed", nil)))
	f.set("GET /sync_runs/501", map[string]any{"status": "success", "data": run(501, "failed", map[string]any{"error_code": "INVALID_EMAIL", "error_message": "Email is not valid", "error_detail": "row 4"})})
	f.set("GET /sync_runs/601", map[string]any{"status": "success", "data": run(601, "completed", map[string]any{"sync_id": 31})})

	res, err := f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolSyncStatus, map[string]any{"sync_id": "30"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "up to date", out["status"])
	assert.Equal(t, false, out["paused"])
	assert.Equal(t, "at 10:30", out["schedule"])
	last := out["last_run"].(map[string]any)
	assert.Equal(t, float64(502), last["id"])
	assert.Equal(t, "Manual", last["trigger"])
	assert.NotContains(t, string(res.Output), "ada@example.com", "the run's trigger detail names a person")
	assert.Equal(t, "order=desc&page=1&per_page=1", f.queries["GET /syncs/30/sync_runs"][0])

	res, err = f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolSyncStatus, map[string]any{"sync_id": "30", "run_id": int64(501)}))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(res.Output, &out))
	r := out["run"].(map[string]any)
	assert.Equal(t, "INVALID_EMAIL: Email is not valid", r["error"])
	assert.Equal(t, "row 4", r["error_detail"])
	assert.Equal(t, float64(2), r["records_failed"])

	_, err = f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolSyncStatus, map[string]any{"sync_id": "30", "run_id": int64(601)}))
	assert.Equal(t, codes.NotFound, status.Code(err), "a run of another sync")
	_, err = f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolSyncStatus, map[string]any{"sync_id": "30", "run_id": int64(9)}))
	assert.Equal(t, codes.NotFound, status.Code(err), "a run that does not exist")
	_, err = f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolSyncStatus, map[string]any{"sync_id": "99"}))
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestListSyncRunsAppliesTheWindow(t *testing.T) {
	f := newFake(t)
	f.set("GET /syncs/30/sync_runs", page(
		run(3, "failed", map[string]any{"created_at": "2026-12-19T10:00:00.000Z", "error_message": "boom"}),
		run(2, "completed", map[string]any{"created_at": "2026-12-18T10:00:00.000Z"}),
		run(1, "completed", map[string]any{"created_at": "2026-11-01T10:00:00.000Z"}),
	))
	now := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	c := newClient(f.srv.Client(), f.srv.URL+"/api/v2", testToken)
	res, err := readRuns(context.Background(), c, toolReq(toolListRuns, map[string]any{"sync_id": "30", "limit": int64(3), "within_hours": int64(72)}), now)
	require.NoError(t, err)
	var out struct {
		Runs []runView `json:"runs"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	require.Len(t, out.Runs, 2)
	assert.Equal(t, int64(3), out.Runs[0].ID)
	assert.Equal(t, "boom", out.Runs[0].Error)
	assert.Equal(t, int64(2), out.Runs[1].ID)
	assert.Equal(t, "order=desc&page=1&per_page=3", f.queries["GET /syncs/30/sync_runs"][0])
}

func TestWritesNeedTheSyncInScope(t *testing.T) {
	f := newFake(t)
	for _, tool := range []string{toolTriggerSync, toolFullResync, toolPauseSync, toolUnpauseSync} {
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
	f.set("GET /syncs/30/sync_runs", page(run(500, "completed", nil)))
	f.set("POST /syncs/30/trigger", map[string]any{"status": "success", "data": map[string]any{"sync_run_id": 777}})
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
	assert.Equal(t, []string{""}, f.queries["POST /syncs/30/trigger"], "a plain run asks for no full sync")

	// A run that finished since the plan makes it stale.
	f.set("GET /syncs/30/sync_runs", page(run(501, "completed", nil)))
	_, err = s.ExecuteTool(ctx, writable(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, 1, f.calls("POST /syncs/30/trigger"))

	// A run in progress or a paused sync is refused.
	f.set("GET /syncs/30/sync_runs", page(run(502, "working", map[string]any{"completed_at": nil})))
	_, err = s.PlanTool(ctx, writable(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	_, err = s.PlanTool(ctx, writable(nil), toolReq(toolTriggerSync, map[string]any{"sync_id": "32"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "sync 32 is paused")
}

func TestFullResync(t *testing.T) {
	f := newFake(t)
	f.set("GET /syncs/30/sync_runs", page())
	f.set("POST /syncs/30/trigger", map[string]any{"status": "success", "data": map[string]any{"sync_run_id": 778}})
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
	assert.Equal(t, []string{"force_full_sync=true"}, f.queries["POST /syncs/30/trigger"])

	// Census runs no full sync for an append sync.
	f.set("GET /syncs/30", syncWith(30, map[string]any{"operation": "append"}))
	_, err = s.PlanTool(ctx, cfg, req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
}

func TestPauseAndUndo(t *testing.T) {
	f := newFake(t)
	paused := syncWith(30, map[string]any{"paused": true})
	paused["status"] = "updated"
	f.set("PATCH /syncs/30", paused)
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolPauseSync, map[string]any{"sync_id": "30"})

	p, err := s.PlanTool(ctx, writable(nil), req)
	require.NoError(t, err)
	assert.Equal(t, "- paused: false\n+ paused: true\n", p.Diff)
	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(ctx, writable(nil), req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"paused": true}`, f.body("PATCH /syncs/30"))
	assert.JSONEq(t, `{"paused": true}`, string(res.After))
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolUnpauseSync, res.Undo.Tool)
	assert.Equal(t, map[string]any{"sync_id": "30"}, res.Undo.Params)

	// Pausing a paused sync is refused; unpausing it is the undo.
	f.set("GET /syncs/30", syncWith(30, map[string]any{"paused": true}))
	_, err = s.PlanTool(ctx, writable(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	unpaused := syncWith(30, nil)
	unpaused["status"] = "updated"
	f.set("PATCH /syncs/30", unpaused)
	undo := toolReq(toolUnpauseSync, map[string]any{"sync_id": "30"})
	p, err = s.PlanTool(ctx, writable(nil), undo)
	require.NoError(t, err)
	undo.Precondition = p.Precondition
	_, err = s.ExecuteTool(ctx, writable(nil), undo)
	require.NoError(t, err)
	assert.JSONEq(t, `{"paused": false}`, f.body("PATCH /syncs/30"))
}
