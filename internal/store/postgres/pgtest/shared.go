package pgtest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// copying is what makes a new database a copy. Copying the files of so small a database takes half the time of writing it to the log page by page, which is Postgres's own choice.
func copying(name string) string {
	return " TEMPLATE " + pgx.Identifier{name}.Sanitize() + " STRATEGY FILE_COPY"
}

// sharedName is what the migrated database is called that the tests of every package copy: by what makes it, so a changed migration makes another. It is empty where that can't be told, as for a Setup of a distribution's own or without the source files.
func sharedName() string {
	if len(extra) > 0 {
		return ""
	}
	return sourceName()
}

var sourceName = sync.OnceValue(func() string {
	_, here, _, _ := runtime.Caller(0)
	dir := filepath.Join(filepath.Dir(here), "..")
	files, _ := filepath.Glob(filepath.Join(dir, "migrations", "*.sql"))
	if len(files) == 0 {
		return ""
	}
	sources, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	sum := sha256.New()
	for _, file := range append(files, sources...) {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		content, err := os.ReadFile(file) //nolint:gosec // G304: this package's own source
		if err != nil {
			return ""
		}
		fmt.Fprintf(sum, "%s %d\n", filepath.Base(file), len(content))
		sum.Write(content)
	}
	return "marmot_test_template_" + hex.EncodeToString(sum.Sum(nil)[:4])
})

var shared struct {
	once sync.Once
	err  error
}

func copyOfShared(t *testing.T, name string) *pgxpool.Pool {
	t.Helper()
	if os.Getenv("MARMOT_TEST_POSTGRES_DSN") == "" {
		t.Skip("MARMOT_TEST_POSTGRES_DSN not set")
	}
	shared.once.Do(func() {
		shared.err = onServer(func(ctx context.Context, admin *pgx.Conn) error { return makeShared(ctx, admin, name) })
	})
	if shared.err != nil {
		t.Fatalf("migrating the database every test copies: %v", shared.err)
	}
	return newDB(t, copying(name))
}

// makeShared makes the database that tests copy unless it is there. It stays for the next run, and clearLeft drops it once it is old. It gets its name only when it is whole, so that a process that was killed leaves none half migrated.
func makeShared(ctx context.Context, admin *pgx.Conn, name string) error {
	if _, err := admin.Exec(ctx, `SELECT pg_advisory_lock(hashtext($1))`, name); err != nil {
		return err
	}
	defer func() { _, _ = admin.Exec(ctx, `SELECT pg_advisory_unlock(hashtext($1))`, name) }()
	var there bool
	if err := admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&there); err != nil || there {
		return err
	}
	making := pgx.Identifier{"marmot_test_" + randomHex(4)}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+making); err != nil { //nolint:gosec // G202: the name is a quoted identifier, not input
		return err
	}
	err := migrateNamed(os.Getenv("MARMOT_TEST_POSTGRES_DSN"), strings.Trim(making, `"`))
	if err == nil {
		err = create(ctx, admin, "ALTER DATABASE "+making+" RENAME TO "+pgx.Identifier{name}.Sanitize())
	}
	if err != nil {
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+making+" WITH (FORCE)") //nolint:gosec // G202: as above
	}
	return err
}
