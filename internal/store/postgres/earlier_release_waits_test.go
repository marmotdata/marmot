package postgres_test

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A server of an earlier release that starts waits for tern's lock inside Postgres. The index build that holds the lock waits for that statement to end, so Postgres stops one of the two. Here it is the build each time, more often than a migration that waits too long for a table is tried again.
func TestAnIndexIsBuiltHoweverOftenAnEarlierReleaseStarts(t *testing.T) {
	const starts = 8
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	db := pgtest.EmptyDB(t)
	migrateTo(t, db, joinsIndexMigration-1)
	exec(t, db, `INSERT INTO assets (id, name, mrn, type, created_by) VALUES ('a', 'a', 'mrn://asset/table/postgresql/a', 'Table', 't')`)
	// Enough of them that the build is still going when the other server starts
	exec(t, db, `INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) SELECT 'a', '["c' || n || '"]', 'join', jsonb_build_array(jsonb_build_object('to', md5(n::text), 'standing', 'fact')), 's' FROM generate_series(1, 60000) n`)

	upgraded := make(chan error, 1)
	server := serverPool(t, db)
	go func() { upgraded <- postgres.NewSetup(server).Initialize(ctx) }()

	earlier, err := serverPool(t, db).Acquire(ctx)
	require.NoError(t, err)
	defer earlier.Release()
	// It looks for a deadlock only once, a second after it began to wait, which is too early when the build takes longer
	_, err = earlier.Exec(ctx, `SET deadlock_timeout = '10min'`)
	require.NoError(t, err)
	started := 0
	for started < starts {
		require.Eventually(t, func() bool {
			var building bool
			_ = db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND pid <> pg_backend_pid() AND state = 'active' AND query LIKE '%INDEX CONCURRENTLY IF NOT EXISTS idx_asset_facts_joins%')`).Scan(&building)
			return building || len(upgraded) > 0
		}, 30*time.Second, 2*time.Millisecond)
		if len(upgraded) > 0 {
			break
		}
		_, err := earlier.Exec(ctx, `SELECT pg_advisory_lock($1)`, int64(9628173550095224))
		require.NoError(t, err)
		_, err = earlier.Exec(ctx, `SELECT pg_advisory_unlock($1)`, int64(9628173550095224))
		require.NoError(t, err)
		started++
	}
	require.NoError(t, <-upgraded)
	assert.Equal(t, starts, started)
	requireMigrated(t, db)
}
