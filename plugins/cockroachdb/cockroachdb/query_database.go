package cockroachdb

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// defaultQueryDatabase is where queries run when the config names no database and the server does not point at exactly one.
const defaultQueryDatabase = "defaultdb"

// queryDefaultTTL is how long the database chosen for a config is kept before the server is looked at again.
const queryDefaultTTL = 10 * time.Minute

// queryDefaults remembers the database chosen for each config that names none, so only the first query of a while looks for it.
type queryDefaults struct {
	mu     sync.Mutex
	chosen map[string]chosenDatabase
}

type chosenDatabase struct {
	name string
	at   time.Time
}

// database returns the remembered choice for a config, or makes one. Only planning makes a new choice when the old one has aged, so a statement always runs in the database it was planned and checked against.
func (q *queryDefaults) database(hash string, planning bool, choose func() (string, error)) (string, error) {
	q.mu.Lock()
	c, ok := q.chosen[hash]
	q.mu.Unlock()
	if ok && (!planning || time.Since(c.at) < queryDefaultTTL) {
		return c.name, nil
	}
	name, err := choose()
	if err != nil {
		return "", err
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.chosen == nil {
		q.chosen = map[string]chosenDatabase{}
	}
	q.chosen[hash] = chosenDatabase{name: name, at: time.Now()}
	return name, nil
}

// queryConfig parses a raw config for a query and settles which database it runs in.
func (s *Source) queryConfig(ctx context.Context, raw pluginsdk.RawConfig, planning bool) (*Config, error) {
	config, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	if config.queryDatabaseSet {
		return config, nil
	}
	config.QueryDatabase, err = s.defaults.database(configHash(config), planning, func() (string, error) {
		ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		name, err := chooseDatabase(defaultQueryDatabase,
			func() ([]string, error) { return listQueryDatabases(ctx, config) },
			func(database string) (bool, error) { return hasTables(ctx, config, database) })
		if err != nil {
			return "", fmt.Errorf("finding the database to query: %w", err)
		}
		log.Debug().Str("host", config.Host).Str("database", name).Msg("Chose the database for data queries")
		return name, nil
	})
	if err != nil {
		return nil, err
	}
	return config, nil
}

// chooseDatabase picks the database queries run in when the config names none. The fallback keeps every pipeline that already queries it working, so it wins when it holds any table. Otherwise it is the only other database with tables, and the fallback again when there are none or several. A database that refuses the user is skipped, as discovery skips it.
func chooseDatabase(fallback string, list func() ([]string, error), hasTables func(database string) (bool, error)) (string, error) {
	if found, err := hasTables(fallback); err != nil && !refusesUser(err) {
		return "", err
	} else if found {
		return fallback, nil
	}
	databases, err := list()
	if err != nil {
		return "", err
	}
	only := ""
	for _, database := range databases {
		if database == fallback {
			continue
		}
		found, err := hasTables(database)
		if err != nil && !refusesUser(err) {
			return "", err
		}
		if !found {
			continue
		}
		if only != "" {
			return fallback, nil
		}
		only = database
	}
	if only == "" {
		return fallback, nil
	}
	return only, nil
}

// refusesUser reports whether the server turned the user away from a database, rather than failing to answer.
func refusesUser(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	// Class 28 is authorisation, 42501 a missing CONNECT privilege, 55000 a database that takes no connections and 3D000 one that is gone.
	return strings.HasPrefix(pgErr.Code, "28") || pgErr.Code == "42501" || pgErr.Code == "55000" || pgErr.Code == "3D000"
}

// listQueryDatabases names the databases discovery reads.
func listQueryDatabases(ctx context.Context, config *Config) ([]string, error) {
	databases, _, err := (&Source{config: config}).listDatabases(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	names := make([]string, len(databases))
	for i, database := range databases {
		names[i] = database.Name
	}
	return names, nil
}

// hasTables reports whether a database holds a table or view the pipeline catalogues. The pipeline's filter is not applied to the fallback, since a query can already be reading a table there that the filter leaves out of the catalog.
func hasTables(ctx context.Context, config *Config, database string) (bool, error) {
	conn, err := openDatabase(ctx, config, database)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := conn.Query(ctx, `
		SELECT c.relname::text
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p', 'f', 'v', 'm') AND n.nspname NOT IN `+systemSchemas)
	if err != nil {
		return false, fmt.Errorf("looking for tables in %s: %w", database, err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return false, fmt.Errorf("looking for tables in %s: %w", database, err)
		}
		if database == defaultQueryDatabase || config.Filter == nil || pluginsdk.ShouldIncludeResource(name, *config.Filter) {
			return true, nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, fmt.Errorf("looking for tables in %s: %w", database, err)
	}
	return false, nil
}

// openDatabase opens one connection to a database, for a single look at its catalog.
func openDatabase(ctx context.Context, config *Config, database string) (*pgx.Conn, error) {
	conn, err := (&Source{config: config}).connect(ctx, database)
	if err != nil {
		return nil, fmt.Errorf("looking at database %s: %w", database, err)
	}
	return conn, nil
}

// explainMissing adds the setting to change to an error about a table, schema or database that is not where the query ran, since the server cannot know the table is in another database.
func explainMissing(err error, database string) error {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return err
	}
	missing := pgErr.Code == "42P01" || pgErr.Code == "3F000" ||
		(pgErr.Code == "0A000" && strings.Contains(pgErr.Message, "cross-database"))
	if !missing {
		return err
	}
	return fmt.Errorf("%w. Queries to this source run in the database %q. If the table is in another database, set Query Database on the pipeline", err, database)
}
