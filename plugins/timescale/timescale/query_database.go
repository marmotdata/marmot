package timescale

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// defaultQueryDatabase is where queries run when the config names no database and the server does not point at exactly one.
const defaultQueryDatabase = "postgres"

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

// listQueryDatabases names the databases the user may connect to, without the ones cloud providers keep for themselves.
func listQueryDatabases(ctx context.Context, config *Config) ([]string, error) {
	conn, err := openDatabase(ctx, config, defaultQueryDatabase)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := readCatalog(ctx, conn, `
		SELECT datname::text FROM pg_catalog.pg_database
		WHERE NOT datistemplate AND datallowconn AND pg_catalog.has_database_privilege(oid, 'CONNECT')
		  AND datname NOT IN ('azure_maintenance', 'azure_sys', 'cloudsqladmin', 'rdsadmin')
		ORDER BY datname`)
	if err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	databases, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	return slices.DeleteFunc(databases, func(name string) bool { return slices.Contains(config.ExcludeDatabases, name) }), nil
}

// hasTables reports whether a database holds a table or view the pipeline catalogues. The pipeline's filter is not applied to the fallback, since a query can already be reading a table there that the filter leaves out of the catalog.
func hasTables(ctx context.Context, config *Config, database string) (bool, error) {
	conn, err := openDatabase(ctx, config, database)
	if err != nil {
		return false, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	rows, err := readCatalog(ctx, conn, `
		SELECT c.relname::text
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p', 'v', 'm') AND NOT c.relispartition
		  AND n.nspname <> 'information_schema' AND `+schemaFilterSQL("n.nspname"))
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
	connConfig, err := pgx.ParseConfig(queryURL(config, database))
	if err != nil {
		return nil, fmt.Errorf("parsing connection string: %w", err)
	}
	connConfig.RuntimeParams["application_name"] = "marmot-query"
	conn, err := pgx.ConnectConfig(ctx, connConfig)
	if err != nil {
		return nil, fmt.Errorf("connecting to TimescaleDB: %w", err)
	}
	return conn, nil
}

func queryURL(config *Config, database string) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(config.User, config.Password),
		Host:     net.JoinHostPort(config.Host, strconv.Itoa(config.Port)),
		Path:     "/" + database,
		RawQuery: url.Values{"sslmode": {config.SSLMode}}.Encode(),
	}
	return u.String()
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
