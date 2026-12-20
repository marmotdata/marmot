package qdrant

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

// The compiled plugin, over the gRPC protocol Marmot speaks, discovers the fake, previews a collection and runs a read and a write tool, with the host-side checks Serve adds.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	bin := plugintest.Build(t, "..")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "qdrant", meta.ID)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)
	assert.True(t, meta.SupportsDataPreview)
	assert.False(t, meta.SupportsQuery)
	assert.Len(t, meta.Tools, len(ToolSpecs()))
	assert.Len(t, meta.Triggers, 1)
	require.Len(t, meta.AssetSchemas, 2)
	assert.NotEmpty(t, meta.AssetSchemas[0].Fields)

	result, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 4)
	assert.Len(t, result.Lineage, 1)

	columns, _, err := bin.FetchSampleData(ctx, f.config(nil), &pluginsdk.Asset{Type: collectionType, Metadata: map[string]any{"collection_name": "products_v1"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"id", "details", "name", "price"}, columns)

	config := toolConfig(f)
	read, err := bin.ExecuteTool(ctx, config, request(toolCountPoints, map[string]any{"collection": "reviews"}))
	require.NoError(t, err)
	assert.JSONEq(t, `{"collection":"reviews","count":2,"exact":true}`, string(read.Output))

	// Serve refuses a parameter that does not match the manifest before the plugin sees it.
	_, err = bin.ExecuteTool(ctx, config, request(toolCountPoints, map[string]any{"collection": "../aliases"}))
	assert.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)

	req := request(toolCreatePayloadIndex, map[string]any{"collection": "reviews", "field": "lang", "field_type": "keyword"})
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, toolDeletePayloadIndex, done.Undo.Tool)
	assert.Equal(t, 1, f.served("PUT /collections/reviews/index"))
}
