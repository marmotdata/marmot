package databricks

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, discovers the fixture workspace and plans and runs a read and a write tool. Each call starts the process anew.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFake(t)
	f.override(warehouseRoute("STOPPED"))
	f.override(route{Name: "start", Method: http.MethodPost, Path: "/api/2.0/sql/warehouses/" + fixtureWarehouse + "/start", Response: json.RawMessage(`{}`)})

	env := []string{"SSL_CERT_FILE=" + f.certFile(t), "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	bin := plugintest.Build(t, "..").With(pluginsdk.OpenOptions{Env: env})
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Equal(t, "databricks", meta.ID)
	assert.Len(t, meta.Tools, len(ToolSpecs()))
	assert.Len(t, meta.Triggers, 1)

	result, err := bin.Discover(ctx, f.config(nil))
	require.NoError(t, err)
	assert.Len(t, result.Assets, 13)
	f.checkMatched(t)

	config := toolConfig(f)
	read, err := bin.ExecuteTool(ctx, config, pluginsdk.ToolRequest{Tool: toolGetWarehouse, Origin: testOrigin, Identity: "user:ada@example.com", Params: map[string]any{"warehouse_id": fixtureWarehouse}})
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(read.Output), `"state":"STOPPED"`), string(read.Output))

	req := pluginsdk.ToolRequest{Tool: toolStartWarehouse, Origin: testOrigin, Identity: "user:ada@example.com", Params: map[string]any{"warehouse_id": fixtureWarehouse}}
	plan, err := bin.PlanTool(ctx, config, req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, config, req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, toolStopWarehouse, done.Undo.Tool)
	assert.Len(t, f.calls(http.MethodPost, "/api/2.0/sql/warehouses/"+fixtureWarehouse+"/start"), 1)
}
