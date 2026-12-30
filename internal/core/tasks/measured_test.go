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

	columns := asset.Columns(table.Schema)
	number := columns[2]
	a.exec(t, `INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source, statement) VALUES ('lines', 'status', 'repeats', jsonb_build_object('types', jsonb_build_object($1::text, $2::text), 'repeats', jsonb_build_array(jsonb_build_object('value', '{"value":"paid","rows":95}'::jsonb, 'same', jsonb_build_array(jsonb_build_object('column', $1::text, 'periods', 9, 'of', 9)), 'period', $1::text, 'grain', 'year'))), 'text', 'warehouse', 'SELECT "status", count(*) FROM shop.order_lines GROUP BY "status"')`, number.Name, number.Type)

	g := &governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}
	got, err := g.GetAsset(ctx, orderLinesMRN)
	require.NoError(t, err)
	require.Len(t, got.SameSums, 1)
	assert.Contains(t, got.SameSums[0], `Where status is "paid", `+number.Name+` adds up to the same as all other values of status together, in 9 of 9 years`)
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
	table := orderLinesAsset()
	table.Schema["columns"] = strings.TrimSuffix(table.Schema["columns"], "]") + `,{"column_name":"status","data_type":"text"}]`
	table.Metadata = map[string]any{"unique_keys": []any{map[string]any{"columns": []any{"status"}, "source": "dbt", "tested": "2026-12-03"}}}
	a.exec(t, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('lines', 'order_lines', $1, 'Table', '{postgresql}', 't')`, orderLinesMRN)
	a.exec(t, `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('warehouse', 'postgresql', '{}', '', true, true, true)`)
	a.exec(t, `INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source) VALUES ('lines', 'status', 'counts', '{"rows":100,"empty":5}', 'text', 'warehouse')`)
	told := func() (counted, tested int) {
		reader := NewService(a.svc.cfg, deps).measured
		counts, err := reader.Of(t.Context(), table)
		require.NoError(t, err)
		keys, err := reader.Tested(t.Context(), table)
		require.NoError(t, err)
		return len(counts), len(keys)
	}
	counted, tested := told()
	assert.Equal(t, [2]int{0, 1}, [2]int{counted, tested}, "a test is no query of Marmot's")
	deps.Queries = a.queries
	counted, tested = told()
	assert.Equal(t, [2]int{1, 1}, [2]int{counted, tested})
}

func TestAJoinThatWasFoundReachesAnAgentThatMayViewBothTables(t *testing.T) {
	a := newActionHarness(t)
	const stockMRN = "mrn://asset/table/postgresql/db.shop.stock"
	table := orderLinesAsset()
	table.Schema["columns"] = strings.TrimSuffix(table.Schema["columns"], "]") + `,{"column_name":"stock_id","data_type":"integer"},{"column_name":"bin_id","data_type":"integer"}]`
	stock := &asset.Asset{ID: "stock", MRN: new(stockMRN), Name: new("stock"), Type: "Table", Providers: []string{"PostgreSQL"}, Schema: map[string]string{"columns": `[{"column_name":"id","data_type":"integer"}]`}, Metadata: map[string]any{"schema": "shop"}}
	a.catalog.assets = map[string]*asset.Asset{orderLinesMRN: table, stockMRN: stock}
	a.exec(t, `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('warehouse', 'postgresql', '{}', '', true, true, true)`)
	for id, mrn := range map[string]string{"lines": orderLinesMRN, "stock": stockMRN} {
		a.exec(t, `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, $2, $3, 'Table', '{postgresql}', 't')`, id, id, mrn)
		a.exec(t, `INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules WHERE name = 'warehouse'`, id)
	}
	for column, standing := range map[string]string{"stock_id": "fact", "bin_id": "guess"} {
		a.exec(t, `INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES ('lines', $1, 'join', $2, 'warehouse')`, `["`+column+`"]`,
			`[{"to":"stock","to_columns":["id"],"types":[["integer","integer"]],"counted":"`+standing+`","standing":"`+standing+`"}]`)
	}
	const line = "stock_id points to shop.stock.id (not declared; counted on "
	got, err := (&governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}).GetAsset(t.Context(), orderLinesMRN)
	require.NoError(t, err)
	require.Len(t, got.Joins, 1)
	assert.Contains(t, got.Joins[0], line)
	got, err = (&governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}).GetAsset(t.Context(), stockMRN)
	require.NoError(t, err)
	assert.Equal(t, []string{"id <- found by Marmot: order_lines.stock_id"}, got.PointedFrom)
	from, err := a.svc.measured.PointedFrom(t.Context(), stock, views(scopedIdentity{visible: map[string]bool{stockMRN: true}}), true)
	require.NoError(t, err)
	assert.Empty(t, from, "to one who may not view the table that points here")

	const statement = "SELECT stock_id, bin_id FROM order_lines"
	res := &dataquery.QueryResult{ReferencedMRNs: []string{orderLinesMRN}, Context: []dataquery.AssetContext{{MRN: orderLinesMRN, Name: "order_lines"}}}
	rows := sensitivity.Origin{Kind: sensitivity.Rows, Source: "warehouse", Statement: statement, MRNs: res.ReferencedMRNs}
	for both, want := range map[bool]int{true: 1, false: 0} {
		notes, _ := (&governed{svc: a.svc}).tableNotes(t.Context(), scopedIdentity{visible: map[string]bool{orderLinesMRN: true, stockMRN: both}}, statement, res, rows)
		assert.Equal(t, want, strings.Count(strings.Join(notes, "\n"), "not declared"), "may view both: %v", both)
	}

	a.exec(t, `UPDATE asset_facts SET fact = '{}' WHERE kind = 'join'`)
	got, err = (&governed{svc: a.svc, runAs: RunAs{Type: RunAsUser, ID: a.aliceU.ID}}).GetAsset(t.Context(), orderLinesMRN)
	require.NoError(t, err, "joins that cannot be read take nothing else with them")
	assert.Empty(t, got.Joins)
	assert.NotEmpty(t, got.Columns)
}
