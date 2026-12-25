package postgres_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// joinsIndexMigration builds the index on the joins that Marmot found.
const joinsIndexMigration = 150

func TestTheJoinsIndexWaitsForAnOpenTransactionAndSaysSo(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	db := pgtest.EmptyDB(t)
	migrateTo(t, db, joinsIndexMigration-1)

	left, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	require.NoError(t, err)
	var n, pid int
	require.NoError(t, left.QueryRow(ctx, `SELECT count(*), pg_backend_pid() FROM asset_facts`).Scan(&n, &pid))
	time.Sleep(11 * time.Second)

	var mu sync.Mutex
	var said []string
	cfg := db.Config()
	cfg.ConnConfig.OnNotice = func(_ *pgconn.PgConn, n *pgconn.Notice) {
		mu.Lock()
		defer mu.Unlock()
		if n.SeverityUnlocalized == "INFO" {
			said = append(said, n.Message)
		}
	}
	server, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(server.Close)
	started := make(chan error, 1)
	go func() { started <- postgres.NewSetup(server).Initialize(ctx) }()
	half := func() (count int) {
		_ = db.QueryRow(ctx, `SELECT count(*) FROM pg_index WHERE NOT indisvalid`).Scan(&count)
		return count
	}
	require.Eventually(t, func() bool { return half() == 1 }, 20*time.Second, 20*time.Millisecond, "the build never began")
	mu.Lock()
	assert.True(t, slices.ContainsFunc(said, func(s string) bool { return strings.Contains(s, fmt.Sprintf("session with pid %d, open for ", pid)) }), "%v", said)
	mu.Unlock()

	// Marmot saves joins all the while
	saving, done := context.WithTimeout(ctx, 10*time.Second)
	defer done()
	_, err = db.Exec(saving, `UPDATE asset_facts SET fact = fact`)
	require.NoError(t, err)

	// The server is ended half way and starts again
	exec(t, db, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = current_database() AND query LIKE '%CREATE INDEX CONCURRENTLY%' AND pid <> pg_backend_pid()`)
	require.Error(t, <-started)
	require.Equal(t, 1, half())
	require.NoError(t, left.Rollback(ctx))
	require.NoError(t, postgres.NewSetup(serverPool(t, db)).Initialize(ctx))
	requireMigrated(t, db)
}

func TestTheJoinsIndexGoesDownAndUpAgain(t *testing.T) {
	db := pgtest.TempDB(t)
	there := func() (ok bool) {
		require.NoError(t, db.QueryRow(t.Context(), `SELECT to_regclass('idx_asset_facts_joins') IS NOT NULL`).Scan(&ok))
		return ok
	}
	assert.True(t, there())
	migrateTo(t, db, joinsIndexMigration-1)
	assert.False(t, there())
	migrateTo(t, db, joinsIndexMigration)
	assert.True(t, there())
}
