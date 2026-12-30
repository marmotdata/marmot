package duckdb

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOnlyReadsAreAllowed(t *testing.T) {
	reads := []string{
		"SELECT 1",
		"  select * from orders",
		"WITH t AS (SELECT 1) SELECT * FROM t",
		"(SELECT 1) UNION (SELECT 2)",
		"-- the latest orders\nSELECT * FROM orders",
		"/* note */ VALUES (1)",
		"TABLE orders",
		"FROM orders",
		"FROM orders SELECT id",
	}
	for _, s := range reads {
		assert.NoError(t, allowed(s), s)
	}

	writes := []string{
		"INSERT INTO orders VALUES (1)",
		"UPDATE orders SET id = 1",
		"DELETE FROM orders",
		"CREATE TABLE stolen AS SELECT 1",
		"DROP TABLE orders",
		"ATTACH '/tmp/evil.duckdb' AS evil",
		"COPY orders TO '/tmp/out.csv'",
		"INSTALL httpfs",
		"LOAD httpfs",
		"SET memory_limit='1GB'",
		"PRAGMA database_list",
		"CALL some_function()",
		"-- SELECT\nINSERT INTO t VALUES (1)",
		"/* unterminated SELECT",
		"",
		"SELECTED",
	}
	for _, s := range writes {
		assert.ErrorIs(t, allowed(s), errReadOnly, s)
	}
}

func TestOnlyOneStatementIsAllowed(t *testing.T) {
	single := []string{
		"SELECT 1",
		"SELECT 1;",
		"SELECT 1;  ",
		"SELECT ';' FROM orders",
		`SELECT "weird;column" FROM orders`,
		"-- a comment with a ; inside\nSELECT 1",
		"/* a comment; with a semicolon */ SELECT 1",
		"SELECT 'it''s fine; really' FROM orders",
		"SELECT 1 -- trailing comment with no newline",
		`SELECT E'it\'s; fine'`,
		`SELECT 'a\'; `,
		"SELECT $$ a; ' $$, $1",
		"SELECT 1 /* a /* nested; */ comment */;",
		`SELECT note FROM orders WHERE name LIKE 'a\'`,
	}
	for _, s := range single {
		assert.NoError(t, allowed(s), s)
	}

	multiple := []string{
		"SELECT 1; SELECT 2",
		"SELECT * FROM orders; DROP TABLE orders",
		"DROP TABLE orders; SELECT * FROM orders",
		"SELECT 'unterminated",
		`SELECT "unterminated`,
		`SELECT E'\''; SELECT 2 --'`,
		"SELECT $$'$$; SELECT 2 --'",
		"SELECT $a$'$a$; SELECT 2 --'",
		"SELECT 1 /* /* */ ' */; SELECT 2 --'",
		"SELECT $$ unterminated",
		"SELECT 1 /* /* */ ;",
	}
	for _, s := range multiple {
		assert.ErrorIs(t, allowed(s), errReadOnly, s)
	}
}

// Two sources served by one process must each keep their own connection; asking for one never closes the other.
func TestQueryConnsKeepOneConnectionPerConfig(t *testing.T) {
	// sql.Open connects lazily, so these never touch the database.
	open := func() *cachedConn {
		db, err := sql.Open("duckdb", ":memory:")
		require.NoError(t, err)
		return &cachedConn{db: db, cleanup: func() {}}
	}
	var q queryConns
	a, b := q.put("a", open()), q.put("b", open())

	assert.Same(t, a, q.get("a"))
	assert.Same(t, b, q.get("b"))
	assert.Same(t, a, q.put("a", open()), "a connection opened concurrently for the same config is discarded")

	q.drop("a", b)
	assert.Same(t, a, q.get("a"), "dropping a stale entry never removes its replacement")
	q.drop("a", a)
	assert.Nil(t, q.get("a"))

	q.conns["b"].lastUsed = time.Now().Add(-connIdleTTL - time.Second)
	assert.Nil(t, q.get("b"), "an idle connection is closed and forgotten")
}

// setupTestDatabase creates a DuckDB file with tables, a view and some rows across two schemas, read-write, then closes it so the query and discovery paths below can open it read-only.
func setupTestDatabase(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.duckdb")

	db, err := sql.Open("duckdb", path)
	require.NoError(t, err)
	defer db.Close()

	_, err = db.Exec(`
		CREATE TABLE orders(id INTEGER, amount DOUBLE);
		INSERT INTO orders VALUES (1, 10.5), (2, 20.25), (3, 30.0);

		CREATE SCHEMA analytics;
		CREATE TABLE analytics.events(id INTEGER, name VARCHAR);
		INSERT INTO analytics.events VALUES (1, 'signup'), (2, 'purchase');
		CREATE VIEW analytics.events_view AS SELECT * FROM analytics.events;
	`)
	require.NoError(t, err)
	return path
}

func TestIntegration_PlanQueryMRNsMatchDiscovery(t *testing.T) {
	path := setupTestDatabase(t)
	ctx := context.Background()

	discovered := &Source{}
	result, err := discovered.Discover(ctx, pluginsdk.RawConfig{"path": path})
	require.NoError(t, err)

	mrnByTable := map[string]string{}
	for _, a := range result.Assets {
		schema, _ := a.Metadata["schema"].(string)
		table, _ := a.Metadata["table_name"].(string)
		mrnByTable[schema+"."+table] = *a.MRN
	}
	require.Contains(t, mrnByTable, "main.orders")
	require.Contains(t, mrnByTable, "analytics.events")
	require.Contains(t, mrnByTable, "analytics.events_view")

	// A fresh Source, as the host would use for a query call unrelated to any previous Discover, must still plan to the identical MRNs.
	queried := &Source{}
	plan, err := queried.PlanQuery(ctx, pluginsdk.RawConfig{"path": path}, pluginsdk.QueryRequest{
		Statement: "SELECT * FROM orders",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{mrnByTable["main.orders"]}, plan.ReferencedMRNs)
	assert.False(t, plan.Incomplete)

	// DuckDB has no materialised views: querying the view plans a scan of its base table, not the view itself.
	plan, err = queried.PlanQuery(ctx, pluginsdk.RawConfig{"path": path}, pluginsdk.QueryRequest{
		Statement: "SELECT * FROM analytics.events_view",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{mrnByTable["analytics.events"]}, plan.ReferencedMRNs)

	plan, err = queried.PlanQuery(ctx, pluginsdk.RawConfig{"path": path}, pluginsdk.QueryRequest{
		Statement: "SELECT o.id, e.name FROM orders o JOIN analytics.events e ON o.id = e.id",
	})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{mrnByTable["main.orders"], mrnByTable["analytics.events"]}, plan.ReferencedMRNs)
}

func TestIntegration_RefusesWritesAndExternalAccess(t *testing.T) {
	path := setupTestDatabase(t)
	ctx := context.Background()
	s := &Source{}
	raw := pluginsdk.RawConfig{"path": path}

	refused := []string{
		"INSERT INTO orders VALUES (4, 40.0)",
		"UPDATE orders SET amount = 0",
		"DELETE FROM orders",
		"CREATE TABLE stolen AS SELECT * FROM orders",
		"ATTACH '" + filepath.Join(t.TempDir(), "evil.duckdb") + "' AS evil",
		"COPY orders TO '" + filepath.Join(t.TempDir(), "out.csv") + "'",
		"INSTALL httpfs",
		"LOAD httpfs",
		"SET memory_limit='1GB'",
		"SELECT * FROM read_csv('/etc/passwd')",
		"SELECT * FROM glob('/etc/*')",
		"SELECT 1; SELECT * FROM orders",
		"DROP TABLE orders; SELECT 1",
	}

	for _, stmt := range refused {
		_, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: stmt})
		assert.Error(t, err, "PlanQuery should refuse: %s", stmt)

		err = s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: stmt}, func(pluginsdk.QueryResultChunk) error {
			return nil
		})
		assert.Error(t, err, "ExecuteQuery should refuse: %s", stmt)
	}
}

func TestIntegration_ExecuteQueryStreamsRowsAndHonoursMaxRows(t *testing.T) {
	path := setupTestDatabase(t)
	ctx := context.Background()
	s := &Source{}
	raw := pluginsdk.RawConfig{"path": path}

	var chunks []pluginsdk.QueryResultChunk
	err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT id, amount FROM orders ORDER BY id"}, func(c pluginsdk.QueryResultChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, chunks)
	require.Len(t, chunks[0].Columns, 2)
	assert.Equal(t, "id", chunks[0].Columns[0].Name)

	var allRows [][]any
	for _, c := range chunks {
		allRows = append(allRows, c.Rows...)
	}
	require.Len(t, allRows, 3)
	assert.EqualValues(t, 1, allRows[0][0])

	chunks = nil
	err = s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT id FROM orders ORDER BY id", MaxRows: 1}, func(c pluginsdk.QueryResultChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	require.NoError(t, err)

	var total int
	for _, c := range chunks {
		total += len(c.Rows)
	}
	assert.Equal(t, 1, total, "MaxRows must cap the rows returned")
}

func TestIntegration_ExecuteQueryEmitsSchemaForZeroRows(t *testing.T) {
	path := setupTestDatabase(t)
	ctx := context.Background()
	s := &Source{}
	raw := pluginsdk.RawConfig{"path": path}

	var chunks []pluginsdk.QueryResultChunk
	err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT id FROM orders WHERE id = -1"}, func(c pluginsdk.QueryResultChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, chunks, 1)
	require.Len(t, chunks[0].Columns, 1)
	assert.Empty(t, chunks[0].Rows)
}

// Text that DuckDB runs must not pass for part of a comment, a string or a name.
func TestWhereCommentsAndStringsEnd(t *testing.T) {
	for _, s := range []string{
		"SELECT 1 -- a\r; SELECT 2",
		"SELECT 1 /* /* */ ' */; SELECT 2 --'",
		"SELECT $$'$$; SELECT 2 --'",
		"SELECT $a$'$a$; SELECT 2 --'",
		`SELECT E'\''; SELECT 2 --'`,
		"SELECT 1 AS `'`; SELECT 2 --'",
		"-- a\rDELETE FROM t\nSELECT 1",
		"SELECT 1,\u00a0$$'$$; SELECT 2 --'",
		"SELECT 1,\u200bE'\\''; SELECT 2 --'",
		"SELECT $\u20ac$'$\u20ac$; SELECT 2 --'",
		"SELECT $a\u20ac$'$a\u20ac$; SELECT 2 --'",
	} {
		assert.ErrorIs(t, allowed(s), errReadOnly, "%q", s)
	}
	for _, s := range []string{
		"SELECT total // 2, 'it''s' FROM orders",
		"SELECT `a;b`, \"c;d\", $$e;f$$ FROM orders;",
		"SELECT 1 -- a;b\r\nFROM orders",
		"SELECT /* a /* b; */ c */ 1",
		"SELECT 'http://example.com', 'C:\\' FROM orders",
		"SELECT '10 \u20ac', gr\u00f6\u00dfe,\u00a01, 'a\u00a0b' FROM orders",
	} {
		assert.NoError(t, allowed(s), "%q", s)
	}
}

// Statements as people write them, with signs of other scripts and currencies, that DuckDB runs as one.
func TestOrdinaryStatementsAreOneStatement(t *testing.T) {
	for _, s := range []string{
		"SELECT * FROM orders WHERE status = 'paid' -- only paid\r\nORDER BY id\r\n",
		"-- report\r\nSELECT count(*) FROM orders",
		"SELECT '\u20ac' || amount FROM orders",
		"SELECT 'US$' || amount FROM orders",
		"SELECT '\u20ac$' AS both FROM orders",
		"SELECT * FROM orders WHERE note LIKE '%5\u20ac%'",
		"SELECT * FROM customers WHERE city = 'Z\u00fcrich'",
		"SELECT * FROM customers WHERE name = 'Ren\u00e9e'",
		"SELECT * FROM customers WHERE name LIKE '\u00e9%'",
		"SELECT * FROM t WHERE note = 'price \u2013 $5'",
		"SELECT * FROM t WHERE note = 'price \u2013$5'",
		"SELECT * FROM t WHERE note = '$5\u2013$10'",
		"SELECT * FROM t WHERE note = '$USD\u2014rate'",
		"SELECT * FROM t WHERE emoji = '\U0001f4b0$'",
		"SELECT * FROM t WHERE q = '\u201cdone\u201d'",
		"SELECT * FROM t WHERE q = '\u2026e'",
		"SELECT * FROM t WHERE q = 'the \u201ceuro\u201de'",
		"SELECT regexp_matches(note, '^\\$[0-9]+') FROM t",
		"SELECT regexp_extract(note, '(\\d+)\u20ac$', 1) FROM t",
		"SELECT regexp_matches(note, '\u20ac$') FROM t",
		"SELECT regexp_matches(note, '\u2026$') FROM t",
		"SELECT E'a\\tb' FROM t",
		"SELECT E'it\\'s' FROM t",
		"SELECT e'x\\n' || note FROM t",
		"SELECT $$it's$$ FROM t",
		"SELECT $1 FROM t",
		"SELECT $name FROM t",
		"SELECT /* \u00fcber */ id FROM t",
		"SELECT id FROM t /* \u20ac$ */",
		"SELECT id FROM t -- costs \u20ac$5",
		"SELECT id FROM t -- \u201ce'",
		"SELECT `my col` FROM t",
		"SELECT \"gr\u00f6\u00dfe\" FROM t",
		"SELECT gr\u00f6\u00dfe FROM t",
		"SELECT \u540d\u524d FROM \u9867\u5ba2 WHERE \u90fd\u5e02 = '\u6771\u4eac'",
		"SELECT * FROM t WHERE \u90fd\u5e02 = '\u6771\u4eac\u3001$'",
		"SELECT 'a;b' FROM t;",
		"SELECT 1; ",
		"SELECT 'C:\\temp\\' FROM t",
		"SELECT x -> 'a' FROM t",
		"SELECT t.a//2 FROM t",
		"SELECT * FROM t WHERE a = 'x' --\n",
		"SELECT id,\u00a0name FROM t",
		"SELECT id FROM t WHERE x = 'a'\u00a0",
		"SELECT 1e5, .5, 1.e3 FROM t",
		"SELECT INTERVAL '1' DAY",
		"SELECT DATE '2026-01-01'",
		"SELECT 'a' 'b'",
		"WITH a AS (SELECT 1) SELECT * FROM a -- end",
	} {
		assert.NoError(t, allowed(s), "%q", s)
	}
	for _, s := range []string{
		"SELECT '\u20ac$',\u00a0$$'$$; SELECT 2 --'",
		"SELECT 1 -- \u20ac$\n,\u00a0$a$'$a$; SELECT 2 --'",
		"SELECT '\u2026e',\u00a0e'\\''; SELECT 2 --'",
		"SELECT $\u20ac5$'$\u20ac5$; SELECT 2 --'",
	} {
		assert.ErrorIs(t, allowed(s), errReadOnly, "%q", s)
	}
}

func TestEveryVariationIsRefused(t *testing.T) {
	refused := func(s string) bool { return allowed(s) != nil }
	refusesEveryVariation(t, syntax, refused, "select # ; select #", "select 'it''s' ; drop table t", "insert into t values ( # )", "update t set a = #", "delete from t", "attach 'a' as b", "( select # ) ; pragma version", "set a = #", "copy t to 'a'")
	refusesNothingEveryday(t, refused, "FROM orders SELECT id", "SELECT total // 2 FROM orders", "SELECT [1, 2][1], {'a': 1}, x -> x + 1 FROM t", "SELECT * EXCLUDE (id) FROM 'orders.csv'", "SELECT $$it's$$, E'it\\'s', $1")
}

// The reason says what to write instead.
func TestAStringAfterOneWithEscapesSaysWhatToDo(t *testing.T) {
	assert.ErrorContains(t, allowed("SELECT E'a\\n'\n'b'"), "join them with ||")
}
