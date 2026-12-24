package postgresql

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func connected(t *testing.T, raw pluginsdk.RawConfig, database string) *Source {
	t.Helper()
	s := &Source{}
	_, err := s.Validate(raw)
	require.NoError(t, err)
	require.NoError(t, s.initConnection(context.Background(), database))
	t.Cleanup(s.closeConnection)
	return s
}

// afterDrop runs read while a transaction holds the drop, so that read has listed the relation and waits for it, then lets the drop through.
func afterDrop(t *testing.T, conn *pgx.Conn, drop string, read func()) {
	t.Helper()
	ctx := context.Background()
	tx, err := conn.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, drop)
	require.NoError(t, err)
	done := make(chan struct{})
	go func() { defer close(done); read() }()
	require.Eventually(t, func() bool {
		var waiting bool
		err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT FROM pg_catalog.pg_locks w JOIN pg_catalog.pg_locks h ON h.relation = w.relation AND h.database = w.database
			WHERE NOT w.granted AND h.granted AND h.pid = pg_catalog.pg_backend_pid())`).Scan(&waiting)
		return err == nil && waiting
	}, 20*time.Second, 20*time.Millisecond, "the read never reached what is being dropped")
	require.NoError(t, tx.Commit(ctx))
	<-done
}

func TestADatabaseDroppedAfterItWasListedHasNoSize(t *testing.T) {
	_, raw, db := testDB(t, "marmot_test_dropped_size")
	s := connected(t, raw, db)

	size, dropped, err := s.databaseSize(context.Background(), db)
	require.NoError(t, err)
	assert.False(t, dropped)
	require.NotNil(t, size)
	assert.Positive(t, *size)

	size, _, err = s.databaseSize(context.Background(), "marmot_test_never_there")
	require.NoError(t, err)
	assert.Nil(t, size)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, dropped, err = s.databaseSize(ctx, db)
	require.Error(t, err, "a failed answer must not pass for a dropped database")
	assert.False(t, dropped)
}

// The databases come and go while the listing runs, as they do on a server that tests share.
func TestDatabasesThatComeAndGoDoNotFailTheListing(t *testing.T) {
	conn, raw, db := testDB(t, "marmot_test_come_and_go")
	s := connected(t, raw, db)
	const passing = "marmot_test_passing"
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP DATABASE IF EXISTS `+passing) })
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				_, _ = conn.Exec(context.Background(), `CREATE DATABASE `+passing+` STRATEGY wal_log`)
				_, _ = conn.Exec(context.Background(), `DROP DATABASE IF EXISTS `+passing)
			}
		}
	}()
	for range 40 {
		assets, _, err := s.discoverDatabases(context.Background())
		if !assert.NoError(t, err) {
			break
		}
		var names []string
		for _, a := range assets {
			names = append(names, *a.Name)
		}
		assert.Contains(t, names, db)
	}
	close(stop)
	<-stopped
}

func TestOnlyTheServersOwnListSaysADatabaseIsGone(t *testing.T) {
	_, raw, db := testDB(t, "marmot_test_gone")
	s := connected(t, raw, db)
	unread := []unreadDatabase{{name: db, why: "database does not exist"}, {name: "marmot_test_never_there", why: "database does not exist"}}

	gone := s.droppedMeanwhile(context.Background(), unread)
	assert.Equal(t, map[string]bool{assetMRN(s.config, "Database", "marmot_test_never_there"): true}, gone)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Empty(t, s.droppedMeanwhile(ctx, unread), "without the list nothing counts as gone")
}

func TestAViewDroppedMeanwhileDoesNotTakeTheOthersWithIt(t *testing.T) {
	const schema = "marmot_test_dropped_view"
	conn, raw, db := testDB(t, schema)
	_, err := conn.Exec(context.Background(), `CREATE TABLE `+schema+`.orders (id int);
		CREATE VIEW `+schema+`.kept AS SELECT id FROM `+schema+`.orders; CREATE VIEW `+schema+`.gone AS SELECT id FROM `+schema+`.orders`)
	require.NoError(t, err)
	s := connected(t, raw, db)
	assets, err := s.discoverTablesAndViews(context.Background(), db)
	require.NoError(t, err)

	var edges []pluginsdk.LineageEdge
	afterDrop(t, conn, `DROP VIEW `+schema+`.gone`, func() { edges, err = s.discoverViewLineage(context.Background(), db, assets) })
	require.NoError(t, err)
	var targets []string
	for _, e := range edges {
		targets = append(targets, e.Target)
	}
	assert.Contains(t, targets, assetMRN(s.config, "View", db, schema, "kept"))
	assert.NotContains(t, targets, assetMRN(s.config, "View", db, schema, "gone"))
}

func TestATableDroppedMeanwhileDoesNotTakeTheSizesOfTheOthersWithIt(t *testing.T) {
	const schema = "marmot_test_dropped_table"
	conn, raw, db := testDB(t, schema)
	_, err := conn.Exec(context.Background(), `CREATE TABLE `+schema+`.first (id int); CREATE TABLE `+schema+`.gone (id int); CREATE TABLE `+schema+`.last (id int)`)
	require.NoError(t, err)
	s := connected(t, raw, db)
	assets, err := s.discoverTablesAndViews(context.Background(), db)
	require.NoError(t, err)

	var stats []pluginsdk.Statistic
	afterDrop(t, conn, `DROP TABLE `+schema+`.gone`, func() { stats = s.collectTableStatistics(context.Background(), db, assets) })
	sized := map[string]bool{}
	for _, st := range stats {
		if st.MetricName == "asset.size_bytes" {
			sized[st.AssetMRN] = true
		}
	}
	assert.True(t, sized[assetMRN(s.config, "Table", db, schema, "first")])
	assert.True(t, sized[assetMRN(s.config, "Table", db, schema, "last")])
	assert.False(t, sized[assetMRN(s.config, "Table", db, schema, "gone")])
}

func TestOnlyWhatWasDroppedIsReadAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		err   error
		reads int
	}{
		"nothing wrong":      {nil, 1},
		"a dropped relation": {&pgconn.PgError{Code: "XX000", Message: "could not open relation with OID 16402"}, 3},
		"a dropped table":    {&pgconn.PgError{Code: "42P01", Message: `relation "a.b" does not exist`}, 3},
		"no permission":      {&pgconn.PgError{Code: "42501", Message: "permission denied"}, 1},
		"another fault":      {&pgconn.PgError{Code: "XX000", Message: "invalid page"}, 1},
		"connection gone":    {errors.New("unexpected EOF"), 1},
	} {
		t.Run(name, func(t *testing.T) {
			reads := 0
			_, err := readAgain(func() (int, error) { reads++; return 0, tc.err })
			assert.Equal(t, tc.err, err)
			assert.Equal(t, tc.reads, reads)
		})
	}
}
