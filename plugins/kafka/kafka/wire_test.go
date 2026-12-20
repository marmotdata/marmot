package kafka

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, reports its tools and triggers, discovers the fake cluster exactly as before, and runs a read tool and a planned write with its undo. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFakeCluster(t)
	f.seed()
	bin := plugintest.Build(t, "..")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Len(t, meta.Tools, len(ToolSpecs()))
	assert.Len(t, meta.Triggers, len(TriggerSpecs()))

	// Discovery with the default config is what it was before tools: the tools setting only bounds tools.
	plain, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	cfg := f.config(map[string]any{"tools": map[string]any{"topics": []any{"orders"}}})
	withTools, err := bin.Discover(ctx, cfg)
	require.NoError(t, err)
	assert.Len(t, plain.Assets, 2)
	assert.Equal(t, len(plain.Assets), len(withTools.Assets))

	res, err := bin.ExecuteTool(ctx, cfg, toolReq(toolGroupLag, map[string]any{"group": "billing"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, float64(30), out["total_lag"])

	req := toolReq(toolSetRetention, map[string]any{"topic": "orders", "retention_ms": 7200000})
	plan, err := bin.PlanTool(ctx, cfg, req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"retention_ms":"86400000"}`, string(plan.Before))
	req.Precondition = plan.Precondition
	res, err = bin.ExecuteTool(ctx, cfg, req)
	require.NoError(t, err)
	require.NotNil(t, res.Undo)

	undo := toolReq(res.Undo.Tool, res.Undo.Params)
	plan, err = bin.PlanTool(ctx, cfg, undo)
	require.NoError(t, err)
	assert.JSONEq(t, `{"retention_ms":"7200000"}`, string(plan.Before))
	undo.Precondition = plan.Precondition
	_, err = bin.ExecuteTool(ctx, cfg, undo)
	require.NoError(t, err)
	v, _ := f.retention("orders")
	assert.Equal(t, "86400000", v)
}
