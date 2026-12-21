package main_test

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/plugins/zulip/zulip"
)

// TestBinary runs the built plugin over the wire protocol Marmot uses: Serve must accept the tool and trigger manifests, Validate must refuse a bad tools allow-list, and a tool request outside the manifest's bounds, such as a channel without its #, a javascript link or a message ID that is not a number, must be refused before the plugin sees it.
func TestBinary(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	bin := plugintest.Build(t, ".")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "zulip", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, len(zulip.ToolSpecs()))
	assert.Len(t, meta.Triggers, len(zulip.TriggerSpecs()))
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)

	cfg := pluginsdk.RawConfig{"url": "http://zulip.example.com", "email": "bot@zulip.example.com", "api_key": "k"}
	_, err = bin.Validate(ctx, cfg)
	assert.NoError(t, err)
	bad := pluginsdk.RawConfig{"url": "http://zulip.example.com", "email": "bot@zulip.example.com", "api_key": "k", "tools": map[string]any{"channels": []any{" # "}}}
	_, err = bin.Validate(ctx, bad)
	assert.Error(t, err)

	for _, params := range []map[string]any{
		{"channel": "sales", "text": "x"},
		{"channel": "#sales", "text": "x", "url": "javascript:alert(1)"},
		{"channel": "#sales\nother", "text": "x"},
	} {
		_, err = bin.PlanTool(ctx, cfg, pluginsdk.ToolRequest{Tool: "send_message", Params: params, Identity: "user:a@example.com", Origin: "task_run:1"})
		assert.Error(t, err, "%v", params)
	}
	_, err = bin.PlanTool(ctx, cfg, pluginsdk.ToolRequest{Tool: "delete_message", Params: map[string]any{"channel_id": "../x", "message_id": "1", "receipt": "z"}, Identity: "user:a@example.com", Origin: "task_run:1"})
	assert.Error(t, err)
}
