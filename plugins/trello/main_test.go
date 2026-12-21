package main

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const board = "6a0000000000000000000001"

// TestOverTheWire runs the built binary as Marmot does, so the tool and trigger manifests survive the gRPC boundary and the SDK's start-up checks, and a config is validated across it.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "trello", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.True(t, meta.SupportsDataPreview)
	assert.Len(t, meta.Tools, 5)
	assert.Len(t, meta.Triggers, 2)
	assert.Len(t, meta.AssetSchemas, 2)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	creds := pluginsdk.RawConfig{"api_key": "trello-test-key", "token": "trello-test-token"}
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"api_key": "k", "token": "t", "workspaces": []string{"dataplatform"}, "tools": map[string]any{"boards": []string{board}}})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"api_key": "k", "token": "t", "workspaces": []string{"Data Platform"}})
	assert.Error(t, err)

	// A preview that is off is refused across the boundary with its code intact.
	_, _, err = bin.FetchSampleData(ctx, creds, &pluginsdk.Asset{Type: "Board", Metadata: map[string]any{"board_id": board}})
	assert.ErrorContains(t, err, "preview is off")
}
