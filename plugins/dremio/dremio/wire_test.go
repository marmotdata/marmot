package dremio

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, discovers the fixture catalog, runs a read tool and plans and runs a write tool, so the manifest checks Serve makes before a tool reaches the plugin, and the codes errors cross the wire with, are covered too. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f, refl := reflectionFake(t)
	bin := plugintest.Build(t, "..")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "dremio", meta.ID)
	assert.Len(t, meta.Tools, len(ToolSpecs()))
	assert.Len(t, meta.Triggers, 1)
	assert.True(t, meta.SupportsQuery)

	res, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, res.Assets, 8)

	cfg := toolsConfig(f)
	read, err := bin.ExecuteTool(ctx, cfg, toolReq(toolReflectionStatus, map[string]any{"dataset": "analytics.orders_enriched"}))
	require.NoError(t, err)
	assert.Contains(t, string(read.Output), `"reflection_id":"refl-1"`)

	req := toolReq(toolDisableReflection, map[string]any{"reflection_id": "refl-1"})
	plan, err := bin.PlanTool(ctx, cfg, req)
	require.NoError(t, err)
	stale := req
	stale.Precondition = "sha256:other"
	_, err = bin.ExecuteTool(ctx, cfg, stale)
	assert.Equal(t, codes.FailedPrecondition, status.Code(err))
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, cfg, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, toolEnableReflection, done.Undo.Tool)
	assert.Equal(t, false, (*refl)["enabled"])

	// Serve refuses a parameter outside the manifest before the plugin sees it.
	_, err = bin.PlanTool(ctx, cfg, toolReq(toolRefreshMetadata, map[string]any{"dataset": `shop_pg.sales."orders"; DROP TABLE x`}))
	assert.Error(t, err)
	_, err = bin.PlanTool(ctx, cfg, pluginsdk.ToolRequest{Tool: toolRefreshMetadata, Params: map[string]any{"dataset": "shop_pg.sales.orders"}, Identity: "a"})
	assert.Error(t, err, "a request without its task run is refused")
	assert.Empty(t, f.sqlCalls())
}
