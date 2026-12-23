package tasks

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

const orderLinesMRN = "mrn://table/postgresql/shop.order_lines"

func orderLinesAsset() *asset.Asset {
	return &asset.Asset{ID: "lines", MRN: new(orderLinesMRN), Name: new("order_lines"), Type: "Table", Providers: []string{"PostgreSQL"},
		Schema:   map[string]string{"columns": `[{"column_name":"order_id","data_type":"integer","is_primary_key":true},{"column_name":"line_no","data_type":"integer","is_primary_key":true},{"column_name":"qty","data_type":"integer","comment":"Pieces, not boxes."}]`},
		Metadata: map[string]any{"foreign_keys": []any{map[string]any{"columns": []any{"order_id"}, "referenced_table": "shop.orders", "referenced_columns": []any{"id"}}}}}
}

const orderLinesKey = "One row for each order_id and line_no together (primary key). One of them alone may repeat."

func TestAnAgentReadsATablesRealColumns(t *testing.T) {
	a := newActionHarness(t)
	a.catalog.assets = map[string]*asset.Asset{orderLinesMRN: orderLinesAsset()}
	g := &governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}
	got, err := g.GetAsset(t.Context(), orderLinesMRN)
	require.NoError(t, err)
	assert.Equal(t, orderLinesKey, got.Key)
	assert.Equal(t, []agent.AssetColumn{{Name: "order_id", Type: "integer", PointsTo: "shop.orders.id"}, {Name: "line_no", Type: "integer"}, {Name: "qty", Type: "integer", Description: "Pieces, not boxes."}}, got.Columns)

	var wide []string
	for i := range 500 {
		wide = append(wide, fmt.Sprintf(`{"column_name":"c%03d","data_type":"text","comment":%q}`, i, strings.Repeat("long ", 200)))
	}
	table := orderLinesAsset()
	table.Schema = map[string]string{"columns": "[" + strings.Join(wide, ",") + "]"}
	a.catalog.assets[orderLinesMRN] = table
	got, err = g.GetAsset(t.Context(), orderLinesMRN)
	require.NoError(t, err)
	assert.Len(t, got.Columns, maxAssetColumns)
	assert.Equal(t, 420, got.MoreColumns)
	assert.Len(t, got.Columns[0].Description, maxColumnWords)
}

func TestAnAgentsQueryResultSaysWhatItsTablesHold(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	a.catalog.assets = map[string]*asset.Asset{orderLinesMRN: orderLinesAsset()}
	a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "n"}}, Rows: [][]any{{int64(4)}}, ReferencedMRNs: []string{orderLinesMRN}, Context: []dataquery.AssetContext{{MRN: orderLinesMRN, Name: "order_lines"}}}
	a.model.replies = []func(llm.Turn) *llm.Reply{
		reply(toolCall("c1", "run_query", map[string]any{"source": "warehouse", "statement": "SELECT count(order_id) AS n FROM shop.order_lines"})),
		reply(toolCall("c2", "submit_result", map[string]any{"outcome": "completed", "summary": "Orders came in."})),
	}
	task, err := a.svc.Create(ctx, a.alice, ordersTask())
	require.NoError(t, err)
	_, err = a.svc.RunNow(ctx, a.alice, task.ID)
	require.NoError(t, err)
	a.runOne(t)
	require.Len(t, a.model.turns, 2)
	told := a.model.turns[1].Results[0].Content
	want := "what the catalog says of the tables read:\n- shop.order_lines: " + orderLinesKey + "\n- shop.order_lines: order_id points to shop.orders.id.\n"
	assert.Contains(t, told, want)
	assert.Less(t, strings.Index(told, want), strings.LastIndex(told, "</"), "it stays inside the data tag")
}

// A principal may query a table through a view, or one it may no longer see: it hears nothing of it that it could not read itself.
func TestAnAgentHearsNothingOfATableItMayNotSee(t *testing.T) {
	s := &Service{catalog: &fakeCatalog{assets: map[string]*asset.Asset{orderLinesMRN: orderLinesAsset()}}}
	res := &dataquery.QueryResult{Context: []dataquery.AssetContext{{MRN: orderLinesMRN, Name: "order_lines"}}}
	for visible, want := range map[bool]int{true: 1, false: 0} {
		id := scopedIdentity{visible: map[string]bool{orderLinesMRN: visible}}
		if got := (&governed{svc: s}).tableNotes(t.Context(), id, "SELECT qty FROM order_lines", res); len(got) != want {
			t.Errorf("visible %v: %q", visible, got)
		}
	}
}
