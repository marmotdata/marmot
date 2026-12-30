package dataquery

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func checking(t *testing.T) (*fixture, Checks) {
	t.Helper()
	f := newFixture(t)
	f.sources.sources["warehouse"].CheckTables = true
	checkDialects[testPluginID] = checkDialects["postgresql"]
	t.Cleanup(func() { delete(checkDialects, testPluginID) })
	return f, f.svc.(Checks) //nolint:forcetypeassert // the test is of this
}

var checkedOrders = CheckTable{AssetID: "asset-1", MRN: ordersMRN, From: "orders"}

func TestACheckIsLoggedAsMarmots(t *testing.T) {
	f, checks := checking(t)
	res, err := checks.RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders", 5, new(int64), checkedOrders)
	require.NoError(t, err)
	assert.Len(t, res.Rows, 3)
	q := f.repo.only(t)
	assert.Equal(t, PrincipalMarmot, q.PrincipalType)
	assert.Equal(t, OriginTableCheck, *q.Origin)
	assert.Equal(t, StatusCompleted, q.Status)
	assert.Zero(t, f.trigger.count(), "a check starts no pipeline run, which would start a check")
}

func TestWhatACheckMayNotRun(t *testing.T) {
	plan := func(p pluginsdk.QueryPlan) func(*fixture) { return func(f *fixture) { f.runner.plan = &p } }
	const people = "mrn://table/postgresql/people"
	for name, c := range map[string]struct {
		change func(f *fixture)
		run    string
		want   error
	}{
		"switched off":             {change: func(f *fixture) { f.sources.sources["warehouse"].CheckTables = false }, want: ErrCheckOff},
		"served from elsewhere":    {change: func(f *fixture) { f.sources.sources["warehouse"].Served = true }, want: ErrCheckOff},
		"another plugin":           {change: func(f *fixture) { f.sources.sources["warehouse"].PluginID = "query-test-noquery" }, want: ErrCheckOff},
		"a source that is gone":    {change: func(f *fixture) { delete(f.sources.sources, "warehouse") }, want: ErrCheckOff},
		"a write":                  {run: "DELETE FROM orders", want: ErrCheckRefused},
		"two tables":               {change: plan(pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN, people}}), want: ErrCheckRefused},
		"another table":            {change: plan(pluginsdk.QueryPlan{ReferencedMRNs: []string{people}}), want: ErrCheckRefused},
		"a plan that is not whole": {change: plan(pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN}, Incomplete: true}), want: ErrCheckRefused},
	} {
		t.Run(name, func(t *testing.T) {
			f, checks := checking(t)
			if c.change != nil {
				c.change(f)
			}
			if c.run == "" {
				c.run = "SELECT count(*) FROM orders"
			}
			_, err := checks.RunCheck(context.Background(), "warehouse", c.run, 5, new(int64), checkedOrders)
			require.ErrorIs(t, err, c.want)
			assert.Empty(t, f.repo.queries, "nothing ran")
		})
	}
}

func TestACheckOfAPartitionedTable(t *testing.T) {
	const part = "mrn://table/postgresql/orders_1"
	f, checks := checking(t)
	f.assets.byMRN[part] = &asset.Asset{ID: "asset-9", MRN: strp(part), Name: strp("orders_1"), Type: "Table"}
	table := checkedOrders
	run := func() error {
		_, err := checks.RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders", 5, new(int64), table)
		return err
	}
	f.runner.plan = &pluginsdk.QueryPlan{ReferencedMRNs: []string{part}}
	require.ErrorIs(t, run(), ErrCheckRefused)
	table.Partitions = []string{part}
	require.NoError(t, run())
	f.runner.plan = &pluginsdk.QueryPlan{ReferencedMRNs: []string{part, "mrn://table/postgresql/people"}}
	require.ErrorIs(t, run(), ErrCheckRefused)
}

func TestACheckOfTwoTables(t *testing.T) {
	const people, part = "mrn://table/postgresql/people", "mrn://table/postgresql/people_1"
	f, checks := checking(t)
	f.assets.byMRN[people] = &asset.Asset{ID: "asset-8", MRN: strp(people), Name: strp("people"), Type: "Table"}
	f.assets.byMRN[part] = &asset.Asset{ID: "asset-9", MRN: strp(part), Name: strp("people_1"), Type: "Table"}
	both := []CheckTable{checkedOrders, {AssetID: "asset-8", MRN: people, From: "people", Partitions: []string{part}}}
	run := func(tables []CheckTable, reads ...string) error {
		f.runner.plan = &pluginsdk.QueryPlan{ReferencedMRNs: reads}
		_, err := checks.RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders, people", 5, new(int64), tables...)
		return err
	}
	require.NoError(t, run(both, ordersMRN, people))
	require.NoError(t, run(both, part, ordersMRN))
	require.NoError(t, run([]CheckTable{checkedOrders, checkedOrders}, ordersMRN), "one that is joined to itself")
	require.ErrorIs(t, run(both, ordersMRN), ErrCheckRefused, "one is not read")
	require.ErrorIs(t, run(both[:1], ordersMRN, people), ErrCheckRefused, "one was not given")
	require.ErrorIs(t, run(nil, ordersMRN), ErrCheckRefused)
}

func TestTheOrderInWhichTablesAreChecked(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	exec := func(statement string, args ...any) {
		t.Helper()
		_, err := db.Exec(ctx, statement, args...)
		require.NoError(t, err)
	}
	var id string
	require.NoError(t, db.QueryRow(ctx, `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ('shop', 'postgresql', '{}', '', true, true) RETURNING id`).Scan(&id))
	mrn := func(name string) string { return "mrn://asset/table/postgresql/db.public." + name }
	add := func(name, kind, metadata string) {
		exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by, tags) VALUES ($1::text, $1::text, $2, $3, '{PostgreSQL}', $4, 'test', '{x}')`, name, mrn(name), kind, metadata)
		exec(`INSERT INTO asset_schedules (asset_id, schedule_id) VALUES ($1, $2)`, name, id)
	}
	add("a_small", "Table", `{"row_count": 5}`)
	add("b_odd", "Table", `{"row_count": "many"}`)
	add("c_large", "Table", `{"row_count": "9000"}`)
	add("d_read", "Table", `{}`)
	add("e_pointed_at", "Table", `{}`)
	add("f_asked", "Table", `{}`)
	add("g_parts", "Table", `{"partition_key": "RANGE (day)"}`)
	add("g_parts_1", "Table", `{"partition_key": "LIST (kind)"}`)
	add("g_parts_1_a", "Table", `{}`)
	add("h_view", "View", `{}`)
	exec(`INSERT INTO lineage_events (event_id, event_type, event_time, event_data) VALUES ('00000000-0000-0000-0000-000000000001', 'COMPLETE', now(), '{}')`)
	for _, e := range [][3]string{{"a_small", "e_pointed_at", "FOREIGN_KEY"}, {"d_read", "h_view", "DEPENDS_ON"}, {"g_parts", "g_parts_1", "CONTAINS"}, {"g_parts_1", "g_parts_1_a", "CONTAINS"}} {
		exec(`INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type) VALUES ($1, $2, '00000000-0000-0000-0000-000000000001', $3)`, mrn(e[0]), mrn(e[1]), e[2])
	}
	for name, queries := range map[string]int{"f_asked": 3, "g_parts_1_a": 7} {
		exec(`INSERT INTO data_query_table_stats_hourly (bucket, mrn, principal_type, principal_id, audit_subject, decision, queries) VALUES (now(), $1, 'user', 'u', 'u', 'allowed', $2)`, mrn(name), queries)
	}
	repo := NewPostgresRepository(db)
	tables, _, err := repo.ListSourceTables(ctx, SourceTablesFilter{SourceID: id, Limit: 100, ByWorth: true})
	require.NoError(t, err)
	var names []string
	for _, table := range tables {
		names = append(names, table.Name)
	}
	assert.Equal(t, []string{"g_parts", "f_asked", "e_pointed_at", "d_read", "c_large", "a_small", "b_odd"}, names)
	assert.Equal(t, int64(7), tables[0].Queries)

	parts, err := repo.PartitionsOf(ctx, []string{"g_parts", "a_small"})
	require.NoError(t, err)
	assert.Len(t, parts, 1)
	assert.Len(t, parts["g_parts"], 2)
}

func TestACheckKeepsToItsBudget(t *testing.T) {
	f, checks := checking(t)
	checkDialects[testPluginID] = checkDialects["bigquery"]
	source := f.sources.sources["warehouse"]
	f.runner.plan = &pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN}, EstimatedBytes: 700 << 20}
	table := checkedOrders
	run := func() error {
		// Another run of the pipeline on the same day begins with a budget of its own
		budget := int64(CheckBudget)
		_, err := checks.RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders", 5, &budget, table)
		return err
	}
	limit := func() any { return f.runner.ranWith["max_bytes_billed"] }
	require.NoError(t, run())
	assert.Equal(t, int64(700<<20), limit(), "BigQuery itself refuses to read more than was counted for it")
	require.ErrorIs(t, run(), ErrCheckBudget)

	f.runner.plan.EstimatedBytes = 1
	source.Config = map[string]any{"max_bytes_billed": float64(5 << 20)}
	require.NoError(t, run())
	assert.Equal(t, int64(5<<20), limit(), "a lower limit of the source's own stays")
	source.Config = map[string]any{"max_bytes_billed": float64(5 << 30)}
	require.NoError(t, run())
	assert.Equal(t, int64(10<<20), limit(), "the least that is billed for a table")
	f.runner.plan.EstimatedBytes = 304 << 20
	require.NoError(t, run())
	f.runner.plan.EstimatedBytes = 1
	require.ErrorIs(t, run(), ErrCheckBudget, "the day's budget is used up to the last byte")

	f.runner.plan.EstimatedBytes = CheckBudget + 1
	require.ErrorIs(t, run(), ErrCheckTooLarge)
}

// BigQuery says 0 bytes of a table with rules for its rows, whatever reading it costs.
func TestACheckWhoseCostIsNotKnownIsNotRun(t *testing.T) {
	f, checks := checking(t)
	checkDialects[testPluginID] = checkDialects["bigquery"]
	f.runner.plan = &pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN}}
	none, some := int64(0), int64(5)
	for name, c := range map[string]struct {
		rows *int64
		want error
	}{"rows": {&some, ErrCheckCost}, "nobody knows how many": {nil, ErrCheckCost}, "no rows": {&none, nil}} {
		table := checkedOrders
		table.RowCount = c.rows
		_, err := checks.RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders", 5, new(int64(CheckBudget)), table)
		require.ErrorIs(t, err, c.want, name)
	}
	assert.Len(t, f.repo.queries, 1)
}

// Of a table with a billion rows the two ends of an index are read, and nothing whose plan reads more or doesn't say.
func TestACheckReadsNoMoreThanItsPlanMay(t *testing.T) {
	f, checks := checking(t)
	table := checkedOrders
	table.Within = 32 << 20
	run := func(estimated int64) error {
		f.runner.plan = &pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN}, EstimatedBytes: estimated}
		_, err := checks.RunCheck(context.Background(), "warehouse", "SELECT min(day), max(day) FROM orders", 1, new(int64(CheckBudget)), table)
		return err
	}
	require.ErrorIs(t, run(0), ErrCheckTooLarge)
	require.ErrorIs(t, run(table.Within+1), ErrCheckTooLarge)
	assert.Empty(t, f.runner.ranWith, "none of them ran")
	require.NoError(t, run(16<<10))
}

func TestWhatChecksReadTodayIsKnownAfterARestart(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	repo := NewPostgresRepository(db)
	var ids [2]string
	for i, name := range []string{"shop", "other"} {
		require.NoError(t, db.QueryRow(ctx, `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ($1, 'bigquery', '{}', '', true, true) RETURNING id`, name).Scan(&ids[i]))
	}
	origin := OriginTableCheck
	add := func(source string, read int64) string {
		q := &Query{PrincipalType: PrincipalMarmot, PrincipalID: PrincipalMarmot, AuditSubject: PrincipalMarmot, Client: PrincipalMarmot, Origin: &origin, SourceID: &source, SourceName: "x", Statement: "SELECT 1", Decision: DecisionAllowed, Status: StatusRunning, MayRead: read}
		require.NoError(t, repo.CreateQuery(ctx, q))
		return q.ID
	}
	add(ids[0], 5)
	add(ids[0], 7)
	add(ids[1], 100)
	_, err := db.Exec(ctx, `UPDATE data_queries SET started_at = now() - interval '1 day' WHERE id = $1`, add(ids[0], 1000))
	require.NoError(t, err)
	read, err := checksReadToday(ctx, db, ids[0])
	require.NoError(t, err)
	assert.Equal(t, int64(12), read)
}

func TestWhatMarmotRanCanBeLeftOutOfTheLog(t *testing.T) {
	repo := NewPostgresRepository(pgtest.TempDB(t))
	ctx := context.Background()
	const table = "mrn://asset/table/postgresql/shop.orders"
	for _, who := range []string{PrincipalMarmot, "user"} {
		q := &Query{PrincipalType: who, PrincipalID: who, AuditSubject: who, Client: ClientAPI, SourceName: "shop", Statement: "SELECT 1", ReferencedMRNs: []string{table}, Decision: DecisionAllowed, Status: StatusRunning}
		require.NoError(t, repo.CreateQuery(ctx, q))
		require.NoError(t, repo.CompleteQuery(ctx, q.ID, QueryOutcome{Status: StatusCompleted}))
	}
	_, all, err := repo.ListQueries(ctx, QueryFilter{MRN: table, Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, 2, all, "the audit keeps them")
	list, total, err := repo.ListQueries(ctx, QueryFilter{MRN: table, WithoutMarmot: true, Limit: 10})
	require.NoError(t, err)
	assert.Equal(t, 1, total)
	require.Len(t, list, 1)
	assert.Equal(t, "user", list[0].PrincipalType)
	stats, err := repo.AssetStats(ctx, table, StatsFilter{From: time.Now().Add(-24 * time.Hour), To: time.Now().Add(time.Hour)})
	require.NoError(t, err)
	assert.Equal(t, int64(1), stats.Queries, "the number on the tab is of the same queries")
}

func TestACheckOfAFileAnotherProgramHoldsWaits(t *testing.T) {
	f, checks := checking(t)
	busy := status.Error(codes.Aborted, "Could not set lock on file")
	run := func() error {
		_, err := checks.RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders", 5, new(int64(CheckBudget)), checkedOrders)
		return err
	}
	f.runner.execErr = busy
	require.ErrorIs(t, run(), ErrCheckTableBusy, "a server's other tables can be read")
	f.runner.planErr = busy
	require.ErrorIs(t, run(), ErrCheckTableBusy)
	f.runner.planErr = nil
	checkDialects[testPluginID] = checkDialects["duckdb"]
	require.ErrorIs(t, run(), ErrCheckBusy, "taken between the plan and the statement")
	f.runner.planErr = busy
	require.ErrorIs(t, run(), ErrCheckBusy)
}

// Whoever watches their database sees which statements are Marmot's own.
func TestACheckSaysWhoStartedIt(t *testing.T) {
	const statement = "SELECT count(*) FROM orders"
	for engine, want := range map[string]string{
		"mysql": "/* Marmot: counting for the catalog */ " + statement, "mariadb": "/* Marmot: counting for the catalog */ " + statement, "clickhouse": "/* Marmot: counting for the catalog */ " + statement,
		"postgresql": statement, "sqlite": statement,
	} {
		f, checks := checking(t)
		checkDialects[testPluginID] = checkDialects[engine]
		_, err := checks.RunCheck(context.Background(), "warehouse", statement, 5, new(int64), checkedOrders)
		require.NoError(t, err)
		assert.Equal(t, want, f.runner.lastReq.Statement, engine)
		for _, q := range f.repo.queries {
			assert.Equal(t, want, q.Statement, "the audit has what was run")
		}
	}
}

func TestADayHoldsForServersBesideEachOther(t *testing.T) {
	db := pgtest.TempDB(t)
	var id string
	require.NoError(t, db.QueryRow(t.Context(), `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ('shop', 'bigquery', '{}', '', true, true) RETURNING id`).Scan(&id))
	origin := OriginTableCheck
	var ran atomic.Int64
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			q := &Query{PrincipalType: PrincipalMarmot, PrincipalID: PrincipalMarmot, AuditSubject: PrincipalMarmot, Client: PrincipalMarmot, Origin: &origin, SourceID: &id, SourceName: "shop", Statement: "SELECT 1", Decision: DecisionAllowed, Status: StatusRunning, MayRead: 200}
			within, err := NewPostgresRepository(db).CreateCheck(t.Context(), q, 1000)
			assert.NoError(t, err)
			assert.Equal(t, within, q.ID != "")
			if within {
				ran.Add(1)
			}
		})
	}
	wg.Wait()
	assert.Equal(t, int64(5), ran.Load())
}

// A column that is text by now is quoted in what the database says of reading it as a number, and nothing of that is kept, logged or given back.
func TestWhatADatabaseQuotesInAnErrorOfACheckIsNotKept(t *testing.T) {
	db := pgtest.TempDB(t)
	for statement, code := range map[string]string{
		"SELECT v::numeric FROM (SELECT '1 High Street'::text AS v) x":                  "22P02",
		"SELECT v::date FROM (SELECT '1 High Street'::text AS v) x":                     "22007",
		"DO $$ BEGIN RAISE EXCEPTION 'no such town as %', '1 High Street'; END $$":      "P0001",
		"SELECT v::tsquery FROM (SELECT '1 High Street'::text AS v) x":                  "42601",
		"SELECT v::numeric FROM (SELECT '(SQLSTATE 08000) 1 High Street'::text AS v) x": "22P02",
	} {
		_, quoted := db.Exec(t.Context(), statement)
		require.ErrorContains(t, quoted, "1 High Street")
		f, checks := checking(t)
		f.runner.execErr = quoted
		_, err := checks.RunCheck(t.Context(), "warehouse", "SELECT count(*) FROM orders", 5, new(int64), checkedOrders)
		require.ErrorIs(t, err, ErrCheckFailed)
		require.ErrorContains(t, err, code)
		assert.NotContains(t, err.Error(), "High Street")
		q := f.repo.only(t)
		assert.Contains(t, *q.Error, code)
		assert.NotContains(t, *q.Error, "High Street")
	}
	// What the plan meets says nothing of the rows, and neither does a permission
	_, plain := db.Exec(t.Context(), "SELECT count(gone) FROM pg_class")
	f, checks := checking(t)
	f.runner.planErr = plain
	_, err := checks.RunCheck(t.Context(), "warehouse", "SELECT count(*) FROM orders", 5, new(int64), checkedOrders)
	require.ErrorContains(t, err, `column "gone" does not exist`)
	f, checks = checking(t)
	f.runner.execErr = errors.New("ERROR: permission denied for table orders (SQLSTATE 42501)")
	_, err = checks.RunCheck(t.Context(), "warehouse", "SELECT count(*) FROM orders", 5, new(int64), checkedOrders)
	require.ErrorContains(t, err, "permission denied for table orders")
}

func TestACheckThatPanicsIsLoggedAsFailed(t *testing.T) {
	f, _ := checking(t)
	f.svc = NewService(f.repo, f.sources, f.assets, brokenRunner{f.runner}, f.trigger, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 100, MaxRowsCap: 1000})
	_, err := f.svc.(Checks).RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders", 5, new(int64), checkedOrders) //nolint:forcetypeassert // as above
	require.ErrorIs(t, err, fault.Err)
	assert.Equal(t, StatusFailed, f.repo.only(t).Status, "and not running for ever")
}

func TestACheckReachesTheDatabaseOfItsTable(t *testing.T) {
	f, checks := checking(t)
	orders := checkedOrders
	orders.Database = "shop"
	_, err := checks.RunCheck(t.Context(), "warehouse", "SELECT count(*) FROM orders", 5, new(int64), orders)
	require.NoError(t, err)
	assert.Equal(t, "shop", f.runner.lastCfg["query_database"], "it is planned there")
	assert.Equal(t, "shop", f.runner.ranWith["query_database"])
	assert.NotContains(t, f.sources.sources["warehouse"].Config, "query_database", "people's queries stay where they were")

	f.runner.executed = false
	_, err = checks.RunCheck(t.Context(), "warehouse", "SELECT count(*) FROM orders, people", 5, new(int64), orders, CheckTable{AssetID: "asset-2", Database: "billing"})
	require.ErrorIs(t, err, ErrCheckRefused)
	assert.False(t, f.runner.executed)
}
