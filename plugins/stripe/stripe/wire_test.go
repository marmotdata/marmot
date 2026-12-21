package stripe

import (
	"context"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, passes the SDK's start-up checks, validates a config, discovers the fake account and runs the read tool and a planned write. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}})
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "stripe", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 2)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"api_key": "pk_live_publishable"})
	assert.Error(t, err)

	found, err := bin.Discover(ctx, f.config(map[string]any{"objects": []any{"refund"}}))
	require.NoError(t, err)
	assert.Len(t, found.Assets, 6)
	assert.Len(t, found.Lineage, 5)

	config := toolConfig(f, map[string]any{"products": []any{"prod_basic"}, "read_balance": true})
	read, err := bin.ExecuteTool(ctx, config, request(toolBalanceSummary, nil))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)

	req := request(toolSetProductActive, map[string]any{"product_id": "prod_basic", "active": false})
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, true, done.Undo.Params["active"])
	assert.Equal(t, false, f.products["prod_basic"]["active"])
}
