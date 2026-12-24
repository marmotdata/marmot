package tasks

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// What Marmot counted in a column reaches an agent beside a query's result and on the table, until the column is marked.
func TestWhatWasCountedInAColumnReachesAnAgent(t *testing.T) {
	a := newActionHarness(t)
	ctx := t.Context()
	table := orderLinesAsset()
	table.Schema["columns"] = strings.TrimSuffix(table.Schema["columns"], "]") + `,{"column_name":"status","data_type":"text"}]`
	a.catalog.assets = map[string]*asset.Asset{orderLinesMRN: table}
	a.exec(t, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('lines', 'order_lines', $1, 'Table', '{postgresql}', 't')`, orderLinesMRN)
	a.exec(t, `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('warehouse', 'postgresql', '{}', '', true, true, true)`)
	a.exec(t, `INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source, statement) VALUES ('lines', 'status', 'values', '{"rows":100,"empty":5,"values":[{"value":"paid","rows":95}]}', 'text', 'warehouse', 'SELECT "status", count(*) FROM shop.order_lines GROUP BY "status" LIMIT 52')`)

	g := &governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}
	got, err := g.GetAsset(ctx, orderLinesMRN)
	require.NoError(t, err)
	assert.Contains(t, got.Columns[3].Held, `had "paid" (95%), no value (NULL) in 5% of rows (counted on `)

	a.queries.result = &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "n"}}, ReferencedMRNs: []string{orderLinesMRN}, Context: []dataquery.AssetContext{{MRN: orderLinesMRN, Name: "order_lines"}}}
	data, err := g.Query(ctx, "warehouse", "SELECT count(*) AS n FROM order_lines WHERE status = 'Paid'", 10)
	require.NoError(t, err)
	assert.Contains(t, strings.Join(data.Notes, "\n"), `shop.order_lines: status had "paid" (95%)`)
	assert.Equal(t, sensitivity.Clean, a.svc.sensitive.Classify(ctx, data.From).Class)

	yes := true
	require.NoError(t, a.svc.marks.(*assetdetail.Store).SetFieldAnnotation(ctx, "lines", assetdetail.FieldAnnotationInput{Schema: "columns", Path: "status", PII: &yes}, "alice"))
	assert.Equal(t, sensitivity.Sensitive, a.svc.sensitive.Classify(ctx, data.From).Class, "the values it was told are judged again")
	got, err = g.GetAsset(ctx, orderLinesMRN)
	require.NoError(t, err)
	assert.Empty(t, got.Columns[3].Held)
	data, err = g.Query(ctx, "warehouse", "SELECT count(*) AS n FROM order_lines WHERE status = 'Paid'", 10)
	require.NoError(t, err)
	assert.NotContains(t, strings.Join(data.Notes, "\n"), "status had")
}

func TestWithDataQueriesOffNothingCountedIsTold(t *testing.T) {
	a := newActionHarness(t)
	deps := Deps{DB: a.svc.store.db, Models: a.models, Catalog: a.catalog, Access: a.access}
	assert.Nil(t, NewService(a.svc.cfg, deps).measured)
	deps.Queries = a.queries
	assert.NotNil(t, NewService(a.svc.cfg, deps).measured)
}
