package discourse

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves discovery, tools and triggers over the real wire protocol, and refuses a write that carries no precondition, or a category outside the manifest's pattern, before the plugin sees it.
func TestBinaryOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "discourse", meta.ID)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), meta.ToolsDigest)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)

	f := newFake(t)
	result, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 11) // three categories, two tags, a tag group, two groups and the wiki, pinned and banner topics

	search, err := bin.ExecuteTool(ctx, f.toolConfig(), toolReq(toolSearchTopics, map[string]any{"query": "orders"}))
	require.NoError(t, err)
	assert.True(t, search.Untrusted)

	_, err = bin.ExecuteTool(ctx, f.toolConfig(), toolReq(toolCreateTopic, map[string]any{"category": "engineering", "title": "A title long enough", "text": "x"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "precondition")

	_, err = bin.PlanTool(ctx, f.toolConfig(), toolReq(toolCreateTopic, map[string]any{"category": "engineering/../staff", "title": "t", "text": "x"}))
	require.Error(t, err, "a category outside the manifest's pattern is refused by Serve")
	assert.Empty(t, f.posts)
}
