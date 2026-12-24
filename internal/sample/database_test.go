package sample

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// testServer is the tests' own server with a name no other test uses. The sample shares it with Marmot's database, which only tests may do.
func testServer(t *testing.T) Server {
	t.Helper()
	dsn := os.Getenv("MARMOT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("MARMOT_TEST_POSTGRES_DSN is not set")
	}
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	s := Server{Host: cfg.Host, Port: int(cfg.Port), User: cfg.User, Password: cfg.Password, name: "tinderlight_" + hex.EncodeToString(b), shares: true}
	t.Cleanup(func() { require.NoError(t, s.Drop(context.Background())) })
	return s
}

// filled is one database with the sample's rows in it, which the tests copy unless they look at how it is filled. Main drops it.
var filled struct {
	once   sync.Once
	server Server
	err    error
}

func fillOnce(s Server) (string, error) {
	filled.once.Do(func() {
		ctx := context.Background()
		b := make([]byte, 6)
		_, _ = rand.Read(b)
		s.name = "tinderlight_filled_" + hex.EncodeToString(b)
		filled.server = s
		if filled.err = s.in(ctx, "postgres", func(conn *pgx.Conn) error { return each(ctx, conn, "CREATE DATABASE "+s.name+" TEMPLATE template0") }); filled.err == nil {
			filled.err = s.in(ctx, s.name, func(conn *pgx.Conn) error { return fill(ctx, conn, time.Now()) })
		}
	})
	return filled.server.name, filled.err
}

func dropFilled() error {
	s, ctx := filled.server, context.Background()
	if s.name == "" {
		return nil
	}
	return s.in(ctx, "postgres", func(conn *pgx.Conn) error { return each(ctx, conn, "DROP DATABASE IF EXISTS "+s.name+" WITH (FORCE)") })
}

// copied is a testServer whose database is a copy of the one filled for all tests.
func copied(t *testing.T) Server {
	t.Helper()
	s := testServer(t)
	var err error
	s.filled, err = fillOnce(s)
	require.NoError(t, err)
	return s
}

func asReader(t *testing.T, s Server, password, database string) (*pgx.Conn, error) {
	t.Helper()
	cfg, err := pgx.ParseConfig(fmt.Sprintf("host=%s port=%d user=%s password=%s dbname=%s sslmode=disable", s.Host, s.Port, s.reader(), password, database))
	require.NoError(t, err)
	conn, err := pgx.ConnectConfig(context.Background(), cfg)
	if err == nil {
		t.Cleanup(func() { closeConn(conn) })
	}
	return conn, err
}

func exists(t *testing.T, s Server) (database, role bool) {
	t.Helper()
	admin, err := s.connect(context.Background(), "postgres")
	require.NoError(t, err)
	defer closeConn(admin)
	require.NoError(t, admin.QueryRow(context.Background(), "SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1), EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $2)", s.database(), s.reader()).Scan(&database, &role))
	return database, role
}

func TestReaderCanOnlyRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, marmot := testServer(t), pgtest.EmptyDB(t)
	password, err := s.make(ctx, marmot, time.Now())
	require.NoError(t, err)
	conn, err := asReader(t, s, password, s.database())
	require.NoError(t, err)
	var n int
	require.NoError(t, conn.QueryRow(ctx, "SELECT count(*) FROM bookings").Scan(&n))
	require.Positive(t, n)

	// The role's own default is read only, but a session may switch that off, so what it may not do is tried with it off.
	_, err = conn.Exec(ctx, "SET default_transaction_read_only = off")
	require.NoError(t, err)
	for _, statement := range []string{
		"DELETE FROM bookings", "UPDATE cinemas SET name = 'x'", "INSERT INTO cinemas VALUES (9, 'x', '2020-01-01')", "TRUNCATE bookings",
		"CREATE TABLE x (a int)", "CREATE TEMP TABLE x (a int)", "CREATE SCHEMA x", "CREATE EXTENSION dblink", "CREATE FUNCTION x() RETURNS int LANGUAGE sql AS 'SELECT 1'",
		"SELECT lo_from_bytea(0, 'x')", "SELECT lo_create(0)", "SELECT lo_creat(-1)", "SELECT lo_import('/etc/passwd')",
		"SELECT pg_export_snapshot()", "SELECT pg_logical_emit_message(false, 'x', 'x')", "SELECT pg_notify('x', 'x')", "SET log_min_messages = 'log'",
		"SELECT pg_read_file('/etc/passwd')", "SELECT pg_ls_dir('.')", "SELECT rolpassword FROM pg_authid", "SELECT pg_reload_conf()",
		"COPY bookings TO '/tmp/x'", "COPY bookings TO PROGRAM 'cat'", "SET temp_file_limit = -1", "SET log_statement = 'all'", "ALTER SYSTEM SET work_mem = '1GB'",
		"CREATE DATABASE x", "CREATE ROLE x", "ALTER ROLE CURRENT_USER SUPERUSER", "ALTER ROLE CURRENT_USER CONNECTION LIMIT -1", "SET ROLE postgres",
	} {
		_, err := conn.Exec(ctx, statement)
		var refused *pgconn.PgError
		require.ErrorAs(t, err, &refused, statement)
		require.Contains(t, []string{"42501", "0A000"}, refused.Code, "%s: %s", statement, refused.Message)
	}
	_, err = conn.Exec(ctx, "SELECT count(DISTINCT md5(g::text) || repeat('x', 900)) FROM generate_series(1, 600000) g")
	var full *pgconn.PgError
	require.ErrorAs(t, err, &full)
	require.Equal(t, "53400", full.Code, "a sort may not fill the disk: %s", full.Message)
}

func TestDropLeavesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, marmot := copied(t), pgtest.EmptyDB(t)
	password, err := s.make(ctx, marmot, time.Now())
	require.NoError(t, err)
	_, err = asReader(t, s, password, s.database())
	require.NoError(t, err)
	require.NoError(t, s.Drop(ctx), "also while someone is reading")
	db, role := exists(t, s)
	require.False(t, db)
	require.False(t, role)
	require.NoError(t, s.Drop(ctx), "a second time")
}

func TestMakeReplacesWhatAnEarlierAttemptLeft(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, marmot := copied(t), pgtest.EmptyDB(t)
	old, err := s.make(ctx, marmot, time.Now())
	require.NoError(t, err)
	password, err := s.make(ctx, marmot, time.Now())
	require.NoError(t, err)
	_, err = asReader(t, s, password, s.database())
	require.NoError(t, err)
	_, err = asReader(t, s, old, s.database())
	require.Error(t, err)
}

func TestTwoMakesAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, marmot := copied(t), pgtest.EmptyDB(t)
	errs := make(chan error, 2)
	for range 2 {
		go func() { _, err := s.make(ctx, marmot, time.Now()); errs <- err }()
	}
	require.NoError(t, <-errs)
	require.NoError(t, <-errs)
	password, err := s.make(ctx, marmot, time.Now())
	require.NoError(t, err)
	_, err = asReader(t, s, password, s.database())
	require.NoError(t, err)
}

func TestDropWhateverTheReaderOwns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := copied(t)
	password, err := s.make(ctx, pgtest.EmptyDB(t), time.Now())
	require.NoError(t, err)
	conn, err := asReader(t, s, password, "postgres")
	require.NoError(t, err)
	require.NoError(t, each(ctx, conn, "SET default_transaction_read_only = off", "SELECT lo_create(0)"))
	require.NoError(t, s.Drop(ctx))
	db, role := exists(t, s)
	require.False(t, db || role)
}

func TestNamesThatBelongToSomethingElse(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, marmot := copied(t), pgtest.EmptyDB(t)
	admin, err := s.connect(ctx, "postgres")
	require.NoError(t, err)
	defer closeConn(admin)
	for make, remove := range map[string]string{
		"CREATE DATABASE " + s.database():      "DROP DATABASE " + s.database(),
		"CREATE ROLE " + s.reader() + " LOGIN": "DROP ROLE " + s.reader(),
	} {
		require.NoError(t, each(ctx, admin, make))
		_, err = s.make(ctx, marmot, time.Now())
		require.ErrorIs(t, err, errTaken)
		require.ErrorIs(t, s.Drop(ctx), errTaken)
		require.NoError(t, each(ctx, admin, remove), "it is still there")
	}
}

func TestMarmotsOwnServerIsRefused(t *testing.T) {
	t.Parallel()
	s := testServer(t)
	s.shares = false
	_, err := s.make(context.Background(), pgtest.EmptyDB(t), time.Now())
	require.ErrorIs(t, err, errShared)
	db, role := exists(t, s)
	require.False(t, db)
	require.False(t, role)
}
