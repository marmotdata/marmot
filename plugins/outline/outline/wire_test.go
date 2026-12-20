package outline

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves discovery, tools and triggers over the real wire protocol, and refuses a write that carries no precondition before the plugin sees it.
func TestBinaryOverTheWire(t *testing.T) {
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), meta.ToolsDigest)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)

	f := workspaceFake(t)
	result, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 6)

	d := docFake(t)
	read, err := bin.ExecuteTool(ctx, d.config(nil), toolReq(toolReadDocument, map[string]any{"document_id": docRunbooks}))
	require.NoError(t, err)
	assert.True(t, read.Untrusted)

	_, err = bin.ExecuteTool(ctx, d.toolConfig(), toolReq(toolUpdateDocument, map[string]any{"document_id": docRunbooks, "text": "x"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "precondition")

	_, err = bin.ExecuteTool(ctx, d.toolConfig(), toolReq(toolReadDocument, map[string]any{"document_id": "../users.list"}))
	require.Error(t, err, "an ID outside the manifest's pattern is refused by Serve")
	assert.Empty(t, d.callsTo("users.list"))
}
