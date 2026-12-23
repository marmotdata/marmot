package timescale

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each of these runs a function that reads the table shut, and neither a name nor an operator in the text says so. The plan must name shut or say it is not complete. Each has a database of its own, so one made operator does not answer for another.
func TestPlanIsNotCompleteWhenAStatementHidesTheCall(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_TIMESCALE_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_TIMESCALE_DSN to plan against a real TimescaleDB")
	}
	ctx := context.Background()
	server, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = server.Close(ctx) })
	make := func(function string) string {
		return `CREATE FUNCTION ` + function + ` RETURNS boolean LANGUAGE plpgsql STABLE AS 'BEGIN RETURN EXISTS (SELECT 1 FROM shut WHERE shut.id = $1); END';`
	}
	long := "id_" + strings.Repeat("a", 80)
	for i, c := range []struct{ name, setup, statement string }{
		{"LIKE is an operator", make("either(int, int)") + `CREATE OPERATOR ~~ (LEFTARG = int, RIGHTARG = int, FUNCTION = either)`, `SELECT v FROM open WHERE id LIKE id`},
		{"IN is an operator", make("either(int, text)") + `CREATE OPERATOR = (LEFTARG = int, RIGHTARG = text, FUNCTION = either)`, `SELECT v FROM open WHERE id IN (v)`},
		{"BETWEEN is two operators", make("either(int, text)") + `CREATE OPERATOR >= (LEFTARG = int, RIGHTARG = text, FUNCTION = either); CREATE OPERATOR <= (LEFTARG = int, RIGHTARG = text, FUNCTION = either)`, `SELECT v FROM open WHERE id BETWEEN v AND v`},
		{"a domain checked by an operator", make("either(int, int)") + `CREATE OPERATOR ==> (LEFTARG = int, RIGHTARG = int, FUNCTION = either); CREATE DOMAIN shut_id AS int CHECK (VALUE ==> 1)`, `SELECT id::shut_id FROM open`},
		{"a domain between strings that hold a quote", make("check_it(int)") + `CREATE DOMAIN shut_id AS int CHECK (check_it(VALUE))`, `SELECT '"' AS a, id::shut_id, '"' AS b FROM open`},
		{"a domain whose name PostgreSQL cuts short", make("check_it(int)") + `CREATE DOMAIN ` + long + ` AS int CHECK (check_it(VALUE))`, `SELECT id::` + long + ` FROM open`},
		{"a domain with a capital PostgreSQL does not fold", make("check_it(int)") + `CREATE DOMAIN IDÉ AS int CHECK (check_it(VALUE))`, `SELECT id::IDÉ FROM open`},
		{"an operator on a type the statement does not name", `CREATE TYPE kind AS ENUM ('a');` + make("either(int, kind)") + `CREATE OPERATOR ==> (LEFTARG = int, RIGHTARG = kind, FUNCTION = either)`, `SELECT id ==> 'a' FROM open`},
		{"an operator on what a value turns into", `CREATE TYPE boxed AS (v text); CREATE FUNCTION same(boxed, boxed) RETURNS boolean LANGUAGE plpgsql STABLE AS 'BEGIN RETURN EXISTS (SELECT 1 FROM shut); END'; CREATE CAST (int AS boxed) WITH INOUT AS IMPLICIT; CREATE OPERATOR ==> (LEFTARG = boxed, RIGHTARG = boxed, FUNCTION = same)`, `SELECT v FROM open UNION ALL SELECT (id ==> id)::text FROM open WHERE 'now'::timestamptz < '2001-01-01'`},
		{"equality on what two values turn into", `CREATE TYPE boxed AS (v text); CREATE FUNCTION same(boxed, boxed) RETURNS boolean LANGUAGE plpgsql STABLE AS 'BEGIN RETURN EXISTS (SELECT 1 FROM shut); END'; CREATE CAST (int AS boxed) WITH INOUT AS IMPLICIT; CREATE CAST (text AS boxed) WITH INOUT AS IMPLICIT; CREATE OPERATOR = (LEFTARG = boxed, RIGHTARG = boxed, FUNCTION = same)`, `SELECT v FROM open UNION ALL SELECT v FROM open WHERE id = v AND 'now'::timestamptz < '2001-01-01'`},
		{"a row's function between strings that hold a quote", `CREATE FUNCTION of_row(open) RETURNS text LANGUAGE plpgsql STABLE AS 'BEGIN RETURN (SELECT max(v) FROM shut); END'`, `SELECT v FROM open UNION ALL SELECT '"' || o.of_row || '"' FROM open o WHERE 'now'::timestamptz < '2001-01-01'`},
	} {
		t.Run(c.name, func(t *testing.T) {
			database := fmt.Sprintf("marmot_test_ts_hidden_%d", i)
			_, err := server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
			require.NoError(t, err)
			_, err = server.Exec(ctx, "CREATE DATABASE "+database)
			require.NoError(t, err)
			t.Cleanup(func() { _, _ = server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)") })
			cfg, err := pgx.ParseConfig(dsn)
			require.NoError(t, err)
			cfg.Database = database
			conn, err := pgx.ConnectConfig(ctx, cfg)
			require.NoError(t, err)
			defer func() { _ = conn.Close(ctx) }()
			_, err = conn.Exec(ctx, `CREATE TABLE open (id int, v text); CREATE TABLE shut (id int, v text); INSERT INTO shut VALUES (1, 's');`+c.setup)
			require.NoError(t, err)

			raw := map[string]any{"host": cfg.Host, "port": int(cfg.Port), "user": cfg.User, "password": cfg.Password, "query_database": database, "ssl_mode": "disable"}
			got, err := (&Source{}).PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: c.statement})
			require.NoError(t, err)
			if !got.Incomplete {
				assert.Contains(t, got.ReferencedMRNs, assetMRN(&Config{}, "Table", database, "public", "shut"))
			}
		})
	}
}
