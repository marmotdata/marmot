package asset

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A first large import comes on connections that saved a few assets while the table was small. What Postgres reads to record a word on one more asset may not grow with how many there are.
func TestManyContributionsReadNoMoreForEach(t *testing.T) {
	const few, many = 100, 800
	ctx := context.Background()
	cfg := pgtest.TempDB(t).Config()
	cfg.MaxConns = 1
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	defer pool.Close()
	run := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err)
	}
	for _, table := range []string{"assets", "asset_contributions"} {
		run(`ALTER TABLE ` + table + ` SET (autovacuum_enabled = off)`)
	}
	run(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'a' || g, 'asset ' || g, 'mrn://asset/table/x/' || g, 'Table', '{X}', 'test' FROM generate_series(1, $1::int) g`, 20+few+many)
	repo, next := NewPostgresRepository(pool, nil), 0
	save := func(writer string, count int) {
		t.Helper()
		var ids []string
		require.NoError(t, pool.QueryRow(ctx, `SELECT array_agg('a' || g) FROM generate_series($1::int, $2::int) g`, next+1, next+count).Scan(&ids))
		next += count
		for _, id := range ids {
			require.NoError(t, repo.UpsertContribution(ctx, Contribution{AssetID: id, Writer: writer, Role: RoleNative, Fields: ContributionFields{Tags: []string{"one"}}}))
		}
	}
	read := func() (rows int64) {
		t.Helper()
		run(`SELECT pg_stat_force_next_flush()`)
		// Of the table what was read of it whole and of its indexes the entries
		require.NoError(t, pool.QueryRow(ctx, `SELECT (SELECT seq_tup_read FROM pg_stat_user_tables WHERE relname = 'asset_contributions')
			+ (SELECT sum(idx_tup_read) FROM pg_stat_user_indexes WHERE relname = 'asset_contributions')`).Scan(&rows))
		return rows
	}
	save("run:small/postgresql#schedule:1", 10)
	run(`VACUUM ANALYZE`)
	save("run:small/postgresql#schedule:1", 10)
	start := read()
	save("run:big/postgresql#schedule:2", few)
	middle := read()
	save("run:big/postgresql#schedule:2", many)
	first, then := float64(middle-start)/few, float64(read()-middle)/many
	t.Logf("%.1f rows read for each of %d, %.1f for each of %d more", first, few, then, many)
	assert.Less(t, then, 1.5*first+10)
}
