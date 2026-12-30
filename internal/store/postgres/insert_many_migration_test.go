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

// The previous release saves assets while the upgrade takes the foreign keys off the tables of words. A save that is under way holds search_index and has yet to write the words, so taking those first made each wait for the other, and Postgres stopped one of them.
func TestASaveGoesOnWhileTheKeysOfTheWordsGo(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	db := pgtest.EmptyDB(t)
	migrateTo(t, db, numberOf(t, "insert_many_assets")-1)
	exec(t, db, `INSERT INTO assets (id, name, mrn, type, created_by) VALUES ('a', 'a', 'mrn://asset/table/postgresql/a', 'Table', 't')`)

	save, err := db.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = save.Rollback(ctx) }()
	_, err = save.Exec(ctx, `SELECT 1 FROM search_index WHERE entity_id = 'a' FOR NO KEY UPDATE`)
	require.NoError(t, err)

	upgraded := make(chan error, 1)
	server := serverPool(t, db)
	go func() { upgraded <- postgres.NewSetup(server).Initialize(ctx) }()
	require.Eventually(t, func() bool {
		var waits bool
		_ = db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_locks WHERE relation = 'search_index'::regclass AND NOT granted)`).Scan(&waits)
		return waits
	}, 30*time.Second, time.Millisecond)

	// Less than the second after which Postgres looks for a deadlock
	_, err = save.Exec(ctx, `SET LOCAL lock_timeout = '500ms'`)
	require.NoError(t, err)
	_, err = save.Exec(ctx, `UPDATE search_words SET words = words WHERE of_id = 'a'`)
	assert.NoError(t, err)
	_, err = save.Exec(ctx, `UPDATE document_words SET words = words WHERE of_id = 'a'`)
	assert.NoError(t, err)
	_ = save.Commit(ctx)
	require.NoError(t, <-upgraded)
	requireMigrated(t, db)
}
