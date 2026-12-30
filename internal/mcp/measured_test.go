package mcp

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assistant/caution"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type clean struct{ sensitivity.Classifier }

func (clean) Classify(context.Context, sensitivity.Origin) sensitivity.Held {
	return sensitivity.Held{Class: sensitivity.Clean}
}

type noTerms struct{}

func (noTerms) GetTermsOf(context.Context, []string) (map[string][]asset.AssetTerm, error) {
	return nil, nil
}

func (noTerms) GetByIDs(context.Context, []string) ([]*asset.Asset, error) { return nil, nil }

func TestWhatWasCountedIsOnTheCardAndBesideAResult(t *testing.T) {
	db := pgtest.TempDB(t)
	a := orderLines()
	for _, statement := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('` + a.ID + `', 'order_lines', '` + *a.MRN + `', 'Table', '{postgresql}', 't')`,
		`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`,
		`INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source) VALUES ('` + a.ID + `', 'qty', 'counts', '{"rows":100,"empty":40}', 'integer', 'shop')`,
	} {
		_, err := db.Exec(context.Background(), statement)
		require.NoError(t, err)
	}
	tc := readContext(&readAssets{assets: []*asset.Asset{a}})
	tc.principal = stubPrincipal{admin: true}
	tc.measured = tablefacts.NewReader(db, noTerms{}, assetdetail.NewStore(db), clean{})
	tc.queryService = answered{read: []dataquery.AssetContext{{MRN: *a.MRN, Name: "order_lines", Type: "Table"}}}

	card := must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{ID: a1}))
	assert.Contains(t, card, "had no value (NULL) in 40% of rows (counted on ")
	res, _, err := tc.queryData(context.Background(), nil, QueryDataInput{Source: "shop", Statement: "SELECT avg(qty) FROM order_lines"})
	require.NoError(t, err)
	assert.Contains(t, resultString(res), "qty had no value (NULL) in 40% of rows (counted on ")

	tc.principal = auth.NewUserPrincipal(common.GetAnonymousUser("admin"))
	card = must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{ID: a1}))
	assert.Contains(t, card, "- qty: integer")
	assert.NotContains(t, card, "40%", "somebody without an account")
}

func TestWhetherATableIsReadIsOnItsCard(t *testing.T) {
	db := pgtest.TempDB(t)
	a := orderLines()
	month := time.Now().UTC().AddDate(0, 0, -1)
	month = time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC)
	last := month.AddDate(0, -1, 0)
	exec := func(statement string, args ...any) {
		t.Helper()
		_, err := db.Exec(context.Background(), statement, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, 'order_lines', $2, 'Table', '{postgresql}', 't')`, a.ID, *a.MRN)
	exec(`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`)
	exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules`, a.ID)
	exec(`INSERT INTO asset_use (schedule_id, asset_id, counter, per_day, seen, read_at, since, clean_at, mark, quiet_since, quiet_before) SELECT id, $1, 98765, 98765, 98765, now(), $2, now(), 'm', $2, $2 FROM ingestion_schedules`, a.ID, last.AddDate(0, 0, -3))
	tc := readContext(&readAssets{assets: []*asset.Asset{a}})
	tc.measured = tablefacts.NewReader(db, noTerms{}, assetdetail.NewStore(db), clean{})
	card := func(visitor bool) (string, []caution.Caution) {
		tc.principal = stubPrincipal{permissions: map[string]bool{"assets:view": true}}
		if visitor {
			tc.principal = auth.NewUserPrincipal(common.GetAnonymousUser("admin"))
		}
		ctx := caution.Collect(context.Background())
		text := must(t)(tc.discoverData(ctx, nil, DiscoverDataInput{ID: a1}))
		assert.NotContains(t, text, "98765")
		return text, caution.Of(ctx)
	}
	text, cautions := card(false)
	assert.Contains(t, text, "\nCaution: Its source counted no read of it in "+last.Format("January 2006")+".")
	assert.Contains(t, cautions, caution.Caution{Kind: caution.NoReads, ID: a.ID})
	text, cautions = card(true)
	assert.NotContains(t, text, "counted no read")
	assert.Empty(t, cautions)

	exec(`UPDATE asset_use SET quiet_since = now(), quiet_before = now(), last_read = $1`, last)
	text, cautions = card(false)
	assert.Contains(t, text, "\nReads: Its source counted reads of it in "+last.Format("January 2006")+", which may be by people, jobs or updates.")
	assert.Empty(t, cautions)
	text, _ = card(true)
	assert.NotContains(t, text, "counted reads")
}

type noRecorder struct{ metrics.Recorder }

func (noRecorder) RecordDBQuery(context.Context, string, time.Duration, bool) {}

// The pair that use alone gets wrong: a right table read once a month beside a copy that a job reads every hour. Both were read, so neither moves, and only one of which nobody read a whole month does.
func TestWhichOfTablesOfOneNameIsRead(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(statement string, args ...any) {
		t.Helper()
		_, err := db.Exec(context.Background(), statement, args...)
		require.NoError(t, err)
	}
	month := time.Now().UTC().AddDate(0, 0, -1)
	last := time.Date(month.Year(), month.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -1, 0)
	exec(`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`)
	var list []*asset.Asset
	add := func(id string, age int, tags []string, seen int, quiet, before time.Time, read *time.Time) {
		a := tableAsset(id, "orders", "Table", "PostgreSQL", tags...)
		mrn := "mrn://asset/table/postgresql/" + id + ".orders"
		a.MRN, a.Schema = &mrn, orderLines().Schema
		list = append(list, a)
		exec(`INSERT INTO assets (id, name, mrn, type, providers, tags, created_by, updated_at) VALUES ($1, 'orders', $2, 'Table', '{PostgreSQL}', $3, 't', now() - make_interval(days => $4))`, id, mrn, append([]string{}, tags...), age)
		exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules`, id)
		exec(`INSERT INTO asset_use (schedule_id, asset_id, counter, per_day, seen, read_at, since, clean_at, mark, quiet_since, quiet_before, last_read) SELECT id, $1, $2::int, $2::int, $2::int, now(), $3, now(), 'm', $4, $5, $6 FROM ingestion_schedules`,
			id, seen, last.AddDate(0, 0, -3), quiet, before, read)
	}
	start, during := last.AddDate(0, 0, -3), last.AddDate(0, 0, 10)
	add("retired", 1, []string{"deprecated"}, 9000, time.Now(), time.Now(), &last)
	add("unread", 2, nil, 0, start, start, nil)
	add("right", 3, nil, 1, during, start, &last)
	add("copy", 4, nil, 98765, time.Now(), time.Now(), &last)
	add("new", 5, nil, 0, time.Now(), time.Now(), nil)

	assets := &readAssets{assets: list}
	tc := readContext(assets)
	tc.measured = tablefacts.NewReader(db, assets, assetdetail.NewStore(db), clean{})
	tc.searchService = search.NewService(search.NewPostgresRepository(db, noRecorder{}), search.WithReads(tc.measured), search.WithOrderTime(time.Minute))
	order := func(text string) []string {
		var ids []string
		for _, found := range regexp.MustCompile(`mrn://asset/table/postgresql/(\w+)\.orders`).FindAllStringSubmatch(text, 5) {
			ids = append(ids, found[1])
		}
		return ids
	}
	name, five := last.Format("January 2006"), 5
	ask := func() []string {
		return []string{
			must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{Query: "orders", Limit: &five})),
			must(t)(func() (*mcpsdk.CallToolResult, any, error) {
				res, _, err := tc.search(context.Background(), nil, SearchInput{Query: "orders", Limit: &five})
				return res, nil, err
			}()),
		}
	}
	tc.principal = stubPrincipal{permissions: map[string]bool{"assets:view": true}}
	for _, text := range ask() {
		assert.Equal(t, []string{"right", "copy", "new", "unread", "retired"}, order(text), text)
		assert.Equal(t, 1, strings.Count(text, "no read counted in "+name), text)
		assert.Equal(t, 3, strings.Count(text, "reads counted in "+name+", by people, jobs or updates"), text)
		assert.Equal(t, 1, strings.Count(text, "deprecated"), text)
		assert.NotContains(t, text, "98765")
	}
	tc.principal = auth.NewUserPrincipal(common.GetAnonymousUser("admin"))
	for _, text := range ask() {
		assert.Equal(t, []string{"retired", "unread", "right", "copy", "new"}, order(text), text)
		assert.NotContains(t, text, "counted")
	}
}

// joined is a join Marmot counted between two tables, as it is kept.
func joined(to, standing string) string {
	return `[{"to":"` + to + `","to_columns":["id"],"types":[["integer","integer"]],"counted":"` + standing + `","standing":"` + standing + `"}]`
}

func TestAJoinThatWasFoundIsOnTheCardAndBesideAResult(t *testing.T) {
	db := pgtest.TempDB(t)
	a, stock := orderLines(), tableAsset("22222222-2222-2222-2222-222222222222", "stock", "Table", "PostgreSQL")
	a.Schema["columns"] = strings.TrimSuffix(a.Schema["columns"], "]") + `,{"column_name":"stock_id","data_type":"integer"},{"column_name":"bin_id","data_type":"integer"}]`
	stock.Schema = map[string]string{"columns": `[{"column_name":"id","data_type":"integer"}]`}
	stock.Metadata = map[string]any{"schema": "public"}
	exec := func(statement string, args ...any) {
		t.Helper()
		_, err := db.Exec(context.Background(), statement, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`)
	for _, table := range []*asset.Asset{a, stock} {
		exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, $2, $3, 'Table', '{postgresql}', 't')`, table.ID, *table.Name, *table.MRN)
		exec(`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT $1, id FROM ingestion_schedules`, table.ID)
	}
	for column, standing := range map[string]string{"stock_id": "fact", "bin_id": "guess", "order_id": "fact"} {
		exec(`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES ($1, $2, 'join', $3, 'shop')`, a.ID, `["`+column+`"]`, joined(stock.ID, standing))
	}
	assets := &readAssets{assets: []*asset.Asset{a, stock}}
	tc := readContext(assets)
	tc.measured = tablefacts.NewReader(db, assets, assetdetail.NewStore(db), clean{})
	tc.queryService = answered{read: []dataquery.AssetContext{{MRN: *a.MRN, Name: "order_lines", Type: "Table"}}}
	const back = "\n\n## Tables that point here\n- id <- found by Marmot: order_lines.stock_id"
	told := func() (card, beside string) {
		card = must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{ID: a1}))
		other := must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{ID: stock.ID}))
		assert.Equal(t, strings.Contains(card, "not declared"), strings.Contains(other, back), "both tables tell it or neither")
		res, _, err := tc.queryData(context.Background(), nil, QueryDataInput{Source: "shop", Statement: "SELECT stock_id, bin_id FROM order_lines"})
		require.NoError(t, err)
		return card, resultString(res)
	}
	tc.principal = stubPrincipal{permissions: map[string]bool{"assets:view": true}}
	card, beside := told()
	const line = "stock_id points to public.stock.id (not declared; counted on "
	assert.Contains(t, card, "\n\n## Joins Marmot found\n- "+line)
	assert.Contains(t, beside, line)
	assert.Equal(t, 1, strings.Count(card, "not declared"), "neither a guess nor what the source declares")
	assert.Equal(t, 1, strings.Count(card, "public.orders.id"))
	assert.Equal(t, 1, strings.Count(beside, "not declared"))

	joins, err := tc.measured.Joins(context.Background(), a, tablefacts.SeesAll(true))
	require.NoError(t, err)
	require.NoError(t, tc.measured.TurnOff(context.Background(), a, tablefacts.SeesAll(true), joins[0].ID, "Ana"))
	card, beside = told()
	assert.NotContains(t, card+beside, "not declared", "once somebody turned it off")
	require.NoError(t, tc.measured.TurnOn(context.Background(), a, tablefacts.SeesAll(true), joins[0].ID))
	card, beside = told()
	assert.Contains(t, card, line)
	assert.Contains(t, beside, line)

	tc.principal = stubPrincipal{}
	card, beside = told()
	assert.NotContains(t, card+beside, "not declared", "to someone who may not view the tables")
	tc.principal, tc.measured = stubPrincipal{admin: true}, nil
	card, beside = told()
	assert.NotContains(t, card+beside, "not declared", "with data queries off")
}

func TestTheSpanOfAPeriodIsInSearchAndBesideAResultWithNothing(t *testing.T) {
	db := pgtest.TempDB(t)
	a := orderLines()
	a.Schema["columns"] = strings.TrimSuffix(a.Schema["columns"], "]") + `,{"column_name":"report_year","data_type":"integer"}]`
	for _, statement := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('` + a.ID + `', 'order_lines', '` + *a.MRN + `', 'Table', '{postgresql}', 't')`,
		`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`,
		`INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source) VALUES ('` + a.ID + `', 'report_year', 'counts', '{"rows":100,"first":"2010","last":"2020"}', 'integer', 'shop')`,
	} {
		_, err := db.Exec(context.Background(), statement)
		require.NoError(t, err)
	}
	assets := &readAssets{assets: []*asset.Asset{a}}
	tc := readContext(assets)
	tc.principal = stubPrincipal{admin: true}
	tc.measured = tablefacts.NewReader(db, assets, assetdetail.NewStore(db), clean{})
	nothing := noRows{answered{read: []dataquery.AssetContext{{MRN: *a.MRN, Name: "order_lines", Type: "Table"}}}}
	tc.queryService = nothing

	_, err := db.Exec(context.Background(), `INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source, statement) VALUES ($1, 'order_id', 'repeats', $2, 'integer', 'shop', 'SELECT 1')`, a.ID,
		`{"repeats":[{"id":"r","value":{"value":"1","number":true,"rows":40},"same":[{"column":"qty","periods":11,"of":11}],"period":"report_year","grain":"year"}],"types":{"qty":"integer","report_year":"integer"}}`)
	require.NoError(t, err)
	const same = "Where order_id is 1, qty adds up to the same as all other values of order_id together, in 11 of 11 years (counted on "
	assert.Contains(t, must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{ID: a1})), "\n\n## Rows that add up to the same as other rows\n- "+same)

	hits := []SearchHit{{ID: *a.MRN, Kind: kindAsset}}
	found := []*search.Result{{Type: search.ResultTypeAsset, ID: a.ID, Name: "order_lines", Metadata: map[string]any{"mrn": *a.MRN}}}
	tc.addSpans(context.Background(), hits, found)
	assert.Equal(t, "report_year runs from 2010 to 2020", hits[0].Span)

	ask := func(statement string) string {
		res, _, err := tc.queryData(context.Background(), nil, QueryDataInput{Source: "shop", Statement: statement})
		require.NoError(t, err)
		return resultString(res)
	}
	got := ask("SELECT qty FROM order_lines WHERE report_year = 2023")
	assert.Contains(t, got, "No rows after 2020")
	assert.Contains(t, got, "tables that reach 2023")
	assert.NotContains(t, ask("SELECT qty FROM order_lines WHERE report_year = 2015"), "tables that reach")
	assert.Contains(t, ask("SELECT sum(qty) FROM order_lines"), "This query adds up both.")
	assert.NotContains(t, ask("SELECT order_id, sum(qty) FROM order_lines GROUP BY 1"), "adds up both")

	// Of a figure that nothing says adds up it is a guess, which only a person is shown
	a.Schema["columns"] = strings.ReplaceAll(a.Schema["columns"], `"qty"`, `"value"`)
	_, err = db.Exec(context.Background(), `UPDATE asset_facts SET fact = replace(fact::text, '"qty"', '"value"')::jsonb WHERE kind = 'repeats'`)
	require.NoError(t, err)
	page, err := tc.measured.ForPerson().Of(context.Background(), a)
	require.NoError(t, err)
	assert.True(t, slices.ContainsFunc(page, func(m tablefacts.Measured) bool { return len(m.Repeats) == 1 && m.Repeats[0].Guess }))
	assert.NotContains(t, must(t)(tc.discoverData(context.Background(), nil, DiscoverDataInput{ID: a1})), "add up")
	assert.NotContains(t, ask("SELECT sum(value) FROM order_lines"), "adds up")

	tc.principal = auth.NewUserPrincipal(common.GetAnonymousUser("admin"))
	hits[0].Span = ""
	tc.addSpans(context.Background(), hits, found)
	assert.Empty(t, hits[0].Span, "somebody without an account")
}

type noRows struct{ answered }

func (n noRows) Query(context.Context, auth.Principal, dataquery.QueryInput, string) (*dataquery.QueryResult, error) {
	return &dataquery.QueryResult{QueryID: "q1", Columns: []dataquery.QueryColumn{{Name: "n"}}, Context: n.read}, nil
}
