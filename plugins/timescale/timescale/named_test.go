package timescale

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A plan names every table a statement could read, by the name discovery gives it, whether or not TimescaleDB can tell at the time that some of them will give no rows.
func TestPlanNamesEveryTableOfAStatement(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_TIMESCALE_DSN")
	if dsn == "" {
		t.Skip("this test does not run in CI, which has no TimescaleDB server for it; set MARMOT_TEST_TIMESCALE_DSN to run it")
	}
	const schema = "marmot_test_named"
	ctx := context.Background()
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = conn.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		_ = conn.Close(ctx)
	})
	for _, q := range []string{
		"DROP SCHEMA IF EXISTS @ CASCADE",
		"CREATE SCHEMA @",
		"CREATE TABLE @.open (id int, v text)",
		"CREATE TABLE @.readings (at timestamptz NOT NULL, n int)",
		"SELECT create_hypertable('@.readings', 'at', chunk_time_interval => interval '1 day')",
		"INSERT INTO @.readings SELECT '2025-01-01'::timestamptz + i * interval '6 hours', i FROM generate_series(0, 20) i",
		"CREATE MATERIALIZED VIEW @.daily WITH (timescaledb.continuous, timescaledb.materialized_only = true) AS SELECT time_bucket('1 day', at) AS day, sum(n) AS n FROM @.readings GROUP BY 1 WITH DATA",
		"CREATE MATERIALIZED VIEW @.live WITH (timescaledb.continuous, timescaledb.materialized_only = false) AS SELECT time_bucket('1 day', at) AS day, sum(n) AS n FROM @.readings GROUP BY 1 WITH DATA",
	} {
		_, err = conn.Exec(ctx, strings.ReplaceAll(q, "@", schema))
		require.NoError(t, err, q)
	}

	raw := map[string]any{"host": cfg.Host, "port": int(cfg.Port), "user": cfg.User, "password": cfg.Password, "query_database": cfg.Database, "ssl_mode": "disable"}
	s := &Source{}
	for statement, want := range map[string][]string{
		`SELECT n FROM @.readings`:                                                      {"table:readings"},
		`SELECT n FROM @.readings WHERE at < '2025-01-02'`:                              {"table:readings"},
		`SELECT n FROM @.readings WHERE at > now()`:                                     {"table:readings"},
		`SELECT n FROM @.readings WHERE false`:                                          {"table:readings"},
		`SELECT id FROM @.open UNION ALL SELECT n FROM @.readings WHERE false`:          {"table:open", "table:readings"},
		`SELECT n FROM @.daily WHERE n > 1`:                                             {"view:daily"},
		`SELECT id FROM @.open UNION ALL SELECT n FROM @.daily WHERE false`:             {"table:open", "view:daily"},
		`SELECT n FROM @.live WHERE false`:                                              {"table:readings", "view:live"},
		`SELECT time_bucket('1 hour', at) AS h, last(n, at) FROM @.readings GROUP BY 1`: {"table:readings"},
	} {
		got, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: strings.ReplaceAll(statement, "@", schema)})
		require.NoError(t, err, statement)
		var mrns []string
		for _, name := range want {
			kind, name, _ := strings.Cut(name, ":")
			mrns = append(mrns, "mrn://asset/"+kind+"/postgresql/"+cfg.Database+"."+schema+"."+name)
		}
		assert.ElementsMatch(t, mrns, got.ReferencedMRNs, statement)
		assert.False(t, got.Incomplete, statement)
	}
}
