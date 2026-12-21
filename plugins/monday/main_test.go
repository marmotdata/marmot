package main

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary as Marmot does, so the tool and trigger manifests survive the gRPC boundary and the SDK's start-up checks, and a config is validated across it.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "monday", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.True(t, meta.SupportsDataPreview)
	assert.Len(t, meta.Tools, 4)
	assert.Len(t, meta.Triggers, 2)
	assert.Len(t, meta.AssetSchemas, 2)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "monday-test-token", "workspaces": []string{"1001"}, "tools": map[string]any{"boards": []string{"2001"}}})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "monday-test-token", "workspaces": []string{"marketing"}})
	assert.Error(t, err)

	// A preview that is off is refused across the boundary with its code intact.
	_, _, err = bin.FetchSampleData(ctx, pluginsdk.RawConfig{"token": "monday-test-token"}, &pluginsdk.Asset{Type: "Board", Metadata: map[string]any{"board_id": "2001"}})
	assert.ErrorContains(t, err, "preview is off")
}
