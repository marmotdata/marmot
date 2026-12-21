package wikijs

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves discovery, tools and triggers over the real wire protocol, and refuses a write that carries no precondition, or a path outside the manifest's pattern, before the plugin sees it.
func TestBinaryOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "wikijs", meta.ID)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), meta.ToolsDigest)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)

	f := newFake(t)
	result, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 7)
	assert.Len(t, result.Documentation, 4)

	read, err := bin.ExecuteTool(ctx, f.toolConfig(), toolReq(toolReadPage, map[string]any{"locale": "en", "path": "engineering/runbooks"}))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)

	_, err = bin.ExecuteTool(ctx, f.toolConfig(), toolReq(toolUpdatePage, map[string]any{"locale": "en", "path": "engineering/runbooks", "content": "x"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "precondition")

	_, err = bin.PlanTool(ctx, f.toolConfig(), toolReq(toolUpdatePage, map[string]any{"locale": "en", "path": "engineering/../home", "content": "x"}))
	require.Error(t, err, "a path outside the manifest's pattern is refused by Serve")
	assert.Empty(t, f.updates)
}
