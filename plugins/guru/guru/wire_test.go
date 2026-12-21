package guru

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves its manifests and refuses a write without a precondition or an ID outside the manifest's pattern before the plugin sees it.
func TestBinaryOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "guru", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 5)
	assert.Len(t, meta.Triggers, 1)
	assert.Len(t, meta.AssetSchemas, 3)
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), meta.ToolsDigest)

	// The binary has no base-URL setting, so discovery over the wire is covered by the e2e suite; here the config is validated across the boundary.
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"username": testUser, "token": "x", "collections": []string{col1}})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"username": testUser, "token": "x", "collections": []string{"../cards"}})
	assert.Error(t, err)

	f := newFake(t)
	_, err = bin.ExecuteTool(ctx, f.toolConfig(), toolReq(toolVerifyCard, map[string]any{"card_id": c5}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "precondition")
	_, err = bin.ExecuteTool(ctx, f.toolConfig(), toolReq(toolReadCard, map[string]any{"card_id": "../../teams"}))
	require.Error(t, err, "an ID outside the manifest's pattern is refused by Serve")
	assert.Empty(t, f.paths())
}
