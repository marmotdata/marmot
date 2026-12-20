package posthog

import (
	"context"
	"os"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, discovers the fake PostHog, reads an insight's result and plans and runs a flag switch. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	f.routes["GET "+apiPath(webApp, "insights/AbC12xYz/")] = map[string]any{"id": 101, "short_id": "AbC12xYz", "name": "Weekly pageviews", "result": []any{map[string]any{"label": "$pageview", "count": 42}}}
	f.patch = func(string, map[string]any) any {
		return map[string]any{"id": 401, "key": "new-checkout", "active": false}
	}
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: []string{"HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}})
	ctx := context.Background()

	found, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, found.Assets, 26)
	assert.Len(t, found.Lineage, 38)

	config := toolConfig(f)
	read, err := bin.ExecuteTool(ctx, config, request(toolInsightResult, map[string]any{"project_id": int64(webApp), "short_id": "AbC12xYz"}))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)
	assert.Contains(t, string(read.Output), `"count":42`)

	req := request(toolDisableFlag, map[string]any{"project_id": int64(webApp), "flag_key": "new-checkout"})
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, toolEnableFlag, done.Undo.Tool)
}
