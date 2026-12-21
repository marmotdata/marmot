package main

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary as Marmot does, so the trigger manifest survives the gRPC boundary and the SDK's start-up checks, and a config is validated across it.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "vanta", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.False(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	require.Len(t, meta.Triggers, 1)
	assert.Equal(t, "test_failed", meta.Triggers[0].Name)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"client_id": "vci_1", "client_secret": "secret"})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"client_id": "vci_1"})
	assert.Error(t, err)
}
