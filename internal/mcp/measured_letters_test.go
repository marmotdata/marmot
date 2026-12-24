package mcp

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type onlyTable struct{ table *sensitivity.Asset }

func (o onlyTable) Asset(context.Context, string) (*sensitivity.Asset, error) { return o.table, nil }

// The card and the lines beside a query's result say how often such a column is empty, with the real judge of what may be told.
func TestWhatWasCountedInAColumnOfAnyLettersIsOnTheCard(t *testing.T) {
	db := pgtest.TempDB(t)
	a := orderLines()
	a.Schema = map[string]string{"columns": `[{"column_name":"état","data_type":"text"},{"column_name":"état client","data_type":"text"},{"column_name":"状态","data_type":"text"},{"column_name":"qty","data_type":"integer"}]`}
	for _, statement := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('` + a.ID + `', 'order_lines', '` + *a.MRN + `', 'Table', '{postgresql}', 't')`,
		`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`,
		`INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source) SELECT '` + a.ID + `', n, 'counts', '{"rows":100,"empty":40}', CASE n WHEN 'qty' THEN 'integer' ELSE 'text' END, 'shop' FROM unnest(ARRAY['état', 'état client', '状态', 'qty']) n`,
	} {
		_, err := db.Exec(context.Background(), statement)
		require.NoError(t, err)
	}
	tc := readContext(&readAssets{assets: []*asset.Asset{a}})
	tc.principal = stubPrincipal{admin: true}
	judge := sensitivity.NewClassifier(onlyTable{sensitivity.Describe(a, nil, nil)})
	tc.measured = tablefacts.NewReader(db, noTerms{}, assetdetail.NewStore(db), judge)
	tc.queryService = answered{read: []dataquery.AssetContext{{MRN: *a.MRN, Name: "order_lines", Type: "Table"}}}

	const said = " had no value (NULL) in 40% of rows (counted on "
	card := must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{ID: a1}))
	for _, c := range []string{"état", "état client", "状态"} {
		assert.Contains(t, card, "\n- "+c+": text,"+said)
	}
	for statement, want := range map[string]string{
		`SELECT count(*) FROM order_lines WHERE "état" IS NULL`: "état" + said,
		`SELECT count("état client") FROM order_lines`:          `"état client"` + said,
		`SELECT max("状态") FROM order_lines`:                     "状态" + said,
	} {
		res, _, err := tc.queryData(context.Background(), nil, QueryDataInput{Source: "shop", Statement: statement})
		require.NoError(t, err)
		assert.Contains(t, resultString(res), want, statement)
		assert.NotContains(t, resultString(res), "qty"+said, statement)
	}
	res, _, err := tc.queryData(context.Background(), nil, QueryDataInput{Source: "shop", Statement: `SELECT "états" FROM order_lines`})
	require.NoError(t, err)
	assert.NotContains(t, resultString(res), said, "another column")
}
