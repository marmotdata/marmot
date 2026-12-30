package postgres_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Removing an asset writes to its documents first and to the asset last. Postgres stops one of two that wait for each other after a second, and it must not be the save.
func TestASaveGoesOnWhileWhatAssetsPointAtIsSetUp(t *testing.T) {
	t.Parallel()
	db := pgtest.EmptyDB(t)
	ctx := t.Context()
	migrateTo(t, db, numberOf(t, "asset_web_addresses")-1)
	exec(t, db, `INSERT INTO assets (id, name, mrn, type, created_by) VALUES ('a', 'a', 'mrn://asset/t/x/a', 'T', 'test')`)
	save, err := db.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = save.Rollback(ctx) }()
	_, err = save.Exec(ctx, `INSERT INTO documentation (mrn, source, content) VALUES ('mrn://asset/t/x/a', 's', 'text')`)
	require.NoError(t, err)

	migrated := make(chan error, 1)
	go func() { migrated <- postgres.NewSetup(db).WithoutFirstPassword().Initialize(ctx) }()
	require.Eventually(t, func() bool {
		var waits bool
		return db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks l WHERE l.database = (SELECT oid FROM pg_database WHERE datname = current_database()) AND l.relation = 'documentation'::regclass AND NOT l.granted)`).Scan(&waits) == nil && waits
	}, 20*time.Second, 10*time.Millisecond)
	// Longer than Postgres takes to look whether the migration waits for one that waits for it
	time.Sleep(1300 * time.Millisecond)
	_, err = save.Exec(ctx, `UPDATE assets SET name = 'b' WHERE id = 'a'`)
	require.NoError(t, err)
	require.NoError(t, save.Commit(ctx))
	require.NoError(t, <-migrated)
	requireMigrated(t, db)
}
