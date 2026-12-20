package main

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary as Marmot does, so the manifests survive the gRPC boundary and the SDK's start-up checks, and a config is validated across it.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "redshift", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsQuery)
	assert.True(t, meta.SupportsDataPreview)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 5)
	assert.Len(t, meta.Triggers, 1)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"cluster_identifier": "analytics-prod", "credentials": map[string]any{"region": "eu-west-1"}})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"credentials": map[string]any{"region": "eu-west-1"}})
	assert.Error(t, err)
}
