package bigquery

import (
	"context"
	"net/http"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled plugin, over the gRPC protocol Marmot speaks, declares its tools and trigger, plans and executes set_table_expiration against the fake and previews a table. Each call starts the process anew; it finds the fake through BIGQUERY_EMULATOR_HOST in its environment.
func TestCompiledPluginOverTheWire(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the plugin binary")
	}
	f := newFakeBigQuery(t)
	bin := plugintest.Build(t, "..")
	ctx := context.Background()

	meta, err := bin.Meta(ctx)
	require.NoError(t, err)
	assert.Len(t, meta.Tools, len((&Source{}).Tools()))
	assert.Len(t, meta.Triggers, 1)
	assert.True(t, meta.SupportsDataPreview)
	assert.True(t, meta.SupportsQuery)
	assert.True(t, meta.SupportsTools)
	assert.True(t, meta.SupportsTriggers)

	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/orders", http.StatusOK, tableJSON("e1", time.Time{}))
	at := time.Now().Add(60 * 24 * time.Hour).UTC().Truncate(time.Second)
	f.on(http.MethodPatch, "/projects/p/datasets/sales/tables/orders", http.StatusOK, tableJSON("e2", at))
	req := pluginsdk.ToolRequest{Tool: toolSetTableExpiration, Identity: "user:ada@example.com", Origin: "task_run:1", Params: map[string]any{"dataset": "sales", "table": "orders", "expires_at": at.Format(time.RFC3339)}}
	plan, err := bin.PlanTool(ctx, toolConfig("sales"), req)
	require.NoError(t, err)
	req.Precondition = plan.Precondition
	done, err := bin.ExecuteTool(ctx, toolConfig("sales"), req)
	require.NoError(t, err)
	require.NotNil(t, done.Undo)
	assert.Equal(t, map[string]any{"dataset": "sales", "table": "orders"}, done.Undo.Params)
	assert.Len(t, f.calls(http.MethodPatch, "/projects/p/datasets/sales/tables/orders"), 1)

	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/orders/data", http.StatusOK, `{"totalRows":"0","rows":[]}`)
	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/orders", http.StatusOK, previewOrdersTable)
	columns, _, err := bin.FetchSampleData(ctx, toolConfig(), &pluginsdk.Asset{Type: "Table", Metadata: map[string]any{"dataset_id": "sales", "table_id": "orders"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"order_id", "customer"}, columns)
}
