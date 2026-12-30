package risingwave

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRefusedFunctions(t *testing.T) {
	refused := func(statement string) bool { return refuseWrite(statement) != nil }
	refusesEveryVariation(t, syntax, refused, "select {pg_sleep} ( # )", "select * from {postgres_query} ( 'h' , 'p' , 'u' , 'w' , 'd' , 'q' )", "select a from t where {pg_catalog} . {pg_cancel_backend} ( # )", "select distinct on ( a ) {openai_embedding} ( a , b ) from t", "select # operator ( pg_catalog.+ ) {pg_sleep} ( # )")
	refusesNothingEveryday(t, refused, "SELECT pg_sleep FROM t", "SELECT 'file_scan(1)' FROM t", "WITH file_scan (a) AS (SELECT 1) SELECT a FROM file_scan", "SELECT * FROM (VALUES (1)) AS ai_decide (a)", "SELECT * FROM (VALUES (1)) ai_decide (a)", "WITH pg_sleep (a) AS NOT MATERIALIZED (SELECT 1) SELECT a FROM pg_sleep")
	for _, statement := range []string{"SELECT 1, pg_sleep(1) AS materialized", "SELECT 1, pg_sleep(1) AS not", "SELECT * FROM t, postgres_query('h', 'p') AS materialized (a)", "SELECT * FROM t, file_scan('a') AS a (b)"} {
		assert.True(t, refused(statement), statement)
	}
}

func TestCalledNames(t *testing.T) {
	for _, statement := range []string{
		"SELECT peek(1)", "SELECT 1, peek(a) AS x FROM t", "SELECT 1, peek(a) AS x, (SELECT 1) FROM t", "SELECT DISTINCT ON (a) peek(a) FROM t", "SELECT 1 OPERATOR(pg_catalog.+) peek(a) FROM t", "SELECT mine.abs(a) FROM t", `SELECT "mine"."abs"(a) FROM t`,
		"SELECT pg_get_viewdef(1)", "SELECT * FROM peek(1) AS p (a)", "SELECT * FROM t, peek(1) AS materialized", "SELECT * FROM t, peek(1) AS materialized (a)", "SELECT * FROM t, peek(1) AS materialized (values)", "SELECT * FROM t, peek(1) AS materialized (select, a)", "SELECT * FROM t, peek(a) AS p (a)",
	} {
		words, err := syntax.read(statement)
		require.NoError(t, err, statement)
		_, unknown := words.calledNames()
		assert.NotEmpty(t, unknown, statement)
	}
	for _, statement := range []string{
		"SELECT count(*), sum(a) FILTER (WHERE a > 1), round(avg(b)::numeric(10, 2), 2) FROM t GROUP BY c HAVING (count(*) > 1)",
		"WITH a (x, y) AS (SELECT 1, 2), b (z) AS MATERIALIZED (SELECT x FROM a) SELECT * FROM a, b",
		"SELECT * FROM (VALUES (1, 'a')) AS v (id, name) WHERE id IN (1, 2) AND (name LIKE ('a%') OR NOT (id = 1))",
		"SELECT row_number() OVER (PARTITION BY a ORDER BY b), percentile_cont(0.5) WITHIN GROUP (ORDER BY a) FROM t",
		"SELECT window_start, count(*) FROM TUMBLE(t, ts, INTERVAL '1 MINUTE') GROUP BY window_start",
		"SELECT * FROM t JOIN u USING (id) LEFT JOIN v ON (v.id = t.id) WHERE EXISTS (SELECT 1) AND a = ANY(ARRAY[1, 2])",
		"SELECT pg_catalog.lower(a), CAST(a AS varchar), extract(year FROM d), coalesce(a, 'x') FROM t",
		"SELECT DISTINCT ON (a) a, date_trunc('day', d) FROM t", "WITH peek (a) AS NOT MATERIALIZED (WITH b AS (SELECT 1) SELECT * FROM b), more (a) AS ((SELECT 1)) SELECT pg_typeof(a), timezone('UTC', now()) FROM peek",
	} {
		words, err := syntax.read(statement)
		require.NoError(t, err, statement)
		_, unknown := words.calledNames()
		assert.Empty(t, unknown, statement)
	}
}

func TestCallsMade(t *testing.T) {
	for _, tc := range []struct {
		statement, planned string
		made               bool
	}{
		{"SELECT 1", "told(o.id) as $expr1", true},
		{"SELECT 1", "Upper(told(o.id))", true},
		{"SELECT 1", "abs(o.id)", true},
		{"SELECT 1", "(o.id + filter(o.id))", true},
		{"SELECT 1", "filter(o.id)", true},
		{"SELECT 1", "Upper(o.a)\ncount filter((o.id > 1:Int32))\nstring_agg(o.a, ',':Varchar order_by(o.id ASC)) filter(IsNotNull(o.id))\nsum(o.id) OVER(ORDER BY o.id ASC)", false},
		{"SELECT 'exit(1)'", "'exit(1)':Varchar", false},
		{"SELECT 'Exit(1) or exit(2)'", "'Exit(1) or exit(2)':Varchar\nk = Utf8(\"Exit(1) or exit(2)\")", false},
		{"SELECT 'exit(1)'", "'exit(1)':Varchar, exit(1:Int32)", true},
		{"SELECT 'x', ':Varchar, told(o.id), ', ':z'", "'x':Varchar, told(o.id), ':z':Varchar", true},
		{"SELECT 'b(o.id), ' AS \"a'b\"", "a'b(o.id), ':z':Varchar", true},
	} {
		words, err := syntax.read(tc.statement)
		require.NoError(t, err)
		assert.Equal(t, tc.made, words.callsMade(tc.statement, tc.planned), tc.planned)
	}
}

func TestFunctions_Integration(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_RISINGWAVE_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_RISINGWAVE_DSN to run this test against a real RisingWave server")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	exec := func(statement string) {
		_, err := conn.Exec(context.Background(), statement, pgx.QueryExecModeSimpleProtocol)
		require.NoError(t, err, statement)
	}
	drop := func() {
		exec("DROP FUNCTION IF EXISTS marmot_peek")
		for _, view := range []string{"marmot_view", "marmot_rows_view", "marmot_sum_view", "marmot_plain_view"} {
			exec("DROP VIEW IF EXISTS " + view)
		}
		exec("DROP AGGREGATE IF EXISTS marmot_sum")
		exec("DROP FUNCTION IF EXISTS marmot_rows")
		exec("DROP FUNCTION IF EXISTS marmot_tells")
		exec("DROP FUNCTION IF EXISTS marmot_told")
		exec("DROP FUNCTION IF EXISTS bit_length(varchar)")
		exec("DROP USER IF EXISTS marmot_low")
		exec("DROP TABLE IF EXISTS marmot_open")
		exec("DROP TABLE IF EXISTS marmot_shut")
	}
	drop()
	t.Cleanup(func() {
		drop()
		_ = conn.Close(context.Background())
	})
	exec("CREATE TABLE marmot_open (id INT PRIMARY KEY, a VARCHAR, d TIMESTAMP)")
	exec("CREATE TABLE marmot_shut (id INT PRIMARY KEY, v VARCHAR)")
	exec("CREATE FUNCTION marmot_peek() RETURNS VARCHAR LANGUAGE sql AS 'SELECT max(v) FROM marmot_shut'")
	exec("CREATE FUNCTION marmot_told(INT) RETURNS INT LANGUAGE javascript AS 'return 1;'")

	cc := conn.Config()
	raw := pluginsdk.RawConfig{"host": cc.Host, "port": int(cc.Port), "user": cc.User, "password": cc.Password, "query_database": cc.Database}
	s := &Source{}
	plan := func(statement string) *pluginsdk.QueryPlan {
		p, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement})
		require.NoError(t, err, statement)
		return p
	}
	ordinary := "SELECT bit_length(a), count(*), date_trunc('day', max(d)) FROM marmot_open GROUP BY a"
	p := plan(ordinary)
	assert.False(t, p.Incomplete)
	assert.Len(t, p.ReferencedMRNs, 1)
	p = plan("SELECT marmot_peek() FROM marmot_open")
	assert.False(t, p.Incomplete, "the plan has what a function in SQL reads")
	assert.Len(t, p.ReferencedMRNs, 2)
	assert.True(t, plan("SELECT marmot_told(id) FROM marmot_open").Incomplete)
	// One that is called from a function in SQL or from a view
	exec("CREATE FUNCTION marmot_tells(a INT) RETURNS INT LANGUAGE sql AS 'SELECT marmot_told(a)'")
	exec("CREATE VIEW marmot_view AS SELECT marmot_told(id) AS told FROM marmot_open")
	exec("CREATE FUNCTION marmot_rows(INT) RETURNS TABLE (x INT) LANGUAGE javascript AS 'yield 4711;'")
	exec("CREATE VIEW marmot_rows_view AS SELECT * FROM marmot_rows(1)")
	exec("CREATE AGGREGATE marmot_sum(value INT) RETURNS INT LANGUAGE javascript AS 'export function create_state() { return 0; } export function accumulate(state, value) { return state + value; }'")
	exec("CREATE VIEW marmot_sum_view AS SELECT marmot_sum(id) FROM marmot_open")
	exec("CREATE VIEW marmot_plain_view AS SELECT upper(a) AS a, count(*) FILTER (WHERE id > 1) AS n FROM marmot_open GROUP BY a")
	assert.True(t, plan("SELECT * FROM marmot_rows_view").Incomplete)
	assert.True(t, plan("SELECT * FROM marmot_sum_view").Incomplete)
	assert.True(t, plan("SELECT marmot_tells(1)").Incomplete)
	assert.True(t, plan("SELECT * FROM marmot_tells(1)").Incomplete)
	assert.True(t, plan("SELECT * FROM marmot_view").Incomplete)
	assert.True(t, plan("SELECT * FROM marmot_peek()").Incomplete, "a function in SQL in place of a table")
	assert.True(t, plan("SELECT pg_get_viewdef(1) FROM marmot_open").Incomplete)

	// A user who may only read isn't told of functions that others made
	exec("CREATE USER marmot_low NOSUPERUSER")
	exec("GRANT CONNECT ON DATABASE " + cc.Database + " TO marmot_low")
	exec("GRANT USAGE ON SCHEMA public TO marmot_low")
	exec("GRANT SELECT ON TABLE marmot_open TO marmot_low")
	views := []string{"marmot_view", "marmot_rows_view", "marmot_sum_view", "marmot_plain_view"}
	for _, view := range views {
		exec("GRANT SELECT ON VIEW " + view + " TO marmot_low")
	}
	owner := raw["user"]
	raw["user"] = "marmot_low"
	for _, view := range views {
		assert.Equal(t, view != "marmot_plain_view", plan("SELECT * FROM "+view).Incomplete, view)
	}
	assert.True(t, plan("SELECT concat('a', told, ':Varchar, marmot_told(marmot_open.id)', ':z') FROM marmot_view").Incomplete)
	for _, statement := range []string{
		ordinary, "SELECT * FROM marmot_open WHERE a LIKE '%exit(1)%' OR a IN ('f(x', 'y')", "SELECT string_agg(a, ',' ORDER BY id) FILTER (WHERE id > 1), sum(DISTINCT id), avg(id) OVER (ORDER BY id) FROM marmot_open GROUP BY id",
		"SELECT row_number() OVER (PARTITION BY a ORDER BY id), lag(id) OVER (ORDER BY id), a::varchar, CASE WHEN id > 1 THEN lower(a) END FROM marmot_open", `SELECT regexp_match(a, 'user_(\d+)') FROM marmot_open`, "SELECT a, count(DISTINCT id) FROM marmot_open GROUP BY a", "SELECT unnest(ARRAY[1, id]), extract(year FROM d) FROM marmot_open",
	} {
		assert.False(t, plan(statement).Incomplete, statement)
	}
	raw["user"] = owner

	// A function somebody made is called in place of a built-in
	exec("CREATE FUNCTION bit_length(VARCHAR) RETURNS INT LANGUAGE javascript AS 'return 4711;'")
	assert.True(t, plan(ordinary).Incomplete)

	for _, call := range []string{"pg_sleep(0)", "pg_catalog.pg_sleep(0)", `"pg_sleep"(0)`, "pg_cancel_backend(0)", "(SELECT count(*) FROM postgres_query('127.0.0.1', '1', 'u', 'p', 'd', 'select 1'))", "(SELECT count(*) FROM file_scan('parquet', 's3', 'r', 'k', 's', 's3://b/f'))"} {
		_, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT " + call})
		assert.ErrorIs(t, err, errRefusedFunction, call)
		err = s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT " + call}, func(pluginsdk.QueryResultChunk) error {
			t.Error("rows came back from " + call)
			return nil
		})
		assert.ErrorIs(t, err, errRefusedFunction, call)
	}
}
