package box

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves its tools and triggers over the real wire protocol, and refuses a write that carries no precondition, or a parameter outside its manifest, before the plugin sees it.
func TestBinaryOverTheWire(t *testing.T) {
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), meta.ToolsDigest)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)

	_, err = bin.Validate(ctx, ccgConfig(map[string]any{"folders": []any{"100"}}))
	require.NoError(t, err)

	_, err = bin.ExecuteTool(ctx, toolConfig(), toolReq(toolSetClassification, map[string]any{"file_id": "400", "classification": "Public"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "precondition")

	_, err = bin.ExecuteTool(ctx, toolConfig(), toolReq(toolSearchFiles, map[string]any{"query": "acme", "folder_id": "../1"}))
	require.Error(t, err, "a folder outside the manifest's pattern is refused by Serve")
}
