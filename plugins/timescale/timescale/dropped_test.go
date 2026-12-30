package timescale

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func testDB(t *testing.T, schema string) (*pgx.Conn, pluginsdk.RawConfig, string) {
	t.Helper()
	dsn := os.Getenv("MARMOT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("skipping: set MARMOT_TEST_POSTGRES_DSN to run against a real PostgreSQL")
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	_, err = conn.Exec(ctx, `DROP SCHEMA IF EXISTS `+schema+` CASCADE; CREATE SCHEMA `+schema)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = conn.Exec(context.Background(), `DROP SCHEMA IF EXISTS `+schema+` CASCADE`) })
	cc := conn.Config()
	return conn, pluginsdk.RawConfig{"host": cc.Host, "port": int(cc.Port), "user": cc.User, "password": cc.Password, "ssl_mode": "disable", "zone": "test"}, cc.Database
}

func connected(t *testing.T, raw pluginsdk.RawConfig, database string) *Source {
	t.Helper()
	s := &Source{}
	_, err := s.Validate(raw)
	require.NoError(t, err)
	require.NoError(t, s.connect(context.Background(), database))
	t.Cleanup(s.disconnect)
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
	_, raw, db := testDB(t, "marmot_test_ts_size")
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
	conn, raw, db := testDB(t, "marmot_test_ts_come")
	s := connected(t, raw, db)
	const passing = "marmot_test_ts_passing"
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
	_, raw, db := testDB(t, "marmot_test_ts_gone")
	s := connected(t, raw, db)
	unread := []string{db, "marmot_test_never_there"}

	gone := s.droppedMeanwhile(context.Background(), db, unread)
	assert.Equal(t, map[string]bool{assetMRN(s.config, "Database", "marmot_test_never_there"): true}, gone)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	assert.Empty(t, s.droppedMeanwhile(ctx, db, unread), "without the list nothing counts as gone")
}

func TestWhatIsDroppedMeanwhileDoesNotTakeTheRestWithIt(t *testing.T) {
	const schema = "marmot_test_ts_dropped"
	for name, drop := range map[string]string{"a table": `DROP TABLE ` + schema + `.gone_table`, "a view": `DROP VIEW ` + schema + `.gone_view`} {
		t.Run(name, func(t *testing.T) {
			conn, raw, db := testDB(t, schema)
			_, err := conn.Exec(context.Background(), `CREATE TABLE `+schema+`.first (id int); CREATE TABLE `+schema+`.gone_table (id int); CREATE TABLE `+schema+`.last (id int);
				CREATE VIEW `+schema+`.kept AS SELECT id FROM `+schema+`.first; CREATE VIEW `+schema+`.gone_view AS SELECT id FROM `+schema+`.first`)
			require.NoError(t, err)
			s := connected(t, raw, db)

			var objects []object
			afterDrop(t, conn, drop, func() {
				objects, err = readAgain(func() ([]object, error) { return s.discoverObjects(context.Background(), db) })
			})
			require.NoError(t, err)
			var names []string
			for _, o := range objects {
				if o.Schema == schema {
					names = append(names, o.Name)
				}
			}
			want := []string{"first", "last", "kept", "gone_view"}
			if name == "a view" {
				want = []string{"first", "last", "kept", "gone_table"}
			}
			assert.ElementsMatch(t, want, names)
		})
	}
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
