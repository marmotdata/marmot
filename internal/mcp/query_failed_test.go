package mcp

import (
	"context"
	"errors"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
)

// failingQuery fails every query with err and lists one table.
type failingQuery struct {
	stubQuery
	err error
}

func (f failingQuery) Query(context.Context, auth.Principal, dataquery.QueryInput, string) (*dataquery.QueryResult, error) {
	return nil, f.err
}

func (f failingQuery) ListSourceTables(_ context.Context, _ auth.Principal, source, _ string, _ int) ([]dataquery.SourceTable, error) {
	if source != "warehouse" {
		return nil, dataquery.ErrSourceNotFound
	}
	return []dataquery.SourceTable{{AssetID: "orders", Schema: "public", Name: "orders"}}, nil
}

type withoutTerms struct{ *readAssets }

func (withoutTerms) GetTerms(context.Context, string) ([]asset.AssetTerm, error) { return nil, nil }

type someMarks []assetdetail.FieldAnnotation

func (m someMarks) ListFieldAnnotations(context.Context, string) ([]assetdetail.FieldAnnotation, error) {
	return m, nil
}

func TestAFailedQueryIsAnsweredWithTheColumnsOfItsTables(t *testing.T) {
	mrn, name := "mrn://asset/table/postgresql/shop.public.orders", "orders"
	said := "Every order. Ask bob@example.com"
	orders := &asset.Asset{ID: "orders", MRN: &mrn, Name: &name, Type: "Table", UserDescription: &said, Providers: []string{"PostgreSQL"}, Schema: map[string]string{
		"columns": `[{"column_name":"id","data_type":"int"},{"column_name":"state","data_type":"Enum8('open' = 1)"},{"column_name":"diagnosis","data_type":"Enum8('flu' = 1)"}]`,
	}}
	may := stubPrincipal{permissions: map[string]bool{"assets:query": true, "assets:view": true}}
	ask := func(ctx context.Context, p stubPrincipal, err error, source, statement string) string {
		tc := &ToolContext{principal: p, queryService: failingQuery{err: err}, assetService: withoutTerms{&readAssets{assets: []*asset.Asset{orders}}}, marks: someMarks{}}
		res, _, callErr := tc.queryData(ctx, nil, QueryDataInput{Source: source, Statement: statement})
		require.NoError(t, callErr)
		require.True(t, res.IsError)
		return res.Content[0].(*mcpsdk.TextContent).Text
	}
	wrong := errors.New(`column "totl" does not exist`)
	const columns = "- The columns of orders: id int, state Enum8('open' = 1), diagnosis Enum8"
	for _, err := range []error{wrong, dataquery.ErrDenied, dataquery.ErrQueryFailed} {
		got := ask(t.Context(), may, err, "warehouse", "SELECT totl FROM public.orders")
		assert.Contains(t, got, columns)
		assert.Contains(t, got, "Every order.")
		assert.NotContains(t, got, "flu", "a column about somebody's health is told without its values")
		assert.NotContains(t, got, "example.com")
	}
	assert.Contains(t, ask(t.Context(), may, wrong, "warehouse", "SELECT 1 FROM sales.order"), "- There is no sales.order in this source. Tables with a like name: public.orders")

	assert.NotContains(t, ask(t.Context(), stubPrincipal{permissions: map[string]bool{"assets:query": true}}, wrong, "warehouse", "SELECT totl FROM orders"), "About these tables", "somebody who may not see assets")
	assert.NotContains(t, ask(t.Context(), may, dataquery.ErrSourceNotFound, "other", "SELECT 1 FROM orders"), "About these tables")
	assert.NotContains(t, ask(origin.WithAssistant(t.Context()), may, wrong, "warehouse", "SELECT totl FROM orders"), "About these tables", "Ask Marmot adds it itself")
}

// Every road to a table's columns holds back the values a sensitive one lists from every client, by whatever sign-in.
func TestTheValuesOfASensitiveColumnReachNoClient(t *testing.T) {
	a := orderLines()
	a.Schema = map[string]string{"columns": `[{"column_name":"outcome","data_type":"Enum8('positive' = 1)"},{"column_name":"size","data_type":"Enum8('large' = 1)","allowed_values":["large"]}]`}
	a.Query, a.QueryLanguage = new("CREATE TABLE t (outcome Enum8('positive' = 1))"), new("sql")
	tc := readContext(&readAssets{assets: []*asset.Asset{a}})
	tc.principal, tc.marks = stubPrincipal{admin: true}, columnMarks{{Path: "outcome", PII: true}}
	tc.queryService = answered{read: []dataquery.AssetContext{{MRN: *a.MRN, Name: "order_lines"}}}
	fetched, _, err := tc.fetch(t.Context(), nil, FetchInput{ID: a1})
	require.NoError(t, err)
	queried, _, err := tc.queryData(t.Context(), nil, QueryDataInput{Source: "shop", Statement: "SELECT outcome, size FROM order_lines"})
	require.NoError(t, err)
	for road, got := range map[string]string{
		"fetch":         resultString(fetched),
		"discover_data": must(t)(tc.discoverData(t.Context(), nil, DiscoverDataInput{ID: a1})),
		"query_data":    resultString(queried),
	} {
		assert.NotContains(t, got, "positive", road)
		assert.Contains(t, got, "large", road)
	}
}
