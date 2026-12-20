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
	assert.Equal(t, "linear", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 12)
	assert.Len(t, meta.Triggers, 2)
	assert.Len(t, meta.AssetSchemas, 4)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Equal(t, pluginsdk.TriggersDigest(meta.Triggers), meta.TriggersDigest)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "lin_api_x", "teams": []string{"ENG"}, "tools": map[string]any{"teams": []string{"ENG"}}})
	require.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "lin_api_x", "tools": map[string]any{"teams": []string{"no such key"}}})
	assert.ErrorContains(t, err, "tools.teams")

	// Tools are refused before any call when no team is allowed.
	_, err = bin.PlanTool(ctx, pluginsdk.RawConfig{"token": "lin_api_x"}, pluginsdk.ToolRequest{
		Tool: "set_priority", Params: map[string]any{"issue": "ENG-1", "priority": "low"}, Identity: "user:ada", Origin: "task_run:r1",
	})
	assert.ErrorContains(t, err, "outside the tools scope")
}
