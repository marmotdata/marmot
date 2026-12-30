package postgres

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/tern/v2/migrate"
	"github.com/rs/zerolog/log"
)

const (
	// migrationLock is held by the one server that migrates.
	migrationLock = int64(4417206935186023)
	// ternLock is the lock tern takes itself, which is all that a release without migrationLock takes.
	ternLock = int64(9628173550095224)
	lockPoll = 250 * time.Millisecond
	// lockRetries bounds how often a migration that waited too long for a lock is tried again.
	lockRetries   = 5
	pgDeadlock    = "40P01"
	pgLockTimeout = "55P03"
)

// lockMigrations waits until this server is the only one migrating and returns what gives that up again.
//
// It asks over and over rather than waiting inside Postgres, because CREATE INDEX CONCURRENTLY waits for every statement that began before it, and one waiting for the lock of the server that builds the index is a deadlock. The lock belongs to an open transaction on a connection of its own: a pooler in transaction mode keeps such a connection in one piece, Postgres frees the lock when the server holding it dies, and an idle transaction holds no snapshot that an index build would wait for.
func lockMigrations(ctx context.Context, cfg *pgx.ConnConfig) (func(), error) {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("connecting: %w", err)
	}
	release := func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		// Rolled back first, so a pooler can hand the server's side of the connection on.
		_, _ = conn.Exec(closeCtx, "ROLLBACK")
		_ = conn.Close(closeCtx)
	}
	err = poll(ctx, func() (bool, error) {
		if _, err := conn.Exec(ctx, "BEGIN"); err != nil {
			return false, err
		}
		var got bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", migrationLock).Scan(&got); err != nil {
			return false, err
		}
		if !got {
			_, err := conn.Exec(ctx, "ROLLBACK")
			return false, err
		}
		// The transaction sits idle for as long as the migrations take. Not every version of Postgres has every setting.
		_, err := conn.Exec(ctx, `SELECT set_config(name, '0', true) FROM pg_settings WHERE name IN ('idle_in_transaction_session_timeout', 'transaction_timeout')`)
		return err == nil, err
	})
	if err != nil {
		release()
		return nil, err
	}
	return release, nil
}

// waitForTern waits until no server of an earlier release is migrating. The lock is asked for and given back in one statement.
//
// Behind a pooler in transaction mode tern may take its lock on one connection and give it back on another, which leaves it with a connection that does nothing. Such a lock is given back when it is this connection's own, and otherwise its connection is ended: the pooler opens a new one. A server that migrates never pauses this long between two statements.
func waitForTern(ctx context.Context, conn *pgx.Conn) error {
	const held = ` FROM pg_locks l JOIN pg_stat_activity a USING (pid)
		WHERE l.locktype = 'advisory' AND l.granted AND a.datname = current_database() AND l.database = a.datid
		  AND l.objsubid = 1 AND (l.classid::bigint << 32 | l.objid::bigint) = $1 AND `
	return poll(ctx, func() (free bool, err error) {
		if _, err := conn.Exec(ctx, "SELECT pg_advisory_unlock($1)"+held+"a.pid = pg_backend_pid()", ternLock); err != nil {
			return false, err
		}
		err = conn.QueryRow(ctx, "SELECT pg_try_advisory_xact_lock($1)", ternLock).Scan(&free)
		if free || err != nil {
			return free, err
		}
		_, err = conn.Exec(ctx, "SELECT pg_terminate_backend(a.pid)"+held+"a.pid <> pg_backend_pid() AND a.state = 'idle' AND a.state_change < now() - interval '1 second'", ternLock)
		return false, err
	})
}

func poll(ctx context.Context, try func() (bool, error)) error {
	for waited := false; ; waited = true {
		ok, err := try()
		if ok || err != nil {
			return err
		}
		if !waited {
			log.Info().Msg("Another Marmot is migrating the database, waiting for it")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// migrated reports whether the schema already is where this release's migrations end, or beyond. It takes no lock, so a start with nothing to do waits for nobody.
func migrated(ctx context.Context, conn *pgx.Conn, migrations fs.FS) (bool, error) {
	paths, err := migrate.FindMigrations(migrations)
	if err != nil {
		return false, fmt.Errorf("listing migrations: %w", err)
	}
	var exists bool
	if err := conn.QueryRow(ctx, "SELECT to_regclass($1) IS NOT NULL", versionTable).Scan(&exists); err != nil || !exists {
		return false, err
	}
	var version int32
	err = conn.QueryRow(ctx, "SELECT version FROM "+versionTable).Scan(&version)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil || int(version) < len(paths) {
		return false, err
	}
	logVersion(version, len(paths))
	return true, nil
}

// newMigrator is migrate.NewMigrator in a transaction, so a pooler sends its lock, the unlock and everything between to the same connection.
func newMigrator(ctx context.Context, conn *pgx.Conn) (*migrate.Migrator, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	m, err := migrate.NewMigrator(ctx, conn, versionTable)
	if err != nil {
		return nil, err
	}
	return m, tx.Commit(ctx)
}

var concurrentIndex = regexp.MustCompile(`(?i)CREATE\s+(?:UNIQUE\s+)?INDEX\s+CONCURRENTLY\s+IF\s+NOT\s+EXISTS\s+(\w+)`)

// dropHalfBuiltIndexes drops the indexes that the migrations still to run build concurrently and that an attempt cut short left invalid. IF NOT EXISTS would take one for finished, and it would never be used.
func dropHalfBuiltIndexes(ctx context.Context, conn *pgx.Conn, pending []*migrate.Migration) error {
	names := []string{}
	for _, m := range pending {
		for _, match := range concurrentIndex.FindAllStringSubmatch(m.UpSQL, -1) {
			names = append(names, match[1])
		}
	}
	if len(names) == 0 {
		return nil
	}
	rows, err := conn.Query(ctx, `
		SELECT c.relname FROM pg_index i JOIN pg_class c ON c.oid = i.indexrelid
		WHERE NOT i.indisvalid AND c.relnamespace = 'public'::regnamespace AND c.relname = ANY($1)`, names)
	if err != nil {
		return err
	}
	broken, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, name := range broken {
		log.Info().Str("index", name).Msg("Dropping an index whose build was cut short, to build it again")
		if _, err := conn.Exec(ctx, "DROP INDEX CONCURRENTLY IF EXISTS "+pgx.Identifier{"public", name}.Sanitize()); err != nil {
			return err
		}
	}
	return nil
}

func lostLock(err error) bool {
	var pgErr *pgconn.PgError
	return timedOut(err) || errors.As(err, &pgErr) && pgErr.Code == pgDeadlock
}

func timedOut(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == pgLockTimeout
}
