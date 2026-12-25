package postgres_test

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/tern/v2/migrate"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// serverPool is a pool of its own on pool's database, as another server would have.
func serverPool(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	p, err := pgxpool.NewWithConfig(context.Background(), pool.Config())
	require.NoError(t, err)
	t.Cleanup(p.Close)
	return p
}

func TestServersStartingAtOnceMigrateOnce(t *testing.T) {
	rounds := 3
	if n, err := strconv.Atoi(os.Getenv("MIGRATE_ROUNDS")); err == nil {
		rounds = n
	}
	for round := range rounds {
		t.Run(fmt.Sprint(round), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			db := pgtest.EmptyDB(t)
			var wg sync.WaitGroup
			errs := make([]error, 6)
			for i := range errs {
				pool := serverPool(t, db)
				wg.Go(func() { errs[i] = postgres.NewSetup(pool).Initialize(ctx) })
			}
			wg.Wait()
			for i, err := range errs {
				assert.NoError(t, err, "server %d", i)
			}
			requireMigrated(t, db)
		})
	}
}

// requireMigrated fails unless every migration ran, every index can be used and no lock is left behind.
func requireMigrated(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	files, err := os.ReadDir("migrations")
	require.NoError(t, err)
	var version, locks int
	var broken []string
	require.NoError(t, db.QueryRow(context.Background(), `
		SELECT (SELECT version FROM schema_version),
		       (SELECT coalesce(array_agg(indexrelid::regclass::text), '{}') FROM pg_index WHERE NOT indisvalid),
		       (SELECT count(*) FROM pg_locks WHERE locktype = 'advisory' AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`).Scan(&version, &broken, &locks))
	assert.Equal(t, len(files), version)
	assert.Empty(t, broken, "indexes left half built")
	assert.Zero(t, locks, "locks left behind")
}

// indexMigration builds an index concurrently on a table that exists before it.
const indexMigration = 99

// startEarlierRelease does what a release without the lock does at startup, when it knows the migrations up to known.
func startEarlierRelease(ctx context.Context, db *pgxpool.Pool, known int32) error {
	conn, err := db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	m, err := migrate.NewMigrator(ctx, conn.Conn(), "public.schema_version")
	if err != nil {
		return err
	}
	if err := m.LoadMigrations(os.DirFS("migrations")); err != nil {
		return err
	}
	if current, err := m.GetCurrentVersion(ctx); err != nil || current > known {
		return err
	}
	return m.MigrateTo(ctx, known)
}

func TestMigratingNextToAnEarlierRelease(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := pgtest.EmptyDB(t)
	migrateTo(t, db, indexMigration-1)

	// Servers of the earlier release that start all the while, as pods that restart during an upgrade do. One that loses a deadlock starts again.
	upgraded := make(chan struct{})
	var earlier, later sync.WaitGroup
	for range 4 {
		pool := serverPool(t, db)
		earlier.Go(func() {
			for {
				select {
				case <-upgraded:
					return
				default:
					_ = startEarlierRelease(ctx, pool, indexMigration-1)
				}
			}
		})
	}
	errs := make([]error, 3)
	for i := range errs {
		pool := serverPool(t, db)
		later.Go(func() { errs[i] = postgres.NewSetup(pool).Initialize(ctx) })
	}
	later.Wait()
	close(upgraded)
	earlier.Wait()

	for i, err := range errs {
		assert.NoError(t, err, "server %d", i)
	}
	requireMigrated(t, db)
	require.NoError(t, startEarlierRelease(ctx, serverPool(t, db), indexMigration-1), "the earlier release still starts on the new schema")
}

func TestAServerThatDiesWhileMigratingLeavesTheRestToAnother(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := pgtest.EmptyDB(t)
	migrateTo(t, db, indexMigration-1)

	// An older transaction that has read something holds the index build up half way.
	reader, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	require.NoError(t, err)
	var n int
	require.NoError(t, reader.QueryRow(ctx, `SELECT count(*) FROM runs`).Scan(&n))

	dying := serverPool(t, db)
	died := make(chan error, 1)
	go func() { died <- postgres.NewSetup(dying).Initialize(ctx) }()
	building := func() (count int) {
		_ = db.QueryRow(ctx, `SELECT count(*) FROM pg_index WHERE NOT indisvalid`).Scan(&count)
		return count
	}
	require.Eventually(t, func() bool { return building() > 0 }, 20*time.Second, 20*time.Millisecond, "the index build never began")

	next := make(chan error, 1)
	pool := serverPool(t, db)
	go func() { next <- postgres.NewSetup(pool).Initialize(ctx) }()
	select {
	case err := <-next:
		t.Fatalf("the second server did not wait: %v", err)
	case <-time.After(time.Second):
	}

	// Every connection of the dying server goes at once: the one that migrates and the one that holds the lock.
	exec(t, db, `
		SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		 WHERE datname = current_database() AND pid <> pg_backend_pid() AND (query LIKE '%CREATE INDEX CONCURRENTLY%' OR (state = 'idle in transaction' AND query LIKE '%transaction_timeout%'))`)
	require.Error(t, <-died)
	require.Equal(t, 1, building(), "the build that was cut short leaves its index")
	require.NoError(t, reader.Rollback(ctx))

	require.NoError(t, <-next)
	requireMigrated(t, db)
}

func TestAMigrationThatWaitsTooLongLetsSavesPassAndTriesAgain(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := pgtest.EmptyDB(t)
	migrateTo(t, db, 145)

	left, err := db.Begin(ctx)
	require.NoError(t, err)
	_, err = left.Exec(ctx, `LOCK TABLE search_index IN ROW EXCLUSIVE MODE`)
	require.NoError(t, err)

	started := make(chan error, 1)
	pool := serverPool(t, db)
	go func() { started <- postgres.NewSetup(pool).Initialize(ctx) }()
	require.Eventually(t, func() bool {
		var waiting bool
		_ = db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE relation = 'search_index'::regclass AND NOT granted)`).Scan(&waiting)
		return waiting
	}, 20*time.Second, 20*time.Millisecond, "the migration never waited")

	saving, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	_, err = db.Exec(saving, `UPDATE search_index SET name = name`)
	require.NoError(t, err, "a save waits for the migration, which waits for the transaction left open")

	require.NoError(t, left.Rollback(ctx))
	require.NoError(t, <-started)
	requireMigrated(t, db)
}

func TestAnUpgradeThatNeverGetsItsTableSaysWhoHasIt(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := pgtest.EmptyDB(t)
	migrateTo(t, db, 145)

	left, err := db.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = left.Rollback(ctx) }()
	var pid int
	require.NoError(t, left.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid))
	_, err = left.Exec(ctx, `UPDATE search_index SET name = 'a secret name'`)
	require.NoError(t, err)

	err = postgres.NewSetup(serverPool(t, db)).Initialize(ctx)
	require.ErrorContains(t, err, "another session holds a table that the upgrade needs")
	assert.Regexp(t, fmt.Sprintf(`pid %d, whose transaction has been open for \d+s`, pid), err.Error())
	assert.NotContains(t, err.Error(), "secret")
	t.Log(err)
}
