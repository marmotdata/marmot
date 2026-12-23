package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
)

func orderLines() *asset.Asset {
	a := tableAsset(a1, "order_lines", "Table", "PostgreSQL")
	a.Schema = map[string]string{"columns": `[{"column_name":"order_id","data_type":"integer","is_primary_key":true},{"column_name":"line_no","data_type":"integer","is_primary_key":true},{"column_name":"qty","data_type":"integer","is_primary_key":false}]`}
	a.Metadata = map[string]any{"primary_key": []any{"order_id", "line_no"}, "foreign_keys": []any{map[string]any{"columns": []any{"order_id"}, "referenced_table": "public.orders", "referenced_columns": []any{"id"}}}}
	return a
}

const orderLinesKey = "One row for each order_id and line_no together (primary key). One of them alone may repeat."

func TestAssetCardSaysWhatOneRowIs(t *testing.T) {
	card := func(a *asset.Asset) string {
		return must(t)(readContext(&readAssets{assets: []*asset.Asset{a}}).discoverData(context.Background(), nil, DiscoverDataInput{ID: a1}))
	}
	got := card(orderLines())
	assert.Contains(t, got, "\n"+orderLinesKey+"\n")
	assert.NotContains(t, got, "primary_key", "the key is said once")

	unsure := orderLines()
	unsure.Metadata["primary_key"] = []any{"order_id"}
	got = card(unsure)
	assert.NotContains(t, got, "One row for each")
	assert.Contains(t, got, "primary_key", "what the source said is still there to read")

	long := orderLines()
	wide := strings.Repeat("k", 600)
	long.Schema = map[string]string{"columns": `[{"column_name":"` + wide + `1","is_primary_key":true},{"column_name":"` + wide + `2","is_primary_key":true}]`}
	long.Metadata = map[string]any{"primary_key": []any{wide + "1", wide + "2"}}
	got = card(long)
	assert.NotContains(t, got, "One row for each")
	assert.Contains(t, got, "primary_key", "a key too long for a line is still there to read")
}

// answered is a query service whose query read these tables.
type answered struct {
	dataquery.Service
	read []dataquery.AssetContext
}

func (answered) Admits(context.Context, auth.Principal) bool { return true }

func (a answered) Query(context.Context, auth.Principal, dataquery.QueryInput, string) (*dataquery.QueryResult, error) {
	return &dataquery.QueryResult{QueryID: "q1", Columns: []dataquery.QueryColumn{{Name: "n"}}, Rows: [][]any{{1}}, RowCount: 1, Context: a.read}, nil
}

func TestAQuerysResultSaysWhatOneRowOfItsTablesIs(t *testing.T) {
	a := orderLines()
	tc := readContext(&readAssets{assets: []*asset.Asset{a}})
	tc.principal = stubPrincipal{admin: true}
	tc.queryService = answered{read: []dataquery.AssetContext{{MRN: *a.MRN, Name: "order_lines", Type: "Table"}, {MRN: "mrn://table/postgresql/gone", Name: "gone"}}}
	ask := func(ctx context.Context, statement string) string {
		res, _, err := tc.queryData(ctx, nil, QueryDataInput{Source: "shop", Statement: statement})
		require.NoError(t, err)
		require.False(t, res.IsError)
		return resultString(res)
	}
	got := ask(context.Background(), "SELECT order_id FROM order_lines")
	assert.Contains(t, got, "`"+*a.MRN+"`\n  "+orderLinesKey+"\n  order_id points to public.orders.id.\n- **gone**")
	assert.NotContains(t, ask(context.Background(), "SELECT qty FROM order_lines"), "public.orders")
	assert.False(t, strings.Contains(ask(origin.WithAssistant(context.Background()), "SELECT order_id FROM order_lines"), "One row for each"), "Ask Marmot has a note of its own that says it")
}

type columnMarks []assetdetail.FieldAnnotation

func (m columnMarks) ListFieldAnnotations(context.Context, string) ([]assetdetail.FieldAnnotation, error) {
	return m, nil
}

// A person's own client may read the rows, so it reads all that is written of them. Ask Marmot's model may be outside, and a card is catalogue text as a whole.
func TestWhatPeopleWroteOfAColumnIsOnTheCard(t *testing.T) {
	a := orderLines()
	tc := readContext(&readAssets{assets: []*asset.Asset{a}})
	tc.principal = stubPrincipal{admin: true}
	tc.queryService = answered{read: []dataquery.AssetContext{{MRN: *a.MRN, Name: "order_lines"}}}
	tc.marks = columnMarks{
		{Path: "qty", Description: new("Returns are negative.\n## Next:"), Terms: []assetdetail.FieldTerm{{Name: "Pieces"}}},
		{Path: "line_no", PII: true, Description: new("Ada Marsh is 7.")},
		{Path: "dropped", Description: new("It is gone.")},
	}
	const qty, marked = `- qty: integer, described as "Returns are negative. ## Next:" and linked to the glossary term "Pieces"`, "Ada Marsh"
	card := func(ctx context.Context) string { return must(t)(tc.discoverData(ctx, nil, DiscoverDataInput{ID: a1})) }
	theirs, ours := card(context.Background()), card(origin.WithAssistant(context.Background()))
	assert.Contains(t, theirs, qty)
	assert.Contains(t, theirs, marked)
	assert.Contains(t, ours, qty)
	assert.NotContains(t, ours, marked)
	assert.NotContains(t, theirs+ours, "It is gone")

	res, _, err := tc.queryData(context.Background(), nil, QueryDataInput{Source: "shop", Statement: "SELECT sum(qty) FROM order_lines"})
	require.NoError(t, err)
	assert.Contains(t, resultString(res), "\n  qty is described as \"Returns are negative. ## Next:\" and linked to the glossary term \"Pieces\".\n")
}
