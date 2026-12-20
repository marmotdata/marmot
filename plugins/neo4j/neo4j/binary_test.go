package neo4j_test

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

// These run the compiled plugin over the gRPC protocol Marmot uses. Every call here is refused before the plugin would dial Neo4j, so no server is needed.

func TestBinaryOverTheWire(t *testing.T) {
	bin := plugintest.Build(t, "..")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsQuery)
	assert.True(t, meta.SupportsDataPreview)
	assert.True(t, meta.SupportsTools)
	assert.Len(t, meta.Tools, 4)
	assert.Equal(t, ">=0.13.0", meta.MarmotVersion)

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"uri": "http://host"})
	assert.Error(t, err)

	config := pluginsdk.RawConfig{"uri": "bolt://127.0.0.1:1", "username": "u", "password": "p"}
	_, err = bin.PlanTool(ctx, config, pluginsdk.ToolRequest{Tool: "create_index", Identity: "user:a", Origin: "task_run:1",
		Params: map[string]any{"database": "neo4j", "label": "Person", "property": "name"}})
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "no writable_databases, no changes")

	_, err = bin.PlanTool(ctx, config, pluginsdk.ToolRequest{Tool: "create_index", Identity: "user:a", Origin: "task_run:1",
		Params: map[string]any{"database": "neo4j", "label": "Person) DETACH DELETE (n", "property": "name"}})
	assert.Error(t, err, "a parameter outside its pattern never reaches the plugin")

	_, _, err = bin.Query(ctx, config, pluginsdk.QueryRequest{Statement: "MATCH (n) DETACH DELETE n"})
	assert.ErrorContains(t, err, "DETACH is not allowed")
}
