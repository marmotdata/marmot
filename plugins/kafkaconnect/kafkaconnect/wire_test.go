package kafkaconnect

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

// The compiled plugin, over the gRPC protocol Marmot speaks, reports its tools and triggers, discovers the fake worker as before, and runs the read and a planned pause with its undo. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFakeConnect().with(ordersSinkWithTwoTasks).with(fileSourceFixture)
	server := f.start(t)
	bin := plugintest.Build(t, "..")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Len(t, meta.Tools, len(ToolSpecs()))
	assert.Len(t, meta.Triggers, len(TriggerSpecs()))

	plain := pluginsdk.RawConfig{"host": server.URL}
	cfg := pluginsdk.RawConfig{"host": server.URL, "tools": map[string]any{"connectors": []any{"orders-sink"}}}
	before, err := bin.Discover(ctx, plain)
	require.NoError(t, err)
	withTools, err := bin.Discover(ctx, cfg)
	require.NoError(t, err)
	assert.Len(t, withTools.Assets, len(before.Assets))

	res, err := bin.ExecuteTool(ctx, cfg, toolReq(toolGetConnectorStatus, map[string]any{"connector": "orders-sink"}))
	require.NoError(t, err)
	assert.True(t, res.Untrusted)
	assert.NotContains(t, string(res.Output), "s3cret-value")

	// Without an entry in tools.connectors the plan is refused.
	_, err = bin.PlanTool(ctx, cfg, toolReq(toolPauseConnector, map[string]any{"connector": "orders-file-source"}))
	assert.Equal(t, codes.PermissionDenied, status.Code(err))

	req := toolReq(toolPauseConnector, map[string]any{"connector": "orders-sink"})
	plan, err := bin.PlanTool(ctx, cfg, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	res, err = bin.ExecuteTool(ctx, cfg, req)
	require.NoError(t, err)
	require.NotNil(t, res.Undo)
	assert.Equal(t, statePaused, f.status("orders-sink").Connector.State)

	undo := toolReq(res.Undo.Tool, res.Undo.Params)
	plan, err = bin.PlanTool(ctx, cfg, undo)
	require.NoError(t, err)
	undo.Precondition = plan.Precondition
	_, err = bin.ExecuteTool(ctx, cfg, undo)
	require.NoError(t, err)
	assert.Equal(t, stateRunning, f.status("orders-sink").Connector.State)
}
