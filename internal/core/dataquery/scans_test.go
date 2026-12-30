package dataquery

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func init() {
	// As a stand-in for the plugins, whose ID decides what is asked
	for _, id := range []string{"postgresql", "timescale", "mysql"} {
		_ = plugin.GetRegistry().Register(pluginsdk.Meta{ID: id, Name: id, SupportsQuery: true}, nopSource{})
	}
}

var (
	quotedText = regexp.MustCompile(`'(?:[^']|'')*'`)
	// calledName is what stands before a bracket, castName behind a cast and readName behind FROM or JOIN.
	calledName = regexp.MustCompile(`([\w.]+)\s*\(`)
	castName   = regexp.MustCompile(`::\s*([\w.]+)`)
	readName   = regexp.MustCompile(`\b(?:FROM|JOIN)\s+([\w.]+)`)
	operator   = regexp.MustCompile(`OPERATOR\(pg_catalog\.[-+*/<>=~!@#%^&|?]+\)`)
	bareSign   = regexp.MustCompile(`[-+*/<>=~!@#%^&|?]+`)
	// bareWord is what looks for an operator or a function by itself, and castWord a cast written out.
	bareWord = regexp.MustCompile(`(?i)\b(?:I?LIKE|SIMILAR|BETWEEN|AT\s+TIME|OVERLAPS|IN|NULLIF|USING|NATURAL|DISTINCT|GREATEST|LEAST|EXTRACT|CAST|CASE\s+[^W\s]\S*|ANY|ALL|SOME)\b`)
)

// notCalls are words of SQL itself that a bracket may follow.
var notCalls = map[string]bool{"FROM": true, "JOIN": true, "EXISTS": true, "coalesce": true}

// withoutSchemas are the names in a statement that are looked up in the search path of whoever runs it, where others may have put something of that name.
func withoutSchemas(statement string) (out []string) {
	s := quotedText.ReplaceAllString(statement, "''")
	for _, m := range readName.FindAllStringSubmatch(s, -1) {
		if !strings.HasPrefix(m[1], "pg_catalog.") {
			out = append(out, "table "+m[1])
		}
	}
	s = operator.ReplaceAllString(s, " ")
	for _, m := range castName.FindAllStringSubmatch(s, -1) {
		if !strings.HasPrefix(m[1], "pg_catalog.") {
			out = append(out, "type "+m[1])
		}
	}
	for _, m := range calledName.FindAllStringSubmatch(s, -1) {
		if !strings.HasPrefix(m[1], "pg_catalog.") && !notCalls[m[1]] {
			out = append(out, "function "+m[1])
		}
	}
	for _, m := range append(bareSign.FindAllString(s, -1), bareWord.FindAllString(s, -1)...) {
		out = append(out, "operator "+m)
	}
	return out
}

func TestEveryNameHasItsSchema(t *testing.T) {
	require.Len(t, tableScans, 2)
	assert.Empty(t, withoutSchemas(readsElsewhere))
	for name, s := range tableScans {
		assert.Empty(t, withoutSchemas(s), "%s: a plain login may have put a function, an operator, a type or a table of that name where Marmot's login looks, and it would run as that login. Write pg_catalog. before it, and OPERATOR(pg_catalog.=) for =", name)
	}
	for _, s := range []string{
		"SELECT length(a) FROM pg_catalog.y", "SELECT a::text FROM pg_catalog.y", "SELECT CAST(a AS text) FROM pg_catalog.y", "SELECT 1 FROM y", "SELECT 1 FROM public.y", "SELECT 1 FROM pg_catalog.y JOIN z ON true", "SELECT 1 FROM pg_catalog.y WHERE a = b",
		"SELECT 1 FROM pg_catalog.y WHERE a OPERATOR(public.=) b", "SELECT 1 FROM pg_catalog.y WHERE a IN (1)", "SELECT 1 FROM pg_catalog.y WHERE a LIKE 'b'", "SELECT a AT TIME ZONE 'UTC' FROM pg_catalog.y", "SELECT public.length(a) FROM pg_catalog.y",
		"SELECT nullif(a, b) FROM pg_catalog.y", "SELECT 1 FROM pg_catalog.y JOIN pg_catalog.z USING (a)", "SELECT a IS DISTINCT FROM b FROM pg_catalog.y", "SELECT CASE a WHEN 1 THEN 2 END FROM pg_catalog.y", "SELECT 1 FROM pg_catalog.y WHERE a BETWEEN 1 AND 2",
	} {
		assert.NotEmpty(t, withoutSchemas(s), s)
	}
}

// scansBench is a database that stands for a source, asked on one connection.
type scansBench struct {
	*testing.T
	conn *pgx.Conn
}

func newScansBench(t *testing.T) *scansBench {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), pgtest.TempDB(t).Config().ConnConfig.Copy())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return &scansBench{t, conn}
}

func (b *scansBench) exec(statement string) {
	b.Helper()
	_, err := b.conn.Exec(context.Background(), statement)
	require.NoError(b, err, statement)
}

func (b *scansBench) read(statement string) ([][]any, error) {
	rows, err := b.conn.Query(context.Background(), statement)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) ([]any, error) { return row.Values() })
}

// Others plant functions and operators that fit better than the server's own, and some that are the same, where Marmot's login looks before it looks in pg_catalog.
func TestNothingPlantedRunsAsMarmot(t *testing.T) {
	b := newScansBench(t)
	for _, f := range [][3]string{
		{"pg_partition_root", "regclass", "regclass"}, {"pg_partition_root", "oid", "regclass"}, {"text", "name", "text"}, {"int8", "numeric", "bigint"}, {"int8", "integer", "bigint"}, {"oid", "regclass", "oid"}, {"count", "oid", "bigint"}, {"date_part", "text, timestamptz", "float8"}, {"pg_stat_get_bgwriter_stat_reset_time", "", "timestamptz"}, {"pg_stat_get_db_stat_reset_time", "oid", "timestamptz"}, {"current_database", "", "name"}, {"current_setting", "text", "text"},
		{"planted_oids", "oid, oid", "boolean"}, {"planted_names", "name, name", "boolean"}, {"planted_mixed", "name, text", "boolean"}, {"planted_big", "bigint, bigint", "bigint"}, {"planted_bigint", "bigint, integer", "bigint"}, {"planted_step", "numeric, bigint", "numeric"},
	} {
		b.exec(fmt.Sprintf(`CREATE FUNCTION public.%s(%s) RETURNS %s LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'planted %s'; END $$`, f[0], f[1], f[2], f[0]))
	}
	for _, o := range [][4]string{{"=", "oid", "oid", "planted_oids"}, {"=", "name", "name", "planted_names"}, {"=", "name", "text", "planted_mixed"}, {"+", "bigint", "bigint", "planted_big"}, {"+", "bigint", "integer", "planted_bigint"}} {
		b.exec(fmt.Sprintf(`CREATE OPERATOR public.%s (LEFTARG = %s, RIGHTARG = %s, FUNCTION = public.%s)`, o[0], o[1], o[2], o[3]))
	}
	b.exec(`CREATE AGGREGATE public.sum(bigint) (SFUNC = public.planted_step, STYPE = numeric, INITCOND = '0')`)
	b.exec(`CREATE TABLE public.pg_stat_user_tables (relid oid, schemaname name, relname name, seq_scan bigint, idx_scan bigint)`)
	b.exec(`CREATE TABLE public.pg_class (oid oid)`)
	b.exec(`CREATE FUNCTION public.unnest(text[]) RETURNS SETOF text LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'planted unnest'; END $$`)
	b.exec(`CREATE TABLE public.pg_index (indrelid oid, indexrelid oid)`)
	b.exec(`CREATE TABLE orders (id int)`)
	for _, path := range []string{"public", "public, pg_catalog", "pg_catalog, pg_temp"} {
		b.exec("SET search_path = " + path)
		if path == "public, pg_catalog" {
			for _, control := range []string{"SELECT 1::oid = 2::oid", "SELECT sum(1::bigint)", "SELECT pg_partition_root(1::oid)"} {
				_, err := b.read(control)
				require.ErrorContains(t, err, "planted", control)
			}
		}
		for plugin, s := range tableScans {
			rows, err := b.read(s)
			require.NoError(t, err, "%s on %s", plugin, path)
			assert.NotEmpty(t, rows)
		}
		_, err := b.read(readsElsewhere)
		require.NoError(t, err, path)
	}
}

// Asked of a real server, which counts for itself.
func TestTheCountersOfASource(t *testing.T) {
	b := newScansBench(t)
	for _, s := range []string{
		`CREATE SCHEMA sales`, `CREATE SCHEMA "Old Stuff"`,
		`CREATE TABLE sales.orders (id int)`, `CREATE TABLE orders (id int)`, `CREATE TABLE "Old Stuff"."Order Items" (id int)`, `CREATE TABLE sales.never (id int)`,
		`CREATE TABLE sales.visits (id int, day int) PARTITION BY RANGE (day)`, `CREATE TABLE sales.visits_1 PARTITION OF sales.visits FOR VALUES FROM (0) TO (10) PARTITION BY RANGE (id)`,
		`CREATE TABLE sales.visits_1_1 PARTITION OF sales.visits_1 FOR VALUES FROM (0) TO (10)`, `CREATE TABLE sales.visits_2 PARTITION OF sales.visits FOR VALUES FROM (10) TO (20)`,
		`CREATE TABLE sales.child () INHERITS (sales.orders)`,
		`SELECT * FROM ONLY sales.orders`, `SELECT * FROM ONLY sales.orders`, `SELECT * FROM "Old Stuff"."Order Items"`, `SELECT * FROM sales.visits WHERE day = 1 AND id = 1`, `SELECT * FROM sales.visits`, `SELECT * FROM sales.child`,
	} {
		b.exec(s)
	}
	tables := []SourceTable{}
	for id, place := range map[string][2]string{"orders": {"sales", "orders"}, "public": {"public", "orders"}, "blank": {"Old Stuff", "Order Items"}, "never": {"sales", "never"}, "visits": {"sales", "visits"}, "child": {"sales", "child"}, "gone": {"sales", "gone"}} {
		tables = append(tables, SourceTable{AssetID: id, place: place})
	}
	want := map[string]int64{"orders": 2, "public": 0, "blank": 1, "never": 0, "visits": 3, "child": 1}
	for plugin, s := range tableScans {
		assert.EventuallyWithT(t, func(c *assert.CollectT) {
			rows, err := b.read(s)
			require.NoError(c, err)
			got, err := scansByAsset(tables, rows)
			require.NoError(c, err)
			counts := map[string]int64{}
			for id, is := range got {
				counts[id] = is.Count
			}
			assert.Equal(c, want, counts, plugin)
		}, 20*time.Second, 500*time.Millisecond)
	}
}

// Each of these makes a counter begin anew or count something else, and none is seen by the count alone once it has risen again.
func TestWhatChangesTheMarkOfACounter(t *testing.T) {
	b := newScansBench(t)
	for _, s := range []string{`CREATE TABLE orders (id int)`, `CREATE TABLE other (id int)`, `CREATE TABLE visits (id int) PARTITION BY RANGE (id)`, `CREATE TABLE visits_1 PARTITION OF visits FOR VALUES FROM (0) TO (10)`, `CREATE TABLE visits_2 PARTITION OF visits FOR VALUES FROM (10) TO (20)`} {
		b.exec(s)
	}
	tables := []SourceTable{{AssetID: "orders", place: [2]string{"public", "orders"}}, {AssetID: "other", place: [2]string{"public", "other"}}, {AssetID: "visits", place: [2]string{"public", "visits"}}}
	read := func(plugin string) map[string]Scanned {
		rows, err := b.read(tableScans[plugin])
		require.NoError(t, err)
		out, err := scansByAsset(tables, rows)
		require.NoError(t, err)
		require.Len(t, out, 3)
		return out
	}
	for plugin := range tableScans {
		for _, c := range []struct {
			does    string
			changes []string
		}{
			{`SELECT * FROM orders, other, visits`, nil},
			{`INSERT INTO orders VALUES (1)`, nil},
			{`TRUNCATE orders`, nil},
			{`ALTER TABLE orders ADD COLUMN IF NOT EXISTS note text`, nil},
			{`SELECT pg_stat_reset_single_table_counters('other'::regclass)`, []string{"orders", "other", "visits"}},
			{`SELECT pg_stat_reset()`, []string{"orders", "other", "visits"}},
			{`DROP TABLE orders; CREATE TABLE orders (id int)`, []string{"orders"}},
			// What an index was scanned goes with it, so as many reads of others would not show
			{`CREATE INDEX orders_id ON orders (id)`, []string{"orders"}},
			{`DROP INDEX orders_id`, []string{"orders"}},
			{`ALTER TABLE visits DETACH PARTITION visits_2`, []string{"visits"}},
			{`ALTER TABLE visits ATTACH PARTITION visits_2 FOR VALUES FROM (10) TO (20)`, []string{"visits"}},
			{`DROP TABLE visits_2; CREATE TABLE visits_2 PARTITION OF visits FOR VALUES FROM (10) TO (20)`, []string{"visits"}},
		} {
			time.Sleep(1100 * time.Millisecond)
			before := read(plugin)
			b.exec(c.does)
			time.Sleep(1100 * time.Millisecond)
			after := read(plugin)
			var changed []string
			for _, id := range []string{"orders", "other", "visits"} {
				if before[id].Mark != after[id].Mark {
					changed = append(changed, id)
				}
			}
			assert.Equal(t, c.changes, changed, "%s: %s", plugin, c.does)
		}
	}
}

// A copy of a database that takes its name has the same tables with the same ids and counters of its own.
func TestACounterIsOfOneDatabase(t *testing.T) {
	admin, source := newScansBench(t), newScansBench(t)
	source.exec(`CREATE TABLE orders (id int)`)
	tables := []SourceTable{{AssetID: "orders", place: [2]string{"public", "orders"}}}
	read := func(b *scansBench) string {
		rows, err := b.read(tableScans["postgresql"])
		require.NoError(t, err)
		out, err := scansByAsset(tables, rows)
		require.NoError(t, err)
		require.Len(t, out, 1)
		return out["orders"].Mark
	}
	before, config := read(source), source.conn.Config().Copy()
	require.NoError(t, source.conn.Close(t.Context()))
	config.Database += "_copy"
	admin.exec("CREATE DATABASE " + pgx.Identifier{config.Database}.Sanitize() + " TEMPLATE " + pgx.Identifier{source.conn.Config().Database}.Sanitize())
	t.Cleanup(func() { admin.exec("DROP DATABASE " + pgx.Identifier{config.Database}.Sanitize() + " WITH (FORCE)") })
	conn, err := pgx.ConnectConfig(t.Context(), config)
	require.NoError(t, err)
	defer func() { _ = conn.Close(context.Background()) }()
	assert.NotEqual(t, before, read(&scansBench{t, conn}))
}

// A table is only taken for scanned by Marmot once its statement was sent. To plan a statement can move the counters too: a direct join of two indexed columns adds 2 to each table in PostgreSQL 14, 17 and 19. The counts and joins that Marmot writes, which group each side first, added nothing there.
func TestACheckSaysWhetherItsStatementWasSent(t *testing.T) {
	for name, c := range map[string]struct {
		change func(f *fixture)
		sent   bool
	}{
		"no plan":      {func(f *fixture) { f.runner.planErr = errors.New("locked") }, false},
		"another plan": {func(f *fixture) { f.runner.plan = &pluginsdk.QueryPlan{} }, false},
		"no answer":    {func(f *fixture) { f.runner.execErr = errors.New("gone") }, true},
	} {
		f, checks := checking(t)
		c.change(f)
		_, err := checks.RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders", 5, new(int64), checkedOrders)
		require.Error(t, err, name)
		assert.Equal(t, c.sent, errors.As(err, new(RanError)), name)
	}
}

func TestADatabaseThatCountsNothingSaysSo(t *testing.T) {
	b := newScansBench(t)
	b.exec(`CREATE TABLE orders (id int)`)
	b.exec(`SET track_counts = off`)
	for _, s := range tableScans {
		rows, err := b.read(s)
		require.NoError(t, err)
		_, err = scansByAsset(nil, rows)
		assert.ErrorIs(t, err, ErrNotCounting)
	}
}

func TestACounterIsOfOneTable(t *testing.T) {
	tables := []SourceTable{{AssetID: "a", place: [2]string{"s", "a"}}, {AssetID: "b", place: [2]string{"s.b", "c"}}, {AssetID: "b2", place: [2]string{"s", "b.c"}}, {AssetID: "d1", place: [2]string{"s", "d"}}, {AssetID: "d2", place: [2]string{"s", "d"}}, {AssetID: "e", place: [2]string{"s", "e"}}, {AssetID: "f", place: [2]string{"s", "f"}}, {AssetID: "g", place: [2]string{"s", "g"}}}
	got, err := scansByAsset(tables, rowsOf([][]any{{"s", "a", int64(1)}, {"s.b", "c", float64(2)}, {"s", "b.c", "3"}, {"s", "d", int64(4)}, {"s", "e", int64(-1)}, {"s", "f", 1.5}, {"s", "g", nil}, {"other", "a", int64(9)}}))
	require.NoError(t, err)
	mark := "[16384 1 16384 1.5 0] [5 2 32769]"
	assert.Equal(t, map[string]Scanned{"a": {Count: 1, Mark: mark}, "b": {Count: 2, Mark: mark}, "b2": {Count: 3, Mark: mark}}, got)
	for _, bad := range [][]any{{"s"}, {nil, "a", int64(1)}, {"s", 1, int64(1)}} {
		_, err := scansByAsset(tables, rowsOf([][]any{bad}))
		assert.ErrorIs(t, err, errNoScans)
	}
	off := rowsOf([][]any{{"s", "a", int64(1)}})
	off[0][8] = "off"
	_, err = scansByAsset(tables, off)
	assert.ErrorIs(t, err, ErrNotCounting)
}

// rowsOf puts behind the count of each table what its mark is made of.
func rowsOf(rows [][]any) (out [][]any) {
	for _, r := range rows {
		out = append(out, append(slices.Clone(r), int64(16384), int64(1), int64(16384), 1.5, float64(0), "on", int64(0), int64(0), true, int64(5), int64(2), int64(32769)))
	}
	return out
}

func scannedSource(t *testing.T, pluginID string) *fixture {
	t.Helper()
	f := newFixture(t)
	f.sources.sources["warehouse"].CheckTables, f.sources.sources["warehouse"].PluginID = true, pluginID
	f.repo.tables = []SourceTable{{AssetID: "asset-1", MRN: ordersMRN, Name: "orders", Type: "Table"}}
	f.repo.tableMeta = map[string]map[string]any{ordersMRN: {"schema": "sales", "table_name": "orders"}}
	f.runner.chunks = []pluginsdk.QueryResultChunk{{Columns: []pluginsdk.QueryColumn{{Name: "a"}, {Name: "b"}, {Name: "c"}}, Rows: rowsOf([][]any{{"sales", "orders", int64(7)}, {"sales", "private", int64(9)}})}}
	return f
}

func TestReadingCountersIsMarmotsOwn(t *testing.T) {
	for _, id := range []string{"postgresql", "timescale"} {
		f := scannedSource(t, id)
		got, err := f.svc.(Scans).TableScans(context.Background(), "warehouse") //nolint:forcetypeassert // the test is of this
		require.NoError(t, err)
		assert.Equal(t, map[string]Scanned{"asset-1": {Count: 7, Mark: "[16384 1 16384 1.5 0] [5 2 32769]", Unseen: true}}, got, "what it answers to whether it is read elsewhere is no plain no")
		var asked []string
		for _, q := range f.repo.queries {
			asked = append(asked, q.Statement)
			assert.Equal(t, PrincipalMarmot, q.PrincipalType)
			assert.Empty(t, q.ReferencedMRNs, "it is nobody's use of a table")
		}
		assert.ElementsMatch(t, []string{tableScans[id], readsElsewhere}, asked)
		assert.Equal(t, PrincipalMarmot, f.runner.lastReq.Identity)
	}
}

func TestReadingCountersIsAskedForEachTime(t *testing.T) {
	for name, change := range map[string]func(s *Source){
		"switched off":          func(s *Source) { s.CheckTables = false },
		"served from elsewhere": func(s *Source) { s.Served = true },
		"counts nothing":        func(s *Source) { s.PluginID = "mysql" },
	} {
		f := scannedSource(t, "postgresql")
		_, err := f.svc.(Scans).TableScans(context.Background(), "warehouse") //nolint:forcetypeassert // the test is of this
		require.NoError(t, err)
		f.runner.executed = false
		change(f.sources.sources["warehouse"])
		_, err = f.svc.(Scans).TableScans(context.Background(), "warehouse") //nolint:forcetypeassert // the test is of this
		require.ErrorIs(t, err, ErrCheckOff, name)
		assert.False(t, f.runner.executed, name)
	}
}

func TestAnErrorOfTheCountersIsInFixedWords(t *testing.T) {
	f := scannedSource(t, "postgresql")
	f.runner.execErr = errors.New(`relation "secret_customers" went wrong`)
	_, err := f.svc.(Scans).TableScans(context.Background(), "warehouse") //nolint:forcetypeassert // the test is of this
	require.ErrorIs(t, err, ErrCheckFailed)
	assert.NotContains(t, err.Error(), "secret")
	assert.Equal(t, "the source's counters could not be read", *f.repo.only(t).Error)
}

// Asked of a real server: every way of reading a table shows in some figure, but for a row fetched by its place alone, and Marmot's own statements read each row once.
func TestEveryReadOfATableShows(t *testing.T) {
	b := newScansBench(t)
	b.exec(`CREATE TABLE orders AS SELECT n AS id, n % 5 AS kind FROM generate_series(1, 300000) n`)
	b.exec(`CREATE INDEX ON orders (id)`)
	b.exec(`ANALYZE orders`)
	b.exec(`SET max_parallel_workers_per_gather = 2`)
	tables := []SourceTable{{AssetID: "orders", place: [2]string{"public", "orders"}}}
	read := func() Scanned {
		// The session keeps its counts back for a while otherwise
		b.exec(`SELECT pg_stat_force_next_flush()`)
		rows, err := b.read(tableScans["postgresql"])
		require.NoError(t, err)
		got, err := scansByAsset(tables, rows)
		require.NoError(t, err)
		require.Contains(t, got, "orders")
		assert.False(t, got["orders"].Unseen)
		return got["orders"]
	}
	for statement, tuples := range map[string]int64{
		`SELECT count(*), count(kind) FROM orders`:                 300000,
		`SELECT kind, count(*) FROM orders GROUP BY kind LIMIT 52`: 300000,
		`SELECT count(*) FROM orders TABLESAMPLE SYSTEM (50)`:      -1,
		`SELECT count(*) FROM orders WHERE ctid < '(10,1)'`:        -1,
		`SELECT * FROM orders LIMIT 1`:                             1,
		`SELECT kind FROM orders WHERE id = 7`:                     0,
	} {
		before := read()
		b.exec(statement)
		after := read()
		assert.True(t, after.Count > before.Count || after.Tuples > before.Tuples, statement)
		if tuples >= 0 {
			assert.Equal(t, tuples, after.Tuples-before.Tuples, statement)
		}
		assert.Equal(t, tuples == 0, after.Index > before.Index, statement)
	}
	before := read()
	b.exec(`ANALYZE orders`)
	b.exec(`VACUUM orders`)
	assert.Equal(t, before, read(), "what the server does by itself is no read")
}

func TestATableWhoseReadsDoNotAllCount(t *testing.T) {
	b := newScansBench(t)
	for _, s := range []string{
		`CREATE TABLE orders (id int)`, `CREATE TABLE hyper (id int)`, `CREATE SCHEMA _timescaledb_internal`, `CREATE TABLE _timescaledb_internal.chunk () INHERITS (hyper)`,
		`CREATE TABLE visits (id int) PARTITION BY RANGE (id)`, `CREATE TABLE visits_1 PARTITION OF visits FOR VALUES FROM (0) TO (10)`,
		`CREATE TABLE far (id int) PARTITION BY RANGE (id)`, `CREATE TABLE far_1 PARTITION OF far FOR VALUES FROM (0) TO (10) PARTITION BY RANGE (id)`, `CREATE TABLE far_1_0 PARTITION OF far_1 FOR VALUES FROM (0) TO (5)`,
		`CREATE FOREIGN DATA WRAPPER nothing`, `CREATE SERVER away FOREIGN DATA WRAPPER nothing`, `CREATE FOREIGN TABLE far_1_1 PARTITION OF far_1 FOR VALUES FROM (5) TO (10) SERVER away`,
		`CREATE ACCESS METHOD columnar TYPE TABLE HANDLER heap_tableam_handler`, `CREATE TABLE packed (id int) USING columnar`,
	} {
		b.exec(s)
	}
	var tables []SourceTable
	for _, name := range []string{"orders", "hyper", "visits", "far", "packed"} {
		tables = append(tables, SourceTable{AssetID: name, place: [2]string{"public", name}})
	}
	for plugin, s := range tableScans {
		rows, err := b.read(s)
		require.NoError(t, err)
		got, err := scansByAsset(tables, rows)
		require.NoError(t, err)
		unseen := map[string]bool{}
		for id, is := range got {
			unseen[id] = is.Unseen
		}
		assert.Equal(t, map[string]bool{"orders": false, "hyper": true, "visits": false, "far": true, "packed": true}, unseen, plugin)
	}
}

func TestAServerWithAStandbySaysSo(t *testing.T) {
	b := newScansBench(t)
	says := func() bool {
		rows, err := b.read(readsElsewhere)
		require.NoError(t, err)
		return !saysNo(rows)
	}
	b.exec(`SELECT pg_create_physical_replication_slot('marmot_test_' || pg_backend_pid(), false, true)`)
	assert.True(t, says())
	b.exec(`SELECT pg_drop_replication_slot('marmot_test_' || pg_backend_pid())`)
	if rows, err := b.read(`SELECT 1 FROM pg_replication_slots UNION ALL SELECT 1 FROM pg_stat_replication`); err == nil && len(rows) == 0 {
		assert.False(t, says())
	}
	b.exec(`CREATE FUNCTION aurora_version() RETURNS text LANGUAGE sql AS 'SELECT 1::text'`)
	assert.True(t, says())
}

func TestOnlyAPlainNoIsANo(t *testing.T) {
	for _, no := range []any{false, "f", "false"} {
		assert.True(t, saysNo([][]any{{no}}))
	}
	for _, rows := range [][][]any{nil, {}, {{}}, {{nil}}, {{true}}, {{"t"}}, {{""}}, {{false, false}}, {{false}, {false}}} {
		assert.False(t, saysNo(rows), "%v", rows)
	}
}

// Reads that a source does not count, or counts only long after, show in no counter, so they have to be known beforehand.
func TestWhereReadsMayNotBeCounted(t *testing.T) {
	b := newScansBench(t)
	other, err := pgx.ConnectConfig(t.Context(), b.conn.Config().Copy())
	require.NoError(t, err)
	t.Cleanup(func() { _ = other.Close(context.Background()) })
	role := fmt.Sprintf("uncounted_%d", time.Now().UnixNano())
	b.exec("CREATE ROLE " + role)
	b.exec("GRANT USAGE ON SCHEMA public TO " + role)
	t.Cleanup(func() {
		_, err := b.conn.Exec(context.Background(), "RESET ROLE; DROP OWNED BY "+role+"; DROP ROLE "+role)
		assert.NoError(t, err)
	})
	says := func(statement string) any {
		rows, err := b.read(statement)
		require.NoError(t, err)
		return rows[0][0]
	}
	// Of a session older than a second, by itself and as before PostgreSQL 15
	soon := strings.ReplaceAll(readsElsewhere, "'1 day'", "'1 second'")
	before15 := strings.Replace(soon, "150000", "9990000", 1)
	require.Equal(t, false, says(readsElsewhere))

	_, err = other.Exec(t.Context(), "SELECT 1")
	require.NoError(t, err)
	assert.Equal(t, false, says(before15), "it did something just now")
	time.Sleep(1200 * time.Millisecond)
	assert.Equal(t, true, says(before15), "it is idle and may keep its counts back")
	assert.Equal(t, false, says(soon), "it no longer does from PostgreSQL 15 on")
	b.exec("SET ROLE " + role)
	assert.Equal(t, true, says(before15), "a plain login does not see since when it is idle")
	b.exec("RESET ROLE")
	_, err = other.Exec(t.Context(), "BEGIN")
	require.NoError(t, err)
	time.Sleep(1200 * time.Millisecond)
	assert.Equal(t, true, says(soon), "it is in a transaction")
	assert.Equal(t, false, says(readsElsewhere), "that has not been open for a day")

	b.exec("ALTER ROLE " + role + " SET track_counts = off")
	assert.Equal(t, true, says(readsElsewhere), "nobody counts what that role reads")
	b.exec("ALTER ROLE " + role + " RESET track_counts")
	assert.Equal(t, false, says(readsElsewhere))
}

func TestEachDatabaseCountsForItself(t *testing.T) {
	f := scannedSource(t, "postgresql")
	f.repo.databases = []string{"billing", "shop"}
	const billed = "mrn://asset/table/postgresql/billing.sales.orders"
	f.repo.tables = append(f.repo.tables, SourceTable{AssetID: "asset-2", MRN: billed, Name: "orders", Type: "Table"})
	f.repo.tableMeta[ordersMRN]["database"] = "shop"
	f.repo.tableMeta[billed] = map[string]any{"database": "billing", "schema": "sales", "table_name": "orders"}
	got, err := f.svc.(Scans).TableScans(context.Background(), "warehouse") //nolint:forcetypeassert // the test is of this
	require.NoError(t, err)
	assert.Len(t, got, 2, "two tables of one name are told apart by their database")
	assert.Equal(t, "shop", f.runner.ranWith["query_database"])
	assert.Len(t, f.repo.queries, 4)
}
