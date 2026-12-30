package postgresql

import (
	"context"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each of these runs a function that reads the table shut, or reads what shut keeps outside it, without a call the plan or the text shows as one. So the plan must name shut or say it is not complete. LEFT OUT is a condition that is false as the statement is planned and may be true as it runs.
func TestPlanIsNotCompleteWhenAFunctionIsRunWithoutACall(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_PG_QUERY_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_PG_QUERY_DSN to plan against a real PostgreSQL")
	}
	ctx := context.Background()
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	server, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	const database = "marmot_test_calls"
	_, err = server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
	require.NoError(t, err)
	_, err = server.Exec(ctx, "CREATE DATABASE "+database)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
		_ = server.Close(ctx)
	})
	cfg.Database = database
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(ctx) })
	const peek = ` LANGUAGE plpgsql STABLE AS 'BEGIN RETURN (SELECT max(v) FROM shut); END';`
	_, err = conn.Exec(ctx, `
		CREATE TABLE open (id int, v text);
		CREATE TABLE shut (id int, v text);
		CREATE FUNCTION peek(int, int) RETURNS text`+peek+`
		CREATE FUNCTION "👀"(int) RETURNS text`+peek+`
		CREATE FUNCTION of_row(open) RETURNS text`+peek+`
		CREATE OPERATOR ==> (LEFTARG = int, RIGHTARG = int, FUNCTION = peek);
		CREATE TYPE boxed AS (v text);
		CREATE FUNCTION box(int) RETURNS boxed LANGUAGE plpgsql STABLE AS 'BEGIN RETURN ROW((SELECT max(v) FROM shut))::boxed; END';
		CREATE CAST (int AS boxed) WITH FUNCTION box(int);
		CREATE FUNCTION is_in_shut(int) RETURNS boolean LANGUAGE plpgsql STABLE AS 'BEGIN RETURN EXISTS (SELECT 1 FROM shut WHERE shut.id = $1); END';
		CREATE DOMAIN shut_id AS int CHECK (is_in_shut(VALUE));
		CREATE TYPE boxed_id AS (id shut_id);
		INSERT INTO shut VALUES (1, 'x');
		CREATE TABLE guarded (id int, v text);
		ALTER TABLE guarded ENABLE ROW LEVEL SECURITY;
		CREATE POLICY only_shut ON guarded USING (is_in_shut(id));
		GRANT SELECT ON ALL TABLES IN SCHEMA public TO pg_read_all_stats`)
	require.NoError(t, err)
	var toast string
	require.NoError(t, conn.QueryRow(ctx, `SELECT reltoastrelid::regclass::text FROM pg_class WHERE oid = 'shut'::regclass`).Scan(&toast))

	raw := map[string]any{"host": cfg.Host, "port": int(cfg.Port), "user": cfg.User, "password": cfg.Password, "query_database": database, "ssl_mode": "disable"}
	shut := assetMRN(&Config{}, "Table", database, "public", "shut")
	const leftOut = ` WHERE 'now'::timestamptz < '2001-01-01'`
	check := func(name, statement string) {
		t.Run(name, func(t *testing.T) {
			got, err := (&Source{}).PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement})
			require.NoError(t, err)
			if !got.Incomplete {
				assert.Contains(t, got.ReferencedMRNs, shut, statement)
			}
		})
	}
	check("a cast", `SELECT id::boxed FROM open`)
	check("a cast, left out", `SELECT v FROM open UNION ALL SELECT (id::boxed)::text FROM open`+leftOut)
	check("a domain's check", `SELECT id::shut_id FROM open`)
	check("an operator", `SELECT id ==> 1 FROM open`)
	check("an operator, left out", `SELECT v FROM open UNION ALL SELECT id ==> 1 FROM open`+leftOut)
	check("a function written as a column, left out", `SELECT v FROM open UNION ALL SELECT o.of_row FROM open o`+leftOut)
	check("a name that is no letters, left out", `SELECT v FROM open UNION ALL SELECT 👀(id) FROM open`+leftOut)
	check("between names with a quote in them, left out", `SELECT v AS "it's" FROM open UNION ALL SELECT peek(id, 1) AS "it's" FROM open`+leftOut)
	check("between strings with a tag that is no letters, left out", `SELECT $👀$'$👀$, v FROM open UNION ALL SELECT peek(id, 1), $👀$'$👀$ FROM open`+leftOut)
	check("the store of long values, left out", `SELECT v FROM open UNION ALL SELECT chunk_data::text FROM `+toast+leftOut)

	check("a domain in a row of its own", `SELECT v FROM open UNION ALL SELECT ('(1)'::boxed_id)::text FROM open`+leftOut)
	check("a domain in an array", `SELECT v FROM open UNION ALL SELECT ('{1}'::shut_id[])::text FROM open`+leftOut)
	check("the name of an array type", `SELECT v FROM open UNION ALL SELECT ('{1}'::_shut_id)::text FROM open`+leftOut)
	t.Run("a statement that uses none of them", func(t *testing.T) {
		got, err := (&Source{}).PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: `SELECT "it's", id::bigint FROM (SELECT v AS "it's", id FROM open WHERE id >= 1 AND v = 'peek(1)') o`})
		require.NoError(t, err)
		assert.False(t, got.Incomplete)
	})

	// In a view a policy holds for the view's owner, even when the reader is exempt
	_, err = conn.Exec(ctx, "CREATE VIEW seen AS SELECT v FROM guarded; GRANT ALL ON SCHEMA public TO pg_read_all_stats; ALTER VIEW seen OWNER TO pg_read_all_stats")
	require.NoError(t, err)
	check("a policy of a view's owner, left out", `SELECT v FROM open UNION ALL SELECT v FROM seen`+leftOut)

	// A policy holds for a role that does not own the table
	_, err = conn.Exec(ctx, "ALTER ROLE CURRENT_USER IN DATABASE "+database+" SET role = 'pg_read_all_stats'")
	require.NoError(t, err)
	check("a policy", `SELECT v FROM guarded`)
	check("a policy, left out", `SELECT v FROM open UNION ALL SELECT v FROM guarded`+leftOut)
}
