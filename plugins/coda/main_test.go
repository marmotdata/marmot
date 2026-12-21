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
	assert.Equal(t, "coda", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.True(t, meta.SupportsDataPreview)
	assert.Len(t, meta.Tools, 3)
	assert.Len(t, meta.Triggers, 1)
	assert.Len(t, meta.AssetSchemas, 6)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "t", "docs": []string{"AbCDeFGH"}, "tools": map[string]any{"docs": []string{"AbCDeFGH"}}})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "t", "docs": []string{"a/b"}})
	assert.Error(t, err)

	// A preview that is off is refused across the boundary with its code intact.
	_, _, err = bin.FetchSampleData(ctx, pluginsdk.RawConfig{"token": "t"}, &pluginsdk.Asset{Type: "Table", Metadata: map[string]any{"doc_id": "AbCDeFGH", "table_id": "grid-x"}})
	assert.ErrorContains(t, err, "preview is off")
}
