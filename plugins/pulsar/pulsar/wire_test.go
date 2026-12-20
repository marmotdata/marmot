package pulsar

import (
	"context"
	"encoding/json"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, discovers the fake cluster and runs a read tool and a planned write with its undo. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	f.seed()
	srv := f.serve()
	cfg := f.config(srv, map[string]any{"tools": map[string]any{"scope": []any{"shop/orders"}}})
	exerciseTools(t, plugintest.Build(t, ".."), cfg, "persistent://shop/orders/created")

	result, err := plugintest.Build(t, "..").Discover(context.Background(), cfg)
	require.NoError(t, err)
	assert.Len(t, result.Assets, 11)
}

// TestCompiledPluginAgainstPulsar runs the same read and write against a real cluster: MARMOT_TEST_PULSAR_URL names its admin API, which must have the shop/orders namespace and the created topic the e2e fixture seeds (test/e2e/plugins/pulsar/fixture/seed.json).
func TestCompiledPluginAgainstPulsar(t *testing.T) {
	base := os.Getenv("MARMOT_TEST_PULSAR_URL")
	if base == "" {
		t.Skip("MARMOT_TEST_PULSAR_URL not set")
	}
	cfg := pluginsdk.RawConfig{"admin_url": base, "tools": map[string]any{"scope": []any{"shop/orders"}}}
	exerciseTools(t, plugintest.Build(t, ".."), cfg, "persistent://shop/orders/created")
}

func exerciseTools(t *testing.T, bin plugintest.Binary, cfg pluginsdk.RawConfig, topic string) {
	t.Helper()
	ctx := context.Background()

	res, err := bin.ExecuteTool(ctx, cfg, toolReq(toolTopicStats, map[string]any{"topic": topic}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	var out map[string]any
	require.NoError(t, json.Unmarshal(res.Output, &out))
	assert.Equal(t, topic, out["topic"])
	assert.Contains(t, out["subscriptions"], "billing")

	req := toolReq(toolSetTTL, map[string]any{"namespace": "shop/orders", "ttl_seconds": 7200})
	plan, err := bin.PlanTool(ctx, cfg, req)
	require.NoError(t, err)
	assert.JSONEq(t, `{"message_ttl_seconds":3600}`, string(plan.Before))
	req.Precondition = plan.Precondition
	res, err = bin.ExecuteTool(ctx, cfg, req)
	require.NoError(t, err)
	require.NotNil(t, res.Undo)
	assert.Equal(t, toolSetTTL, res.Undo.Tool)

	undo := toolReq(res.Undo.Tool, res.Undo.Params)
	plan, err = bin.PlanTool(ctx, cfg, undo)
	require.NoError(t, err)
	assert.JSONEq(t, `{"message_ttl_seconds":7200}`, string(plan.Before))
	assert.JSONEq(t, `{"message_ttl_seconds":3600}`, string(plan.After))
	undo.Precondition = plan.Precondition
	_, err = bin.ExecuteTool(ctx, cfg, undo)
	require.NoError(t, err)
}
