package main

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary as Marmot does, so the metadata and trigger manifest survive the gRPC boundary and the SDK's start-up checks, and a config is validated across it.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "onetrust", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.Federates)
	assert.False(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.AssetSchemas, 6)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"hostname": "app.onetrust.com", "client_id": "id", "client_secret": "s"})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"hostname": "app.onetrust.com", "client_id": "id"})
	assert.Error(t, err)
}
