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
	assert.Equal(t, "entraid", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 3)
	assert.Len(t, meta.SignIn, 3)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	ids := pluginsdk.RawConfig{"tenant_id": "6b1e0000-0000-4000-8000-00000000000a", "client_id": "6b1e0000-0000-4000-8000-00000000000b", "client_secret": "s"}
	_, err = bin.Validate(ctx, ids)
	require.NoError(t, err)
	ids["graph_host"] = "graph.evil.example"
	_, err = bin.Validate(ctx, ids)
	assert.Error(t, err)
}
