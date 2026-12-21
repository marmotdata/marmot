package gitbook

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The built binary serves its manifests, discovery and tools over the real wire protocol, and refuses a write without a precondition or an ID outside the manifest's pattern before the plugin sees it.
func TestBinaryOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	bin := plugintest.Build(t, "..")
	ctx := context.Background()
	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "gitbook", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 5)
	assert.Len(t, meta.Triggers, 1)
	assert.Len(t, meta.AssetSchemas, 5)
	assert.Equal(t, pluginsdk.ManifestDigest(ToolSpecs()), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	// The binary has no base-URL setting, so discovery over the wire is covered by the e2e suite; here the config is validated across the boundary.
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "x", "spaces": []string{"sp1"}})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "x", "spaces": []string{"../orgs"}})
	assert.Error(t, err)

	f := newFake(t)
	_, err = bin.ExecuteTool(ctx, f.toolConfig(), toolReq(toolProposePageChange, map[string]any{"space_id": "sp1", "page_id": "p2", "subject": "x", "markdown": "y"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "precondition")
	_, err = bin.ExecuteTool(ctx, f.toolConfig(), toolReq(toolReadPage, map[string]any{"space_id": "sp1", "page_id": "../../orgs"}))
	require.Error(t, err, "an ID outside the manifest's pattern is refused by Serve")
	assert.Empty(t, f.paths())
}
