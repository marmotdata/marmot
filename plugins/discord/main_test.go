package main_test

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/plugins/discord/discord"
)

// TestBinary runs the built plugin over the wire protocol Marmot uses: Serve must accept the tool and trigger manifests, Validate must refuse a bad tools allow-list, and a tool request outside the manifest's bounds, such as a channel without its #, a direct message's @name, a javascript link or a channel id with a path in it, must be refused before the plugin sees it.
func TestBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	bin := plugintest.Build(t, ".")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "discord", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, len(discord.ToolSpecs()))
	assert.Len(t, meta.Triggers, len(discord.TriggerSpecs()))
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)

	cfg := pluginsdk.RawConfig{"token": "t", "guild_id": "100000000000000001", "tools": map[string]any{"channels": []any{"#sales"}}}
	_, err = bin.Validate(ctx, cfg)
	assert.NoError(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"token": "t", "guild_id": "100000000000000001", "tools": map[string]any{"channels": []any{" # "}}})
	assert.Error(t, err)

	for _, params := range []map[string]any{
		{"channel": "sales", "text": "x"},
		{"channel": "@ada", "text": "x"},
		{"channel": "#sales", "text": "x", "url": "javascript:alert(1)"},
		{"channel": "#sales\nother", "text": "x"},
	} {
		_, err = bin.PlanTool(ctx, cfg, pluginsdk.ToolRequest{Tool: "send_message", Params: params, Identity: "user:a@example.com", Origin: "task_run:1"})
		assert.Error(t, err, "%v", params)
	}
	_, err = bin.PlanTool(ctx, cfg, pluginsdk.ToolRequest{Tool: "delete_message", Params: map[string]any{"channel_id": "../x", "message_id": "900000000000000001", "receipt": "0123456789abcdef0123456789abcdef"}, Identity: "user:a@example.com", Origin: "task_run:1"})
	assert.Error(t, err)
}
