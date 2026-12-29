package postgres

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/tern/v2/migrate"
	"github.com/rs/zerolog/log"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

const versionTable = "public.schema_version"

// firstPassword is the hash of the password that migration 2 gives the first administrator, which the docs have named since the first release.
const firstPassword = `'$2a$10$x1SOwsT4cwN5NFOnZMri3Ox2RKpdPa/zA8UHUzsFw0X5BHjHVZK22', true` //nolint:gosec // G101: public since the first release

// SetupOpenKey is the system_secrets row that a new database gets when it has no first password. Its created_at is when the database was made, by the database's clock.
const SetupOpenKey = "setup_open"

type Setup struct {
	db              *pgxpool.Pool
	noFirstPassword bool
	firstHash       func() (string, error)
}

func NewSetup(db *pgxpool.Pool) *Setup {
	return &Setup{db: db}
}

// WithoutFirstPassword has a database that is still empty made without a password for its first administrator. One with a schema is left as it is.
func (s *Setup) WithoutFirstPassword() *Setup {
	s.noFirstPassword = true
	return s
}

// WithFirstPassword has a database that is still empty made with a password somebody chose, whose bcrypt hash is asked for only then.
func (s *Setup) WithFirstPassword(hash func() (string, error)) *Setup {
	s.firstHash = hash
	return s
}

// Initialize brings the schema up to date. Any number of servers may call it at once, also next to one of an earlier release: one migrates and the others find the work done.
func (s *Setup) Initialize(ctx context.Context) error {
	migrations, err := fs.Sub(migrationsFS, "migrations")
	if err != nil {
		return fmt.Errorf("creating migrations sub filesystem: %w", err)
	}
	if done, err := s.migrated(ctx, migrations); done || err != nil {
		return err
	}

	unlock, err := lockMigrations(ctx, s.db.Config().ConnConfig)
	if err != nil {
		return fmt.Errorf("waiting to migrate: %w", err)
	}
	defer unlock()

	for timeouts := 0; ; {
		if done, err := s.migrated(ctx, migrations); done || err != nil {
			return err
		}
		err := s.migrate(ctx, migrations)
		if err == nil || !lostLock(err) {
			return err
		}
		// An earlier release waits for the lock inside Postgres, so building an index next to one that starts is a deadlock. Losing it lets that server go on, so it is tried again however often that happens. A transaction left open is another matter.
		if timedOut(err) {
			if timeouts++; timeouts > lockRetries {
				return s.whoHolds(ctx, err)
			}
		}
		log.Warn().Err(err).Msg("Migrating met another server's work, trying again")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// whoHolds says in plain words why a migration never got its lock. Postgres doesn't name who was in the way, so it names the transaction that has held a table for longest.
func (s *Setup) whoHolds(ctx context.Context, lost error) error {
	var pid int32
	var seconds int64
	err := s.db.QueryRow(ctx, `
		SELECT a.pid, extract(epoch FROM clock_timestamp() - a.xact_start)::bigint
		  FROM pg_stat_activity a
		 WHERE a.datname = current_database() AND a.pid <> pg_backend_pid() AND a.xact_start IS NOT NULL
		   AND EXISTS (SELECT 1 FROM pg_locks l JOIN pg_class c ON c.oid = l.relation
		                WHERE l.pid = a.pid AND l.granted AND l.locktype = 'relation' AND c.relkind IN ('r', 'p') AND c.relnamespace = 'public'::regnamespace)
		 ORDER BY a.xact_start LIMIT 1`).Scan(&pid, &seconds)
	if err != nil {
		return fmt.Errorf("another session holds a table that the upgrade needs, start Marmot again once it has finished: %w", lost)
	}
	return fmt.Errorf("another session holds a table that the upgrade needs, most likely the one with pid %d, whose transaction has been open for %s. Start Marmot again once it has finished or been ended: %w", pid, time.Duration(seconds)*time.Second, lost)
}

// LogNotice is a connection's OnNotice. It logs what a migration says of its work with RAISE INFO and leaves out Postgres's own notices, such as of a table that exists already.
func LogNotice(_ *pgconn.PgConn, n *pgconn.Notice) {
	if n.SeverityUnlocalized == "INFO" {
		log.Info().Msg(n.Message)
	}
}

func (s *Setup) migrated(ctx context.Context, migrations fs.FS) (done bool, err error) {
	err = s.db.AcquireFunc(ctx, func(conn *pgxpool.Conn) error {
		done, err = migrated(ctx, conn.Conn(), migrations)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("getting current version: %w", err)
	}
	return done, nil
}

func (s *Setup) migrate(ctx context.Context, migrations fs.FS) (err error) {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquiring connection: %w", err)
	}
	defer func() {
		if err != nil {
			// It may still hold tern's lock, which must not go back to the pool.
			_ = conn.Conn().Close(context.WithoutCancel(ctx))
		}
		conn.Release()
	}()

	if err := waitForTern(ctx, conn.Conn()); err != nil {
		return fmt.Errorf("waiting for an earlier release to migrate: %w", err)
	}
	migrator, err := newMigrator(ctx, conn.Conn())
	if err != nil {
		return fmt.Errorf("creating migrator: %w", err)
	}

	migrator.OnStart = func(sequence int32, name, direction, sql string) {
		log.Info().
			Int32("sequence", sequence).
			Str("name", name).
			Str("direction", direction).
			Msg("Running migration")
	}

	if err := migrator.LoadMigrations(migrations); err != nil {
		return fmt.Errorf("loading migrations: %w", err)
	}

	if err := s.seedVersionFromLegacy(ctx, conn.Conn(), migrator); err != nil {
		return fmt.Errorf("seeding version from legacy table: %w", err)
	}

	current, err := migrator.GetCurrentVersion(ctx)
	if err != nil {
		return fmt.Errorf("getting current version: %w", err)
	}
	if current < 2 {
		if err := s.setFirstPassword(migrator.Migrations[1]); err != nil {
			return err
		}
	}
	if known := len(migrator.Migrations); int(current) < known {
		if err := dropHalfBuiltIndexes(ctx, conn.Conn(), migrator.Migrations[max(current, 0):]); err != nil {
			return fmt.Errorf("dropping half-built indexes: %w", err)
		}
		if err := migrator.Migrate(ctx); err != nil {
			return fmt.Errorf("running migrations: %w", err)
		}
		// The work is done, so a lock that a pooler left behind is only worth a moment: the next upgrade clears it otherwise.
		tidyCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		if err := waitForTern(tidyCtx, conn.Conn()); err != nil {
			log.Debug().Err(err).Msg("The migration lock is still held")
		}
		cancel()
		if current, err = migrator.GetCurrentVersion(ctx); err != nil {
			return fmt.Errorf("getting current version: %w", err)
		}
	}
	logVersion(current, len(migrator.Migrations))
	return nil
}

// setFirstPassword changes the password in the migration that makes the first administrator, so that there is no moment with a known one.
func (s *Setup) setFirstPassword(create *migrate.Migration) error {
	password := firstPassword
	switch {
	case s.firstHash != nil:
		hash, err := s.firstHash()
		if err != nil {
			return err
		}
		// Nobody has to change a password that was chosen for this Marmot.
		password = "'" + hash + "', false"
	case s.noFirstPassword:
		password = "NULL, true"
		// In the migration that only a new database runs, so no restart or upgrade writes it again.
		create.UpSQL += "\nINSERT INTO system_secrets (key, value) VALUES ('" + SetupOpenKey + "', '');\n"
	}
	if !strings.Contains(create.UpSQL, firstPassword) {
		return errors.New("migration 2 does not set the first password")
	}
	create.UpSQL = strings.Replace(create.UpSQL, firstPassword, password, 1)
	return nil
}

// logVersion says where the schema stands against the migrations this release knows.
//
// A schema ahead of them means a newer release has already run against this
// database: this one is a rollback, or an old pod restarting mid-upgrade.
// Migrations only ever add to the schema, and CI runs the previous release
// against each one, so carry on rather than refuse to start and turn every
// rollback into a crash loop.
func logVersion(current int32, known int) {
	if int(current) > known {
		log.Warn().Int32("version", current).Int("known", known).Msg("Database schema is ahead of this release, not migrating")
		return
	}
	log.Info().Int32("version", current).Msg("Database schema is up to date")
}

// seedVersionFromLegacy checks for the old schema_migrations table, parses the highest
// applied version number, and seeds tern's schema_version table so already-applied
// migrations are not re-run.
func (s *Setup) seedVersionFromLegacy(ctx context.Context, conn *pgx.Conn, migrator *migrate.Migrator) error {
	var exists bool
	err := conn.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT FROM information_schema.tables
			WHERE table_schema = 'public'
			AND table_name = 'schema_migrations'
		)
	`).Scan(&exists)
	if err != nil {
		return fmt.Errorf("checking for legacy table: %w", err)
	}
	if !exists {
		return nil
	}

	currentVersion, err := migrator.GetCurrentVersion(ctx)
	if err != nil {
		return fmt.Errorf("getting current tern version: %w", err)
	}
	if currentVersion > 0 {
		return nil
	}

	rows, err := conn.Query(ctx, "SELECT version FROM schema_migrations")
	if err != nil {
		return fmt.Errorf("querying legacy migrations: %w", err)
	}
	defer rows.Close()

	var maxVersion int32
	for rows.Next() {
		var versionStr string
		if err := rows.Scan(&versionStr); err != nil {
			return fmt.Errorf("scanning version: %w", err)
		}

		numStr := versionStr
		if idx := strings.Index(versionStr, "_"); idx > 0 {
			numStr = versionStr[:idx]
		}
		numStr = strings.TrimLeft(numStr, "0")
		if numStr == "" {
			numStr = "0"
		}

		num, err := strconv.ParseInt(numStr, 10, 32)
		if err != nil {
			return fmt.Errorf("parsing version number from %q: %w", versionStr, err)
		}
		if int32(num) > maxVersion {
			maxVersion = int32(num)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterating legacy migrations: %w", err)
	}

	if maxVersion == 0 {
		return nil
	}

	log.Info().
		Int32("version", maxVersion).
		Msg("Seeding tern schema_version from legacy schema_migrations table")

	_, err = conn.Exec(ctx, fmt.Sprintf("UPDATE %s SET version=$1", versionTable), maxVersion)
	if err != nil {
		return fmt.Errorf("updating tern version: %w", err)
	}

	_, err = conn.Exec(ctx, "ALTER TABLE schema_migrations RENAME TO schema_migrations_legacy")
	if err != nil {
		return fmt.Errorf("renaming legacy table: %w", err)
	}

	log.Info().Msg("Legacy schema_migrations table renamed to schema_migrations_legacy")
	return nil
}
