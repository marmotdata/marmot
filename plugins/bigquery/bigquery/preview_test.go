package bigquery

import (
	"encoding/json"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var previewConfig = pluginsdk.RawConfig{"project_id": "p", "use_default_credentials": true}

func previewAsset(assetType, dataset, table string, extra map[string]any) *pluginsdk.Asset {
	md := map[string]any{"dataset_id": dataset, "table_id": table}
	for k, v := range extra {
		md[k] = v
	}
	return &pluginsdk.Asset{Type: assetType, Name: &table, Metadata: md}
}

const previewOrdersTable = `{"tableReference":{"projectId":"p","datasetId":"sales","tableId":"orders"},"type":"TABLE",
 "schema":{"fields":[{"name":"order_id","type":"INTEGER"},{"name":"customer","type":"RECORD","fields":[{"name":"email","type":"STRING"}]}]}}`

// A table's preview is read with tabledata.list, which BigQuery does not bill, and never with a query: the fake has no query route, so a query fails the test.
func TestPreviewOfATableListsRowsWithoutAQuery(t *testing.T) {
	f := newFakeBigQuery(t)
	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/orders", http.StatusOK, previewOrdersTable)
	f.on(http.MethodGet, "/projects/p/datasets/sales/tables/orders/data", http.StatusOK,
		`{"totalRows":"2","rows":[{"f":[{"v":"1"},{"v":{"f":[{"v":"ada@example.com"}]}}]},{"f":[{"v":"2"},{"v":null}]}]}`)

	columns, rows, err := (&Source{}).FetchSampleData(t.Context(), previewConfig, previewAsset("Table", "sales", "orders", nil))
	require.NoError(t, err)
	assert.Equal(t, []string{"order_id", "customer"}, columns)
	assert.Equal(t, [][]any{{int64(1), map[string]any{"email": "ada@example.com"}}, {int64(2), nil}}, rows)

	list := f.calls(http.MethodGet, "/projects/p/datasets/sales/tables/orders/data")
	require.NotEmpty(t, list)
	assert.Contains(t, list[0].query, "maxResults=20")
}

// A view cannot be listed, so it is read with a LIMIT query in the dataset's location that carries max_bytes_billed.
func TestPreviewOfAViewRunsACappedQuery(t *testing.T) {
	f := newFakeBigQuery(t)
	f.on(http.MethodGet, "/projects/p/datasets/sales", http.StatusOK, `{"datasetReference":{"projectId":"p","datasetId":"sales"},"location":"EU"}`)
	f.on(http.MethodPost, "/projects/p/queries", http.StatusOK, queryResponse("preview1", []string{"order_id"}, map[string]string{"order_id": "INTEGER"}, [][]any{{"7"}}))

	columns, rows, err := (&Source{}).FetchSampleData(t.Context(), previewConfig, previewAsset("View", "sales", "big_orders", nil))
	require.NoError(t, err)
	assert.Equal(t, []string{"order_id"}, columns)
	assert.Equal(t, [][]any{{int64(7)}}, rows)

	calls := f.calls(http.MethodPost, "/projects/p/queries")
	require.Len(t, calls, 1)
	var req struct {
		Query        string            `json:"query"`
		Location     string            `json:"location"`
		MaximumBytes string            `json:"maximumBytesBilled"`
		Labels       map[string]string `json:"labels"`
	}
	require.NoError(t, json.Unmarshal(calls[0].body, &req))
	assert.Equal(t, "SELECT * FROM `p.sales.big_orders` LIMIT 20", req.Query)
	assert.Equal(t, "EU", req.Location)
	assert.Equal(t, "10737418240", req.MaximumBytes)
	assert.Equal(t, "preview", req.Labels["marmot"])
}

// A materialized view is discovered as a table but cannot be listed either.
func TestMaterializedViewIsNotListable(t *testing.T) {
	assert.True(t, listable(previewAsset("Table", "d", "t", nil)))
	assert.False(t, listable(previewAsset("Table", "d", "mv", map[string]any{"materialized_view_query": "SELECT 1"})))
	assert.False(t, listable(previewAsset("View", "d", "v", nil)))
	assert.False(t, listable(previewAsset("ExternalTable", "d", "x", nil)))
}

func TestPreviewRefusesOtherAssets(t *testing.T) {
	_, _, err := (&Source{}).FetchSampleData(t.Context(), previewConfig, &pluginsdk.Asset{Type: "Dataset"})
	require.Error(t, err)
	_, _, err = (&Source{}).FetchSampleData(t.Context(), previewConfig, &pluginsdk.Asset{Type: "Table", Metadata: map[string]any{}})
	require.Error(t, err)
}

func TestQuoteTableEscapesBackquotes(t *testing.T) {
	assert.Equal(t, "`p.d.a\\`b`", quoteTable("p", "d", "a`b"))
	assert.Equal(t, "`p.d.a\\\\b`", quoteTable("p", "d", `a\b`))
}
