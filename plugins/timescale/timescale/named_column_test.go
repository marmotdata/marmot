package timescale

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// planIn plans a statement in a new database that setup made.
func planIn(t *testing.T, setup, statement string) (*pluginsdk.QueryPlan, string, error) {
	t.Helper()
	dsn := os.Getenv("MARMOT_TEST_TIMESCALE_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_TIMESCALE_DSN to plan against a real TimescaleDB")
	}
	const database = "marmot_test_ts_column"
	ctx := context.Background()
	server, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	_, err = server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
	require.NoError(t, err)
	_, err = server.Exec(ctx, "CREATE DATABASE "+database)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
		_ = server.Close(ctx)
	})
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.Database = database
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, "CREATE TABLE open (id int, v text); CREATE TABLE shut (id int, v text);"+setup)
	require.NoError(t, err)
	raw := map[string]any{"host": cfg.Host, "port": int(cfg.Port), "user": cfg.User, "password": cfg.Password, "query_database": database, "ssl_mode": "disable"}
	plan, err := (&Source{}).PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement})
	return plan, assetMRN(&Config{}, "Table", database, "public", "shut"), err
}

// Each of these runs a function that reads the table shut, so the plan must name shut or say it is not complete.
func TestPlanIsNotCompleteForACallInAnotherForm(t *testing.T) {
	const (
		reads   = ` LANGUAGE plpgsql STABLE AS 'BEGIN RETURN (SELECT max(v) FROM shut); END';`
		both    = `SELECT v FROM open UNION ALL SELECT `
		leftOut = ` WHERE 'now'::timestamptz < '2001-01-01'`
	)
	for _, c := range []struct{ name, setup, statement string }{
		{"a vertical tab before the bracket", `CREATE FUNCTION peek(int) RETURNS text` + reads, both + "peek\v(id) FROM open" + leftOut},
		{"a vertical tab around the dot", `CREATE SCHEMA s; CREATE FUNCTION s.lower(int) RETURNS text` + reads, both + "s\v.\vlower(id) FROM open" + leftOut},
		{"a column that is a function of any number of rows", `CREATE FUNCTION peek(VARIADIC open[]) RETURNS text` + reads, both + "o.peek FROM open o" + leftOut},
		{"a column that is a function of any array", `CREATE FUNCTION peek(VARIADIC anyarray) RETURNS text` + reads, both + "o.peek FROM open o" + leftOut},
		{"a column that is a function of what a row is cast to", `CREATE CAST (open AS text) WITH INOUT AS IMPLICIT; CREATE FUNCTION peek(text) RETURNS text` + reads, both + "o.peek FROM open o" + leftOut},
		{"a type whose sorting calls its equality by another sign", `CREATE TYPE pair AS (n int);
			CREATE FUNCTION same(pair, pair) RETURNS boolean LANGUAGE plpgsql STABLE AS 'BEGIN RETURN EXISTS (SELECT 1 FROM shut); END';
			CREATE OPERATOR === (LEFTARG = pair, RIGHTARG = pair, FUNCTION = same, COMMUTATOR = ===, MERGES);
			CREATE OPERATOR <<< (LEFTARG = pair, RIGHTARG = pair, FUNCTION = same); CREATE OPERATOR >>> (LEFTARG = pair, RIGHTARG = pair, FUNCTION = same);
			CREATE OPERATOR CLASS pairs DEFAULT FOR TYPE pair USING btree AS OPERATOR 1 <<<, OPERATOR 3 ===, OPERATOR 5 >>>, FUNCTION 1 (pair, pair) btrecordcmp(record, record);
			CREATE TABLE held (x pair)`, `SELECT DISTINCT x FROM held`},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, shut, err := planIn(t, c.setup, c.statement)
			if err != nil {
				// PostgreSQL took a vertical tab for white space only later
				require.ErrorContains(t, err, "syntax error")
				t.Skip("this server does not read the statement")
			}
			if !got.Incomplete {
				assert.Contains(t, got.ReferencedMRNs, shut)
			}
		})
	}
}

// A comment after an escaped string is no other string, and a name of a type is no call.
func TestPlanIsCompleteAfterAnEscapedString(t *testing.T) {
	for statement, setup := range map[string]string{
		"SELECT v FROM open WHERE v LIKE E'a\\\\%' -- those that start with a\n AND id > 0": "",
		"SELECT v FROM open WHERE v = E'x' -- the last word":                                "",
		"SELECT 'a=>1'::hstore, v FROM open":                                                "CREATE EXTENSION hstore",
	} {
		got, _, err := planIn(t, setup, statement)
		require.NoError(t, err, statement)
		assert.False(t, got.Incomplete, statement)
	}
}
