// Package pgtest gives database-backed tests a real, fully migrated Postgres.
//
// Each call to TempDB creates a database of its own on the server named by
// MARMOT_TEST_POSTGRES_DSN with every migration applied, and drops it when
// the test ends. A test therefore starts from exactly the schema the server
// would, never sees another test's rows, and packages can run in parallel
// against one server. Databases that a killed test run left are dropped by a
// later one. Without MARMOT_TEST_POSTGRES_DSN the test is skipped.
package pgtest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/store/postgres"
)

// Setup applies migrations to a fresh database. TempDB runs the shared
// migrations and then every Setup passed to RegisterSetup, which is how a
// distribution that ships migrations of its own gets them applied too.
type Setup func(ctx context.Context, pool *pgxpool.Pool) error

var extra []Setup

// RegisterSetup adds a Setup for TempDB to run after the shared migrations.
// Call it from an init function in this package.
func RegisterSetup(s Setup) {
	extra = append(extra, s)
}

// TempDB returns a pool on a temporary database with every migration applied.
// Like t.TempDir, what it hands out belongs to this test alone and is dropped
// when the test ends. The user in MARMOT_TEST_POSTGRES_DSN needs CREATEDB; the
// database the DSN names is only used to issue CREATE DATABASE and DROP
// DATABASE.
func TempDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	if name := sharedName(); name != "" {
		return copyOfShared(t, name)
	}
	if template.on {
		return copyOfTemplate(t)
	}
	pool := EmptyDB(t)
	if err := migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

// template is the database Main has TempDB copy.
var template struct {
	on   bool
	once sync.Once
	name string
	err  error
}

// Main runs a package's tests with the migrations applied once also where TempDB can't share a migrated database with other packages, as with a Setup of a distribution's own. Call it from TestMain in a package with many database tests: os.Exit(pgtest.Main(m)).
func Main(m *testing.M) int {
	template.on = true
	code := m.Run()
	if template.name != "" {
		if err := onServer(func(ctx context.Context, admin *pgx.Conn) error {
			_, err := admin.Exec(ctx, "DROP DATABASE "+pgx.Identifier{template.name}.Sanitize()+" WITH (FORCE)") //nolint:gosec // G202: the name is a quoted identifier, not input
			return err
		}); err != nil {
			fmt.Fprintf(os.Stderr, "dropping database %s: %v\n", template.name, err)
			return max(code, 1)
		}
	}
	return code
}

// Beside has up to n of a package's parallel tests run beside each other, however many processors there are: fewer would have tests that mostly wait do so in turn, and more would use up the server's connections. A -parallel on the command line wins. Call it before Main.
func Beside(n int) {
	fewConnections = true
	flag.Parse()
	given := false
	flag.Visit(func(f *flag.Flag) { given = given || f.Name == "test.parallel" })
	if !given {
		_ = flag.Set("test.parallel", strconv.Itoa(n))
	}
}

func onServer(fn func(ctx context.Context, admin *pgx.Conn) error) error {
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, os.Getenv("MARMOT_TEST_POSTGRES_DSN"))
	if err != nil {
		return err
	}
	defer func() { _ = admin.Close(ctx) }()
	return fn(ctx, admin)
}

func copyOfTemplate(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("MARMOT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("MARMOT_TEST_POSTGRES_DSN not set")
	}
	template.once.Do(func() { template.err = makeTemplate(dsn) })
	if template.err != nil {
		t.Fatalf("migrating the database every test copies: %v", template.err)
	}
	return newDB(t, copying(template.name))
}

func makeTemplate(dsn string) error {
	name := "marmot_test_template_" + randomHex(4)
	if err := onServer(func(ctx context.Context, admin *pgx.Conn) error {
		_, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{name}.Sanitize()) //nolint:gosec // G202: the name is a quoted identifier, not input
		return err
	}); err != nil {
		return err
	}
	template.name = name
	return migrateNamed(dsn, name)
}

func migrateNamed(dsn, name string) error {
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return err
	}
	cfg.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	// Postgres copies a database only while nobody is connected to it.
	defer pool.Close()
	return migrate(ctx, pool)
}

func migrate(ctx context.Context, pool *pgxpool.Pool) error {
	if err := postgres.NewSetup(pool).Initialize(ctx); err != nil {
		return fmt.Errorf("applying migrations: %w", err)
	}
	for _, s := range extra {
		if err := s(ctx, pool); err != nil {
			return fmt.Errorf("applying registered migrations: %w", err)
		}
	}
	return nil
}

// EmptyDB is TempDB without the migrations, for a test of the migrations themselves.
func EmptyDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return newDB(t, "")
}

// poolSize is what a pool may open where there are few processors. By default it is one for each, and then a few tests beside each other use up the 100 connections a server takes. A test that has the server to itself keeps the default, since more connections make a race between them likelier to show.
const poolSize = 4

var fewConnections bool

// open counts the databases tests have now.
var open atomic.Int32

func newDB(t *testing.T, from string) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("MARMOT_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("MARMOT_TEST_POSTGRES_DSN not set")
	}
	ctx := context.Background()

	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connecting to MARMOT_TEST_POSTGRES_DSN: %v", err)
	}

	clearLeft()

	name := "marmot_test_" + randomHex(4)
	ident := pgx.Identifier{name}.Sanitize()
	if err := create(ctx, admin, "CREATE DATABASE "+ident+from); err != nil {
		_ = admin.Close(ctx)
		t.Fatalf("creating database %s: %v", name, err)
	}
	t.Cleanup(func() {
		// FORCE terminates any connection still open on the database. The pool
		// is closed first, so this only matters if a test leaked a connection.
		if _, err := admin.Exec(ctx, "DROP DATABASE "+ident+" WITH (FORCE)"); err != nil { //nolint:gosec // G202: as above
			t.Errorf("dropping database %s: %v", name, err)
		}
		if err := admin.Close(ctx); err != nil {
			t.Errorf("closing the admin connection: %v", err)
		}
	})

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parsing MARMOT_TEST_POSTGRES_DSN: %v", err)
	}
	cfg.ConnConfig.Database = name
	t.Cleanup(func() { open.Add(-1) })
	if open.Add(1) > 1 && fewConnections {
		cfg.MaxConns = poolSize
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connecting to %s: %v", name, err)
	}
	// Registered after the drop so it runs before it: cleanups run last-in,
	// first-out.
	t.Cleanup(pool.Close)

	return pool
}

// patience is how long to wait for whoever is connected to the database being copied.
var patience = time.Minute

// create waits while the database it copies is in use. Nothing here is connected to it any more, but a vacuum by the server itself can be, and on a busy machine for longer than the server waits.
func create(ctx context.Context, admin *pgx.Conn, statement string) error {
	for end := time.Now().Add(patience); ; time.Sleep(100 * time.Millisecond) {
		_, err := admin.Exec(ctx, statement)
		var pg *pgconn.PgError
		if !errors.As(err, &pg) {
			return err
		}
		if name := sharedName(); pg.Code == "3D000" && name != "" {
			// Another process dropped it as one left behind
			if err := makeShared(ctx, admin, name); err != nil {
				return err
			}
		} else if pg.Code != "55006" {
			return err
		}
		if time.Now().After(end) {
			var who string
			_ = admin.QueryRow(ctx, `SELECT COALESCE(string_agg(backend_type || ' ' || COALESCE(state, '') || ' ' || left(query, 80), '; '), 'nobody by now') FROM pg_stat_activity WHERE datname ~ '^marmot_test_template_'`).Scan(&who)
			return fmt.Errorf("%w, connected to it: %s", err, who)
		}
	}
}

// SeedAsset inserts one asset and returns its id. It sets only the columns
// without a default: a test that needs an asset needs a row to hang things
// off, not a realistic one. It is attributed to the admin user the migrations
// create, as an asset the server created would be.
func SeedAsset(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	suffix := randomHex(4)
	var id string
	err := pool.QueryRow(context.Background(), `
		INSERT INTO assets (id, name, mrn, type, created_by)
		SELECT gen_random_uuid()::text, $1, $2, 'Table', id
		  FROM users WHERE username = 'admin'
		RETURNING id`,
		"pgtest_"+suffix, "mrn://table/pgtest/pgtest_"+suffix).Scan(&id)
	if err != nil {
		t.Fatalf("seeding an asset: %v", err)
	}
	return id
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
