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

// A plan tells the two ends of an index from a scan of the table. The table has a billion rows, and the hypertable some in each of 365 chunks, by their statistics alone.
func TestAPlanSaysHowMuchIsRead(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_TIMESCALE_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_TIMESCALE_DSN to plan against a real TimescaleDB")
	}
	const database = "marmot_test_plan_size"
	ctx := context.Background()
	server, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	drop := func() error {
		_, err := server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
		return err
	}
	require.NoError(t, drop())
	t.Cleanup(func() {
		assert.NoError(t, drop())
		_ = server.Close(ctx)
	})
	_, err = server.Exec(ctx, "CREATE DATABASE "+database)
	require.NoError(t, err)
	cfg := server.Config().Copy()
	cfg.Database = database
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()
	_, err = conn.Exec(ctx, `
		CREATE TABLE sales (sold_on date, shipped_on date, qty int);
		INSERT INTO sales SELECT date '2020-01-01' + n, date '2020-01-01' + n, n FROM generate_series(1, 100) n;
		CREATE INDEX ON sales (sold_on);
		ANALYZE sales;
		CREATE EXTENSION IF NOT EXISTS timescaledb;
		CREATE TABLE readings (at timestamptz NOT NULL, sent_at timestamptz, station text, pm25 float8);
		SELECT create_hypertable('readings', 'at', chunk_time_interval => interval '1 day');
		INSERT INTO readings SELECT t, t, 's' || n, n FROM generate_series(timestamptz '2025-01-01', '2025-12-31', '1 day') t, generate_series(1, 300) n;
		CREATE TABLE packed (LIKE readings);
		SELECT create_hypertable('packed', 'at', chunk_time_interval => interval '1 day');
		INSERT INTO packed SELECT * FROM readings;
		ALTER TABLE packed SET (timescaledb.compress, timescaledb.compress_segmentby = 'station', timescaledb.compress_orderby = 'at');
		SELECT count(compress_chunk(c)) FROM show_chunks('packed') c;
		ANALYZE;
		UPDATE pg_class SET reltuples = 1e9, relpages = 1 WHERE oid = 'sales'::regclass;
		UPDATE pg_class SET reltuples = 1e7, relpages = 1 WHERE oid IN (SELECT show_chunks('readings')::oid)`)
	require.NoError(t, err)

	raw := pluginsdk.RawConfig{"host": cfg.Host, "port": int(cfg.Port), "user": cfg.User, "password": cfg.Password, "query_database": database, "ssl_mode": "disable"}
	s := &Source{}
	read := func(statement string) int64 {
		t.Helper()
		plan, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement, Identity: "marmot"})
		require.NoError(t, err)
		require.False(t, plan.Incomplete)
		return plan.EstimatedBytes
	}
	const most = 32 << 20
	for statement, little := range map[string]bool{
		`SELECT min("sold_on"), max("sold_on") FROM public.sales`:       true,
		`SELECT min("shipped_on"), max("shipped_on") FROM public.sales`: false,
		`SELECT count(*) FROM public.sales`:                             false,
		`SELECT min("at"), max("at") FROM public.readings`:              true,
		`SELECT min("at"), max("at") FROM public.packed`:                true,
		`SELECT min("sent_at"), max("sent_at") FROM public.readings`:    false,
		`SELECT count(*) FROM public.readings`:                          false,
	} {
		n := read(statement)
		t.Logf("%s: %d", statement, n)
		assert.Positive(t, n, statement)
		assert.Equal(t, little, n <= most, "%s: %d", statement, n)
	}
}
