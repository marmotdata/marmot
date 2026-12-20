package mediawiki

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves discovery, tools and triggers over the real wire protocol, and refuses a write that carries no precondition, or a title outside the manifest's pattern, before the plugin sees it.
func TestBinaryOverTheWire(t *testing.T) {
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), meta.ToolsDigest)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)

	f := newFake(t)
	seedWiki(f)
	result, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 8) // the wiki, the main namespace, three categories and three pages

	read, err := bin.ExecuteTool(ctx, f.toolConfig(), toolReq(toolReadPage, map[string]any{"title": "Orders"}))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)

	_, err = bin.ExecuteTool(ctx, f.toolConfig(), toolReq(toolEditPage, map[string]any{"title": "Orders", "text": "x"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "precondition")

	_, err = bin.ExecuteTool(ctx, f.toolConfig(), toolReq(toolReadPage, map[string]any{"title": "Orders|User:Ada"}))
	require.Error(t, err, "a title outside the manifest's pattern is refused by Serve")
	assert.Empty(t, f.callsWith("titles", "Orders|User:Ada"))
	assert.Empty(t, f.edits)
}
