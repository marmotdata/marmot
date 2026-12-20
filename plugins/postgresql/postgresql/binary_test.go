package postgresql_test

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

// These run the compiled plugin over the gRPC protocol Marmot uses. Every call here is refused before the plugin would dial PostgreSQL, so no server is needed.

func TestBinaryOverTheWire(t *testing.T) {
	bin := plugintest.Build(t, "..")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.True(t, meta.SupportsQuery)
	assert.True(t, meta.SupportsTools)
	assert.Len(t, meta.Tools, 4)
	require.Len(t, meta.Triggers, 1)
	assert.Equal(t, "schema_changed", meta.Triggers[0].Name)

	config := pluginsdk.RawConfig{"host": "127.0.0.1", "port": 1, "user": "u", "password": "p"}
	params := map[string]any{"database": "shop", "schema": "public", "table": "orders", "comment": "Orders placed"}
	_, err = bin.PlanTool(ctx, config, pluginsdk.ToolRequest{Tool: "set_table_comment", Identity: "user:a", Origin: "task_run:1", Params: params})
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "no tools.comment_tables, no changes")

	config["tools"] = map[string]any{"comment_tables": []any{"shop.public.*"}}
	_, err = bin.PlanTool(ctx, config, pluginsdk.ToolRequest{Tool: "set_table_comment", Identity: "user:a", Origin: "task_run:1",
		Params: map[string]any{"database": "shop", "schema": "public", "table": "orders", "comment": "bad \x00 byte"}})
	assert.Error(t, err, "a comment with a control character never reaches the plugin")

	_, err = bin.ExecuteTool(ctx, config, pluginsdk.ToolRequest{Tool: "set_table_comment", Identity: "user:a", Origin: "task_run:1", Params: params})
	assert.Error(t, err, "a write without a precondition is refused")
}
