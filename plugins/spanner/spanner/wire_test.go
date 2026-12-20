package spanner

import (
	"context"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The built binary answers over the plugin protocol: its manifest carries the tools, a bad config is refused, and a backup of a database outside the tools config is refused before any connection is made.
func TestOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	bin := plugintest.Build(t, "..")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "spanner", meta.ID)
	assert.True(t, meta.SupportsTools)
	assert.Len(t, meta.Tools, len(ToolSpecs()))

	_, err = bin.Validate(ctx, pluginsdk.RawConfig{"project_id": "acme", "instances": []any{"Not Valid"}})
	assert.Error(t, err)

	_, err = bin.PlanTool(ctx, pluginsdk.RawConfig{"project_id": "acme", "emulator_host": "127.0.0.1:1"}, pluginsdk.ToolRequest{
		Tool: toolCreateBackup, Params: map[string]any{"instance": "orders", "database": "shop"}, Identity: "ada@example.com", Origin: "task_run:1",
	})
	assert.Equal(t, codes.PermissionDenied, status.Code(err), "%v", err)

	_, err = bin.ExecuteTool(ctx, pluginsdk.RawConfig{"project_id": "acme", "emulator_host": "127.0.0.1:1"}, pluginsdk.ToolRequest{
		Tool: toolDatabaseDDL, Params: map[string]any{"instance": "orders", "database": "shop; DROP"}, Identity: "ada@example.com", Origin: "task_run:1",
	})
	assert.Error(t, err, "a parameter outside its pattern is refused by the manifest")
}
