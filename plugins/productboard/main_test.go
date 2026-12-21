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
	assert.Equal(t, "productboard", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.False(t, meta.SupportsDataPreview)
	assert.Len(t, meta.Tools, 3)
	assert.Len(t, meta.Triggers, 1)
	assert.Len(t, meta.AssetSchemas, 7)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	product := "0f8e2a52-6c1b-4a51-9e4f-3d2b1c0a9f87"
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "t", "products": []string{product}, "tools": map[string]any{"products": []string{product}}})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "t", "products": []string{"payments"}})
	assert.Error(t, err)

	// A tool outside the scope is refused across the boundary with its code intact, before any call to Productboard.
	_, err = bin.PlanTool(ctx, pluginsdk.RawConfig{"token": "t"}, pluginsdk.ToolRequest{Tool: "delete_feature", Params: map[string]any{"feature_id": product, "receipt": "00000000000000000000000000000000"}, Identity: "a@example.com", Origin: "task_run:1"})
	assert.ErrorContains(t, err, "receipt does not match")
}
