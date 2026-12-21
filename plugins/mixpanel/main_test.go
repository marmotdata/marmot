package main

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary as Marmot does, so the metadata survives the gRPC boundary and the SDK's start-up checks, and a config is validated across it.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "mixpanel", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.False(t, meta.SupportsTools)
	assert.False(t, meta.SupportsTriggers)
	assert.Len(t, meta.AssetSchemas, 5)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"project_id": "4242", "username": "u", "secret": "s", "region": "in"})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"project_id": "4242", "username": "u", "secret": "s", "region": "apac"})
	assert.Error(t, err)
}
