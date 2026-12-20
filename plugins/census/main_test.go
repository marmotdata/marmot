package main_test

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// TestBinary runs the built plugin over the wire protocol Marmot uses: Serve must accept the tool and trigger manifests, and Validate must refuse a config without an access token.
func TestBinary(t *testing.T) {
	bin := plugintest.Build(t, ".")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "census", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)
	assert.Len(t, meta.Tools, 6)
	assert.Equal(t, pluginsdk.ManifestDigest(meta.Tools), meta.ToolsDigest)
	assert.Len(t, meta.Triggers, 1)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{})
	assert.Error(t, err)
	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"access_token": "key"})
	assert.NoError(t, err)

	// A write to a sync outside tools.syncs is refused over the wire before Hightouch is called, and a sync ID that is not digits never reaches the plugin.
	req := pluginsdk.ToolRequest{Tool: "trigger_sync", Params: map[string]any{"sync_id": "30"}, Identity: "user:ada@example.com", Origin: "task_run:5e1f0000-0000-4000-8000-000000000001"}
	_, err = bin.PlanTool(ctx, pluginsdk.RawConfig{"access_token": "key"}, req)
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)
	req.Params = map[string]any{"sync_id": "../datasets"}
	_, err = bin.PlanTool(ctx, pluginsdk.RawConfig{"access_token": "key", "tools": map[string]any{"syncs": []any{"30"}}}, req)
	assert.Error(t, err)
}
