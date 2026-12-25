package timescale

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/rs/zerolog/log"
)

// databaseSize returns the size of one database, nil where the login may not connect to it, and whether the database was dropped after it was listed. Each is asked for on its own, since pg_database_size fails for a dropped one and would take the whole list with it.
func (s *Source) databaseSize(ctx context.Context, name string) (*int64, bool, error) {
	var size *int64
	err := s.pool.QueryRow(ctx, `
		SELECT pg_catalog.pg_database_size(oid) FROM pg_catalog.pg_database
		WHERE datname = $1 AND pg_catalog.has_database_privilege(oid, 'CONNECT')`, name).Scan(&size)
	var refused *pgconn.PgError
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil, false, nil
	case errors.As(err, &refused) && s.isGone(ctx, name):
		return nil, true, nil
	case err != nil:
		return nil, false, fmt.Errorf("reading the size of database %s: %w", name, err)
	}
	return size, false, nil
}

// isGone reports whether the server no longer lists a database. An error on its own doesn't say so: its code differs between PostgreSQL versions, and a connection pooler that refuses a new connection says the same.
func (s *Source) isGone(ctx context.Context, name string) bool {
	var listed bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_catalog.pg_database WHERE datname = $1)`, name).Scan(&listed)
	return err == nil && !listed
}

// droppedMeanwhile returns, by MRN, which of the databases that could not be read are gone. It asks the server for its list again rather than trusting the error, as a connection pooler also says a database doesn't exist when it only isn't set up for it. Where the list can't be read, nothing counts as gone.
func (s *Source) droppedMeanwhile(ctx context.Context, bootstrap string, unread []string) map[string]bool {
	if len(unread) == 0 {
		return nil
	}
	names, err := s.databaseNames(ctx, bootstrap)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to check whether the databases that could not be read still exist")
		return nil
	}
	gone := map[string]bool{}
	for _, name := range unread {
		if !slices.Contains(names, name) {
			log.Info().Str("database", name).Msg("Database was dropped during the run")
			gone[assetMRN(s.config, "Database", name)] = true
		}
	}
	return gone
}

func (s *Source) databaseNames(ctx context.Context, bootstrap string) ([]string, error) {
	if err := s.connect(ctx, bootstrap); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `SELECT datname::text FROM pg_catalog.pg_database`)
	if err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// readAgain repeats a read of the catalog that failed because something it had listed was dropped before it was looked at. The next read no longer lists it. Any other error, and one that doesn't go away, is returned.
func readAgain[T any](read func() (T, error)) (T, error) {
	for tries := 1; ; tries++ {
		out, err := read()
		if tries == 3 || !isDropped(err) {
			return out, err
		}
	}
}

// isDropped reports whether PostgreSQL failed on a relation or schema that is no longer there. Its own lookups say so as an internal error, which has no code of its own and is never translated.
func isDropped(err error) bool {
	var failed *pgconn.PgError
	if !errors.As(err, &failed) {
		return false
	}
	return failed.Code == "42P01" || failed.Code == "3F000" ||
		failed.Code == "XX000" && (strings.HasPrefix(failed.Message, "could not open relation with OID") || strings.HasPrefix(failed.Message, "cache lookup failed"))
}
