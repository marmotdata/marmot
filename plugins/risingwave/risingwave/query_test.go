package risingwave

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRefuseWrite(t *testing.T) {
	for _, stmt := range []string{
		"SELECT 1", "  -- note\n select * from t", "/* c */ (SELECT 1)", "WITH a AS (SELECT 1) SELECT * FROM a", "VALUES (1)", "TABLE t",
		"SELECT 'set_config(1)' FROM t", "SELECT 1 -- set_config(\n",
	} {
		assert.NoError(t, refuseWrite(stmt), stmt)
	}
	for _, stmt := range []string{
		"DELETE FROM t", "INSERT INTO t VALUES (1)", "CREATE TABLE x (a int)", "ALTER SOURCE s SET SOURCE_RATE_LIMIT TO 0",
		"CANCEL JOBS 1", "FLUSH", "-- only a comment", "/* unterminated", "EXPLAIN SELECT 1",
		"SELECT set_config('a', 'b', false)", "SELECT pg_catalog.SET_CONFIG ('a', 'b', false)", "SELECT 'unterminated",
	} {
		assert.ErrorIs(t, refuseWrite(stmt), errReadOnly, stmt)
	}
}

// The plan shapes are RisingWave 3.1's EXPLAIN (FORMAT JSON) output.
func TestParsePlanCollectsRelations(t *testing.T) {
	s, err := parsePlan([]byte(`{"name": "BatchExchange", "fields": {"dist": "Single"}, "children": [
		{"name": "BatchLookupJoin", "fields": {"lookup table": "order_totals", "type": "Inner"}, "children": [
			{"name": "BatchExchange", "fields": {}, "children": [
				{"name": "BatchScan", "fields": {"columns": ["id", "name"], "table": "customers"}, "children": []}]}]},
		{"name": "BatchKafkaScan", "fields": {"source": "events"}, "children": []},
		{"name": "BatchScan", "fields": {"table": "customers"}, "children": []}]}`))
	require.NoError(t, err)
	assert.Equal(t, []string{"order_totals", "customers", "events"}, s.names)
	assert.False(t, s.opaque)
}

func TestParsePlanMarksUnnamedReadsOpaque(t *testing.T) {
	for _, plan := range []string{
		`{"name": "BatchSysScan", "fields": {"table": "rw_sinks"}, "children": []}`,
		`{"name": "BatchPostgresQuery", "fields": {}, "children": []}`,
		`{"name": "BatchFileScan", "fields": {}, "children": []}`,
	} {
		s, err := parsePlan([]byte(plan))
		require.NoError(t, err)
		assert.True(t, s.opaque, plan)
	}
	s, err := parsePlan([]byte(`{"name": "BatchProjectSet", "fields": {}, "children": [{"name": "BatchValues", "fields": {}, "children": []}]}`))
	require.NoError(t, err)
	assert.False(t, s.opaque, "generate_series reads no data")
	assert.Empty(t, s.names)
}

func TestParsePlanRefusesWrites(t *testing.T) {
	_, err := parsePlan([]byte(`{"name": "BatchExchange", "fields": {}, "children": [{"name": "BatchDelete", "fields": {"table": "t"}, "children": []}]}`))
	assert.ErrorIs(t, err, errReadOnly)
}

func TestParseConfigDefaults(t *testing.T) {
	c, err := parseConfig(pluginsdk.RawConfig{"host": "rw", "user": "root"})
	require.NoError(t, err)
	assert.Equal(t, 4566, c.Port)
	assert.Equal(t, "dev", c.Database)
	assert.Equal(t, "dev", c.QueryDatabase)
	assert.Equal(t, "disable", c.SSLMode)
	assert.True(t, c.IncludeColumns)
	assert.True(t, c.IncludeFunctions)

	c, err = parseConfig(pluginsdk.RawConfig{"host": "rw", "user": "root", "include_columns": false, "include_functions": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeColumns, "an explicit false is kept")
	assert.False(t, c.IncludeFunctions)

	_, err = parseConfig(pluginsdk.RawConfig{"user": "root"})
	assert.Error(t, err, "host is required")
}

func TestParseConfigChecksToolEntries(t *testing.T) {
	_, err := parseConfig(pluginsdk.RawConfig{"host": "rw", "user": "root", "tools": map[string]any{"sources": []any{"shop.clicks"}}})
	assert.ErrorContains(t, err, "database.schema.source")
	_, err = parseConfig(pluginsdk.RawConfig{"host": "rw", "user": "root", "tools": map[string]any{"job_schemas": []any{"dev"}}})
	assert.ErrorContains(t, err, "database.schema")
	_, err = parseConfig(pluginsdk.RawConfig{"host": "rw", "user": "root", "tools": map[string]any{"sources": []any{"dev.shop.clicks"}, "job_schemas": []any{"dev.shop"}}})
	assert.NoError(t, err)
}

// The statement's result never ends, so a call that reads on after it has its rows runs into the deadline.
func TestExecuteQueryStopsTheStatement(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_RISINGWAVE_DSN")
	if dsn == "" {
		t.Skip("this test does not run in CI, which has no RisingWave server for it; set MARMOT_TEST_RISINGWAVE_DSN, such as postgres://root@localhost:4566/dev?sslmode=disable, to run it")
	}
	conn, err := pgx.Connect(context.Background(), dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	cc := conn.Config()
	raw := pluginsdk.RawConfig{"host": cc.Host, "port": int(cc.Port), "user": cc.User, "password": cc.Password, "query_database": cc.Database}
	const endless = `SELECT generate_series(1, 1000000000000) AS marmot_test_limit, repeat('x', 100) AS padding`
	s := &Source{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// More calls than the pool has connections, so one that is never given back would block the last ones.
	for range 8 {
		var rows int
		err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: endless, MaxRows: 1001}, func(chunk pluginsdk.QueryResultChunk) error {
			rows += len(chunk.Rows)
			return nil
		})
		require.NoError(t, err)
		require.Equal(t, 1001, rows)
	}

	gone := errors.New("the reader went away")
	err = s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: endless}, func(pluginsdk.QueryResultChunk) error { return gone })
	require.ErrorIs(t, err, gone)

	callCtx, stop := context.WithCancel(ctx)
	defer stop()
	err = s.ExecuteQuery(callCtx, raw, pluginsdk.QueryRequest{Statement: endless}, func(pluginsdk.QueryResultChunk) error {
		stop()
		return nil
	})
	require.ErrorIs(t, err, context.Canceled, "a caller's own cancel is still an error")

	require.Eventually(t, func() bool {
		rows, err := conn.Query(ctx, `SHOW PROCESSLIST`, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			return false
		}
		defer rows.Close()
		for rows.Next() {
			if strings.Contains(string(rows.RawValues()[6]), "marmot_test_limit") {
				return false
			}
		}
		return rows.Err() == nil
	}, 5*time.Second, 50*time.Millisecond, "nothing is left running at the source")
}

func TestCallsSessionFunctionReadsQuotesAsTheServerDoes(t *testing.T) {
	const call = `, set_config('a.b', 'c', false)`
	for _, s := range []string{
		`SELECT E'\''` + call, `SELECT 1 AS "it's"` + call + ` AS "b's"`, `SELECT $$'$$` + call + `, '1'`,
		`SELECT 1 /* /* */ ' */` + call + `, '1'`, "SELECT 1 --'\r" + call + "\n",
		"SELECT--\nset_config('a.b', 'c', false)", "SELECT set_config -- a\n('a.b', 'c', false)", `SELECT set_config /* a */ ('a.b', 'c', false)`, `SELECT "set_config"('a.b', 'c', false)`, `SELECT "pg_catalog" . "set_config" ('a.b', 'c', false)`,
	} {
		assert.True(t, callsSessionFunction(s), s)
	}
	for _, s := range []string{
		`SELECT E'set_config(\'a\')', 'a\' FROM t`, `SELECT "it's" FROM t WHERE name = 'set_config('`, "SELECT 1 -- set_config(\r\nFROM t", "SELECT 1 -- it's",
		`SELECT "set_config", "a.set_config("(1) FROM t WHERE x IN (1) AND "it's" . b = 2`,
	} {
		assert.False(t, callsSessionFunction(s), s)
	}
}

func TestRefuseWriteHoweverItIsWritten(t *testing.T) {
	refused := func(statement string) bool { return refuseWrite(statement) != nil }
	refusesEveryVariation(t, syntax, refused, "select {set_config} ( 'a' , 'b' , false )", "select e'it\\'s' , \"x'y\" , {pg_catalog} . {set_config} ( 'a' , # , false ) from t", "select $$'$$ , {set_config} ( 'a' , 'b' , false )", "insert into t values ( # )", "drop table t")
	refusesNothingEveryday(t, refused, `SELECT "it's", E'it\'s', $$it's$$, 'a\' FROM "set_config"`, "/* /* a */ b */ SELECT 1", "SELECT a::INT, window_start FROM TUMBLE(t, ts, INTERVAL '1 MINUTE')")
}
