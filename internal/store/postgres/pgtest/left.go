package pgtest

import (
	"context"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	// ownNames matches the names this package gives databases, and no other that starts alike.
	ownNames = `^marmot_test_(template_)?[0-9a-f]{8}$`
	// leftAfter is far longer than any test runs, as a template has no connection while tests copy it.
	leftAfter = 6 * time.Hour
)

var clearing sync.Once

// clearLeft drops, beside the tests and once in each process, the databases of test runs that were killed before they could. What goes wrong is no test's business, and what is not done when this process ends is left to the next.
func clearLeft() {
	clearing.Do(func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
			defer cancel()
			admin, err := pgx.Connect(ctx, os.Getenv("MARMOT_TEST_POSTGRES_DSN"))
			if err != nil {
				return
			}
			defer func() { _ = admin.Close(context.WithoutCancel(ctx)) }()
			dropLeft(ctx, admin, ownNames, leftAfter)
		}()
	})
}

// dropLeft drops the databases with such a name that are older than that and that nobody is connected to. It does nothing while another process is at it.
func dropLeft(ctx context.Context, admin *pgx.Conn, names string, olderThan time.Duration) {
	var ours bool
	if err := admin.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtext($1))`, names).Scan(&ours); err != nil || !ours {
		return
	}
	defer func() { _, _ = admin.Exec(ctx, `SELECT pg_advisory_unlock(hashtext($1))`, names) }()
	// Postgres writes this file as it makes a database and never again. Only a superuser may ask for its date, and for anyone else nothing is dropped.
	rows, err := admin.Query(ctx, `
		SELECT datname FROM pg_database d
		WHERE datname ~ $1 AND NOT EXISTS (SELECT 1 FROM pg_stat_activity a WHERE a.datid = d.oid)
		  AND (pg_stat_file('base/' || d.oid || '/PG_VERSION', true)).modification < NOW() - make_interval(secs => $2)`, names, olderThan.Seconds())
	if err != nil {
		return
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return
	}
	for _, name := range left {
		// Without FORCE, so that one somebody has connected to since stays.
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+pgx.Identifier{name}.Sanitize()) //nolint:gosec // G202: the name is a quoted identifier, not input
	}
}
