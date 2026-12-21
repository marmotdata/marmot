package main

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOverTheWire runs the built binary as Marmot does, so the tool and trigger manifests survive the gRPC boundary and the SDK's start-up checks, and a config and a tool's parameters are checked across it.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	ctx := context.Background()
	bin := plugintest.Build(t, ".")

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "dropbox", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 2)
	assert.Len(t, meta.Triggers, 1)
	assert.Len(t, meta.AssetSchemas, 2)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	tools := pluginsdk.RawConfig{"token": "t", "tools": map[string]any{"folders": []string{"/Policies"}}}
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "t", "folders": []string{"/Policies"}})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "t", "folders": []string{"Policies"}})
	assert.Error(t, err)

	_, err = bin.ExecuteTool(ctx, tools, pluginsdk.ToolRequest{Tool: "read_file", Params: map[string]any{"file_id": "../etc/passwd"}})
	require.Error(t, err, "a file ID outside the manifest's pattern is refused by Serve")
	_, err = bin.ExecuteTool(ctx, tools, pluginsdk.ToolRequest{Tool: "search_files", Params: map[string]any{"query": "x", "folder": "relative"}})
	require.Error(t, err, "a folder outside the manifest's pattern is refused by Serve")
}
