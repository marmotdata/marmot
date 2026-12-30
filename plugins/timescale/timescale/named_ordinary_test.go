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

// Extensions, domains, enums and helper functions are part of many databases. Statements that do not run anything a person wrote must stay complete in them.
func TestPlanIsCompleteForOrdinaryStatements(t *testing.T) {
	// Some extensions may be made by whoever owns the database
	for _, maker := range []string{"a superuser", "marmot_test_owner"} {
		t.Run(maker, func(t *testing.T) { ordinaryStatements(t, maker) })
	}
}

func ordinaryStatements(t *testing.T, maker string) {
	dsn := os.Getenv("MARMOT_TEST_TIMESCALE_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_TIMESCALE_DSN to plan against a real TimescaleDB")
	}
	ctx := context.Background()
	server, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	const database = "marmot_test_ts_ordinary"
	_, err = server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
	require.NoError(t, err)
	_, err = server.Exec(ctx, "CREATE DATABASE "+database)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
		_, _ = server.Exec(ctx, "DROP ROLE IF EXISTS marmot_test_owner")
		_ = server.Close(ctx)
	})
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.Database = database
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(ctx) })
	if maker != "a superuser" {
		_, err = conn.Exec(ctx, "DROP ROLE IF EXISTS "+maker+"; CREATE ROLE "+maker+"; ALTER DATABASE "+database+" OWNER TO "+maker+"; GRANT ALL ON SCHEMA public TO "+maker+"; SET ROLE "+maker)
		require.NoError(t, err)
	}
	_, err = conn.Exec(ctx, `
		CREATE EXTENSION pgcrypto; CREATE EXTENSION pg_trgm; CREATE EXTENSION citext; CREATE EXTENSION hstore; CREATE EXTENSION btree_gist; CREATE EXTENSION intarray;
		CREATE TYPE state AS ENUM ('open', 'paid');
		CREATE DOMAIN code AS text CHECK (VALUE ~ '^[A-Z]+$' AND length(VALUE) < 9);
		CREATE TABLE orders (id int, code code, state state, mail citext, more hstore, parts int[], at timestamptz, amount numeric);
		CREATE FUNCTION touch() RETURNS trigger LANGUAGE plpgsql AS 'BEGIN NEW.at = now(); RETURN NEW; END';
		CREATE TRIGGER touched BEFORE UPDATE ON orders FOR EACH ROW EXECUTE FUNCTION touch();
		CREATE FUNCTION total() RETURNS numeric LANGUAGE sql STABLE AS 'SELECT sum(amount) FROM orders';
		CREATE VIEW paid AS SELECT id, code, mail, amount AS total FROM orders WHERE state = 'paid' AND code LIKE 'A%';
		CREATE TABLE people (age int, date date, format text, name text, type text, status text, money money, system text, timezone text);
		CREATE TABLE kept (tenant text, v text);
		ALTER TABLE kept ENABLE ROW LEVEL SECURITY;
		CREATE POLICY own ON kept USING (tenant = 'a');
		CREATE VIEW own AS SELECT v FROM kept`)
	require.NoError(t, err)
	raw := map[string]any{"host": cfg.Host, "port": int(cfg.Port), "user": cfg.User, "password": cfg.Password, "query_database": database, "ssl_mode": "disable"}
	for _, statement := range []string{
		`SELECT id FROM orders WHERE code LIKE '%x%' AND id % 2 = 0`,
		`SELECT code, count(*) FROM orders WHERE at BETWEEN '2026-01-01' AND '2026-02-01' AND state IN ('open', 'paid') GROUP BY code ORDER BY 2 DESC`,
		`SELECT mail, more -> 'k' FROM orders WHERE mail = 'a@b.c' AND parts && '{1}' ORDER BY mail`,
		`SELECT date_trunc('month', at), sum(amount) AS total FROM orders WHERE code ~ '^A\d+$' GROUP BY 1`,
		"/* {\"app\": \"it's a dashboard\"} */ SELECT total FROM paid -- the user's own\nWHERE total > 1",
		`SELECT id, parts + 1, code <-> 'x' FROM orders WHERE code % 'x' AND more ? 'k' AND at::date <-> '2026-01-01' < 9`,
		`SELECT DISTINCT 'x'::code, 'open'::state, coalesce(amount, 0) FROM orders`,
		`SELECT v FROM own`,
		`SELECT p.age, p.date, p.format, p.name, p.type, p.status, p.money, p.system, p.timezone FROM public.people p`,
	} {
		got, err := (&Source{}).PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement})
		require.NoError(t, err, statement)
		assert.False(t, got.Incomplete, statement)
	}

	_, err = conn.Exec(ctx, `
		CREATE FUNCTION added(int, int) RETURNS int LANGUAGE sql IMMUTABLE AS 'SELECT $1';
		CREATE OPERATOR <+> (LEFTARG = int, RIGHTARG = int, FUNCTION = added);
		ALTER EXTENSION hstore ADD FUNCTION added(int, int); ALTER EXTENSION hstore ADD OPERATOR <+> (int, int)`)
	require.NoError(t, err)
	got, err := (&Source{}).PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: `SELECT id <+> 1 FROM orders`})
	require.NoError(t, err)
	assert.Equal(t, maker != "a superuser", got.Incomplete, "what runs counts as the extension's only when a superuser owns it")
}
