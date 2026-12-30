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

// A plan tells the two ends of an index from a scan of the table. The table has a billion rows by its statistics alone.
func TestAPlanSaysHowMuchIsRead(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_PG_QUERY_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_PG_QUERY_DSN to plan against a real PostgreSQL")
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
		UPDATE pg_class SET reltuples = 1e9, relpages = 1 WHERE oid = 'sales'::regclass;
		CREATE TABLE by_day (sold_on date, qty int) PARTITION BY RANGE (sold_on);
		CREATE INDEX ON by_day (sold_on);
		DO $$ BEGIN FOR n IN 0..399 LOOP EXECUTE format('CREATE TABLE by_day_%s PARTITION OF by_day FOR VALUES FROM (%L) TO (%L)', n, date '2020-01-01' + n, date '2020-01-02' + n); END LOOP; END $$`)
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
		`SELECT min("sold_on"), max("sold_on") FROM public.by_day`:      true,
	} {
		n := read(statement)
		assert.Positive(t, n, statement)
		assert.Equal(t, little, n <= most, "%s: %d", statement, n)
	}
}
