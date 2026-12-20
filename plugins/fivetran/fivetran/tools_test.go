package fivetran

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

func TestToolManifest(t *testing.T) {
	specs := ToolSpecs()
	require.NoError(t, pluginsdk.ValidateManifest(specs))
	byName := map[string]pluginsdk.ToolSpec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	assert.True(t, byName[toolConnectionStatus].ReadOnly())
	assert.True(t, byName[toolSyncHistory].ReadOnly())
	assert.Equal(t, pluginsdk.RiskBounded, byName[toolTriggerSync].Risk)
	assert.Equal(t, pluginsdk.ReversibilitySelfHealing, byName[toolTriggerSync].Reversibility)
	assert.Equal(t, toolResume, byName[toolPause].Inverse)
	assert.Equal(t, toolPause, byName[toolResume].Inverse)
	assert.Equal(t, pluginsdk.ReversibilityIrreversible, byName[toolResyncTable].Reversibility)
	assert.Equal(t, pluginsdk.RiskCostly, byName[toolResyncTable].Risk)

	// A connection ID cannot carry a path.
	_, err := pluginsdk.CheckToolRequest(specs, toolReq(toolConnectionStatus, map[string]any{"connection_id": "../groups"}), true)
	assert.Error(t, err)
}

func TestReadConnectionStatus(t *testing.T) {
	f := newFake(t)
	res, err := f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolConnectionStatus, map[string]any{"connection_id": "conn_pg"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, "conn_pg", out["connection_id"])
	assert.Equal(t, "scheduled", out["sync_state"])
	assert.Equal(t, "2026-12-01T10:00:00Z", out["succeeded_at"])
	assert.Equal(t, []any{}, out["warnings"])

	_, err = f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolConnectionStatus, map[string]any{"connection_id": "missing"}))
	assert.Equal(t, codes.NotFound, status.Code(err))
}

func TestReadSyncHistory(t *testing.T) {
	f := newFake(t)
	f.set("GET /v1/connections/conn_pg/sync-history", map[string]any{"items": []any{
		map[string]any{"sync_id": "s2", "start": "2026-12-01T09:00:00Z", "end": "2026-12-01T10:00:00Z", "status": "COMPLETED"},
		map[string]any{"sync_id": "s1", "start": "2026-11-30T09:00:00Z", "end": "2026-11-30T10:00:00Z", "status": "FAILED", "reason": "source unreachable"},
	}})
	res, err := f.source().ExecuteTool(context.Background(), baseConfig(nil), toolReq(toolSyncHistory, map[string]any{"connection_id": "conn_pg", "limit": int64(1)}))
	require.NoError(t, err)
	var out struct {
		Syncs []syncRun `json:"syncs"`
	}
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, []syncRun{{SyncID: "s2", Start: "2026-12-01T09:00:00Z", End: "2026-12-01T10:00:00Z", Status: "COMPLETED"}}, out.Syncs)
}

func TestPauseAndUndo(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolPause, map[string]any{"connection_id": "conn_pg"})

	p, err := s.PlanTool(ctx, baseConfig(nil), req)
	require.NoError(t, err)
	assert.Equal(t, kindConnection, p.TargetKind)
	assert.JSONEq(t, `{"paused":false}`, string(p.Before))
	assert.JSONEq(t, `{"paused":true}`, string(p.After))
	assert.Equal(t, 0, f.calls("PATCH /v1/connections/conn_pg"), "a plan changes nothing")

	paused := map[string]any{"id": "conn_pg", "service": "postgres", "schema": "shop_pg", "group_id": "group_wh", "paused": true}
	f.set("PATCH /v1/connections/conn_pg", paused)
	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(ctx, baseConfig(nil), req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"paused":true}`, f.bodies["PATCH /v1/connections/conn_pg"])
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolResume, res.Undo.Tool)
	assert.Equal(t, map[string]any{"connection_id": "conn_pg"}, res.Undo.Params)

	// Once paused, the old plan is stale and a second pause is refused.
	f.set("GET /v1/connections/conn_pg", paused)
	_, err = s.ExecuteTool(ctx, baseConfig(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, 1, f.calls("PATCH /v1/connections/conn_pg"))

	resume := toolReq(toolResume, map[string]any{"connection_id": "conn_pg"})
	p, err = s.PlanTool(ctx, baseConfig(nil), resume)
	require.NoError(t, err)
	assert.NotEmpty(t, p.Warnings)
}

func TestTriggerSync(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolTriggerSync, map[string]any{"connection_id": "conn_pg"})
	p, err := s.PlanTool(ctx, baseConfig(nil), req)
	require.NoError(t, err)

	f.set("POST /v1/connections/conn_pg/sync", map[string]any{"result": "STARTED"})
	req.Precondition = p.Precondition
	res, err := s.ExecuteTool(ctx, baseConfig(nil), req)
	require.NoError(t, err)
	assert.Empty(t, res.Warnings)
	assert.JSONEq(t, `{"force":false}`, f.bodies["POST /v1/connections/conn_pg/sync"], "a running sync is never force-restarted")
	assert.Nil(t, res.Undo)

	// A sync that ended since the plan makes it stale.
	conn := map[string]any{"id": "conn_pg", "service": "postgres", "schema": "shop_pg", "group_id": "group_wh", "paused": false,
		"status": map[string]any{"sync_state": "scheduled"}, "succeeded_at": "2026-12-02T10:00:00Z", "failed_at": "2026-11-30T10:00:00Z"}
	f.set("GET /v1/connections/conn_pg", conn)
	_, err = s.ExecuteTool(ctx, baseConfig(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))

	_, err = s.PlanTool(ctx, baseConfig(nil), toolReq(toolTriggerSync, map[string]any{"connection_id": "conn_sf"}))
	assert.Equal(t, codes.FailedPrecondition, status.Code(err), "a paused connection does not sync")
}

func TestResyncTable(t *testing.T) {
	f := newFake(t)
	s := f.source()
	ctx := context.Background()
	req := toolReq(toolResyncTable, map[string]any{"connection_id": "conn_pg", "schema": "public", "table": "orders"})
	p, err := s.PlanTool(ctx, baseConfig(nil), req)
	require.NoError(t, err)
	assert.Equal(t, kindTable, p.TargetKind)
	assert.Equal(t, "table/conn_pg/public.orders", p.Target)
	assert.Contains(t, p.Summary, "shop_pg_public.orders")

	f.set("POST /v1/connections/conn_pg/schemas/tables/resync", map[string]any{})
	req.Precondition = p.Precondition
	_, err = s.ExecuteTool(ctx, baseConfig(nil), req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"public":["orders"]}`, f.bodies["POST /v1/connections/conn_pg/schemas/tables/resync"])

	for _, tc := range []map[string]any{
		{"connection_id": "conn_sf", "schema": "salesforce", "table": "account"},
		{"connection_id": "conn_pg", "schema": "public", "table": "audit"},
		{"connection_id": "conn_pg", "schema": "public", "table": "missing"},
	} {
		_, err := s.PlanTool(ctx, baseConfig(nil), toolReq(toolResyncTable, tc))
		assert.Equal(t, codes.FailedPrecondition, status.Code(err), "%v", tc)
	}

	req.Precondition = "v1:00000000000000000000000000000000"
	_, err = s.ExecuteTool(ctx, baseConfig(nil), req)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	assert.Equal(t, 1, f.calls("POST /v1/connections/conn_pg/schemas/tables/resync"))
}
