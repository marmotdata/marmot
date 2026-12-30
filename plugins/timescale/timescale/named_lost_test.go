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

// PostgreSQL keeps a dropped column with 0 for its type, as every constraint has 0 for the domain it is not of. A table that lost one is read as fully as any other.
func TestPlanIsCompleteForATableThatLostAColumn(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_TIMESCALE_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_TIMESCALE_DSN to plan against a real TimescaleDB")
	}
	ctx := context.Background()
	server, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	const database = "marmot_test_pg_lost"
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
	t.Cleanup(func() { _ = conn.Close(ctx) })
	raw := map[string]any{"host": cfg.Host, "port": int(cfg.Port), "user": cfg.User, "password": cfg.Password, "query_database": database, "ssl_mode": "disable"}
	exec := func(sql string) {
		t.Helper()
		_, err := conn.Exec(ctx, sql)
		require.NoError(t, err)
	}
	incomplete := func(statement string) bool {
		t.Helper()
		got, err := (&Source{}).PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement})
		require.NoError(t, err, statement)
		return got.Incomplete
	}
	exec(`
		CREATE TYPE place AS (street text, town text);
		CREATE TABLE shop (id int PRIMARY KEY, name text NOT NULL);
		CREATE TABLE parcel (id int PRIMARY KEY, shop_id int NOT NULL REFERENCES shop, status text NOT NULL CHECK (status <> ''), note text, weight int, sent_to place);
		CREATE VIEW sent AS SELECT id, status FROM parcel;
		INSERT INTO shop VALUES (1, 'a'); INSERT INTO parcel VALUES (1, 1, 'sent', 'n', 2, ('s', 't'))`)
	for _, change := range []string{
		`SELECT 1`,
		`ALTER TABLE parcel DROP COLUMN note`,
		`ALTER TABLE parcel ADD COLUMN extra text`,
		`ALTER TABLE parcel DROP COLUMN weight`,
		`ALTER TYPE place DROP ATTRIBUTE town`,
	} {
		exec(change)
		for _, statement := range []string{
			`SELECT count(*), count("shop_id") FROM "public"."parcel"`,
			`SELECT "status", count(*) FROM "public"."parcel" GROUP BY "status" LIMIT 52`,
			`SELECT * FROM parcel`,
			`SELECT p.status, s.name FROM parcel p JOIN shop s ON s.id = p.shop_id`,
			`SELECT status FROM sent`,
		} {
			assert.False(t, incomplete(statement), "%s, then %s", change, statement)
			rows := 0
			require.NoError(t, (&Source{}).ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement, MaxRows: 10}, func(c pluginsdk.QueryResultChunk) error { rows += len(c.Rows); return nil }), statement)
			assert.Equal(t, 1, rows, statement)
		}
	}

	// What somebody wrote still counts, though another column of the table is gone
	exec(`
		CREATE FUNCTION known(text) RETURNS boolean LANGUAGE sql STABLE AS 'SELECT $1 IS NULL OR EXISTS (SELECT FROM shop WHERE name = $1)';
		CREATE DOMAIN shop_name AS text CHECK (known(VALUE));
		ALTER TABLE parcel ADD COLUMN sold_at shop_name`)
	assert.True(t, incomplete(`SELECT id FROM parcel`), "the check of a domain reads a table")
	exec(`ALTER TABLE parcel DROP COLUMN sold_at`)
	assert.False(t, incomplete(`SELECT id FROM parcel`), "nothing of that column can be read any more")
}
