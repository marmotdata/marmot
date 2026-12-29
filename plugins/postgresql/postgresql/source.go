// Package postgresql discovers databases and tables from PostgreSQL
// instances.
package postgresql

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "postgresql",
		MarmotVersion: ">=0.17.0",
		Name:          "PostgreSQL",
		Description:   "Discover databases, schemas, and tables from PostgreSQL instances",
		Icon:          "postgresql",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Tools", "Triggers"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(PostgresFields{}, "Postgres",
				"PostgreSQL-specific metadata fields"),
			pluginsdk.AssetSchemaOf(PostgresColumnFields{}, "Postgres Column",
				"PostgreSQL column-specific metadata fields"),
			pluginsdk.AssetSchemaOf(PostgresForeignKeyFields{}, "Postgres Foreign Key",
				"PostgreSQL foreign key relationship fields"),
		},
	}
}

// Config for PostgreSQL plugin
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	// Connection configuration
	Host     string `json:"host" description:"PostgreSQL server hostname or IP address" validate:"required"`
	Port     int    `json:"port" description:"PostgreSQL server port" default:"5432" validate:"omitempty,min=1,max=65535"`
	User     string `json:"user" description:"Username for authentication. With Cloud SQL, the service account's email without .gserviceaccount.com" validate:"required"`
	Password string `json:"password" description:"Password for authentication" sensitive:"true"`
	SSLMode  string `json:"ssl_mode" group:"Authentication" label:"SSL Mode" description:"SSL mode (disable, require, verify-ca, verify-full). Signing in with Marmot's identity needs at least require, which disable becomes" default:"disable" validate:"omitempty,oneof=disable require verify-ca verify-full"`

	// Signing in with Marmot's identity to a database a cloud manages, instead of a password
	AWS   *pluginsdk.AWSDatabaseIdentity   `json:"aws,omitempty" label:"Amazon RDS" description:"The IAM role to connect to Amazon RDS or Aurora as"`
	GCP   *pluginsdk.GCPDatabaseIdentity   `json:"gcp,omitempty" label:"Cloud SQL" description:"The service account to connect to Cloud SQL as"`
	Azure *pluginsdk.AzureDatabaseIdentity `json:"azure,omitempty" label:"Azure" description:"The app registration or managed identity to connect to Azure Database for PostgreSQL as"`

	// Discovery configuration
	IncludeDatabases     bool `json:"include_databases" group:"Discovery" description:"Whether to discover databases" default:"true"`
	IncludeColumns       bool `json:"include_columns" group:"Discovery" description:"Whether to include column information in table metadata" default:"true"`
	EnableMetrics        bool `json:"enable_metrics" group:"Advanced" description:"Whether to include table metrics" default:"true"`
	DiscoverForeignKeys  bool `json:"discover_foreign_keys" group:"Discovery" description:"Whether to discover foreign key relationships" default:"true"`
	ExcludeSystemSchemas bool `json:"exclude_system_schemas" group:"Discovery" description:"Whether to exclude system schemas (pg_*)" default:"true"`

	// Data query configuration
	QueryDatabase string `json:"query_database" label:"Query Database" description:"Database that data queries run against when this source answers queries. Leave empty to use the only database that holds tables. With tables in several databases, set it, or queries run against postgres."`

	// queryDatabaseSet is whether the config names the query database, which then always wins over the one found on the server.
	queryDatabaseSet bool

	// Tools configuration
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" label:"Tools" description:"What tools may change. Empty allows no changes; reads need no entry."`
}

// Example configuration for the plugin
var _ = `
host: "prod-postgres.company.com"
port: 5432
user: "marmot_reader"
password: "secure_password_123"
ssl_mode: "require"
tags:
  - "postgres"
  - "production"
`

// assetMRN is the single place a PostgreSQL MRN is built, so assets, foreign keys, statistics and query plans agree. The path runs from the database down, with the schema and object following for anything inside a database.
func assetMRN(cfg *Config, assetType string, path ...string) string {
	return cfg.AssetMRN(assetType, "PostgreSQL", path...)
}

// Source represents the PostgreSQL plugin
type Source struct {
	config *Config
	pool   *pgxpool.Pool

	// query is the connection pool data queries share across calls.
	query queryPools
	// defaults is the database queries run in for each config that names none.
	defaults queryDefaults
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}

	if err := pluginsdk.FederateDatabase(rawConfig, config.identities()...); err != nil {
		return nil, err
	}
	if config.federated() && config.Password != "" {
		return nil, pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{
			Field: "password", Message: "signing in with Marmot's identity needs no password; remove it",
		}}}
	}

	s.config = config
	return rawConfig, nil
}

// parseConfig decodes, defaults and validates a raw config without touching
// the Source, so concurrent query calls can each work from their own copy.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if config.Port == 0 {
		config.Port = 5432
	}

	if config.SSLMode == "" {
		config.SSLMode = "disable"
	}
	// A password made from a cloud's credentials is never sent in the clear.
	if config.federated() && config.SSLMode == "disable" {
		config.SSLMode = "require"
	}

	config.queryDatabaseSet = config.QueryDatabase != ""
	if !config.queryDatabaseSet {
		config.QueryDatabase = defaultQueryDatabase
	}

	// Go's zero value for a missing bool is false, so options documented as
	// defaulting to true are switched on here unless the config sets them.
	for key, field := range map[string]*bool{
		"include_databases":      &config.IncludeDatabases,
		"include_columns":        &config.IncludeColumns,
		"enable_metrics":         &config.EnableMetrics,
		"discover_foreign_keys":  &config.DiscoverForeignKeys,
		"exclude_system_schemas": &config.ExcludeSystemSchemas,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := config.Tools.validate(); err != nil {
		return nil, pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: "tools", Message: err.Error()}}}
	}

	return config, nil
}

func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover
	// cannot rely on state set by an earlier Validate call.
	if _, err := s.Validate(pluginConfig); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := s.initConnection(ctx, "postgres"); err != nil {
		return nil, fmt.Errorf("initializing database connection: %w", err)
	}
	defer s.closeConnection()

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	var statistics []pluginsdk.Statistic

	bindings := []pluginsdk.ZoneBinding{{
		Provider: "PostgreSQL",
		Host:     strings.ToLower(net.JoinHostPort(s.config.Host, strconv.Itoa(s.config.Port))),
		Zone:     s.config.Zone,
	}}

	log.Debug().Msg("Starting database discovery")

	databaseAssets, databaseStats, err := s.discoverDatabases(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to discover databases")
		return &pluginsdk.DiscoveryResult{
			Assets:     assets,
			Lineage:    lineages,
			Statistics: statistics,

			ZoneBindings: bindings,
		}, fmt.Errorf("failed to discover databases: %w", err)
	} else {
		assets = append(assets, databaseAssets...)
		statistics = append(statistics, databaseStats...)
		log.Debug().Int("count", len(databaseAssets)).Msg("Discovered databases")
	}
	var unread []unreadDatabase
	for _, dbAsset := range databaseAssets {
		if dbAsset.Type != "Database" {
			continue
		}
		dbName := *dbAsset.Name
		if dbName == "template0" || dbName == "template1" {
			continue
		}
		dbCtx, dbCancel := context.WithTimeout(ctx, 2*time.Minute)
		if err := s.initConnection(dbCtx, dbName); err != nil {
			log.Warn().Err(err).Str("database", dbName).Msg("Failed to connect to database")
			if !keptOut(err) {
				unread = append(unread, unreadDatabase{dbName, whyUnread(err)})
			}
			dbCancel()
			continue
		}
		log.Debug().Str("database", dbName).Msg("Starting table and view discovery")
		objectAssets, err := s.discoverTablesAndViews(dbCtx, dbName)
		if err != nil {
			log.Warn().Err(err).Str("database", dbName).Msg("Failed to discover tables and views")
			unread = append(unread, unreadDatabase{dbName, whyUnread(err)})
		} else {
			assets = append(assets, objectAssets...)
			// What is still added to them is to reach the result
			objectAssets = assets[len(assets)-len(objectAssets):]
			log.Debug().Int("count", len(objectAssets)).Msg("Discovered tables and views")

			// Collect statistics if enabled
			if s.config.EnableMetrics {
				tableStats := s.collectTableStatistics(dbCtx, dbName, objectAssets)
				statistics = append(statistics, tableStats...)
			}

			// Create lineage between database and its tables/views
			for _, objAsset := range objectAssets {
				lineages = append(lineages, pluginsdk.LineageEdge{
					Source: *dbAsset.MRN,
					Target: *objAsset.MRN,
					Type:   "CONTAINS",
				})
			}

			partitions, err := s.discoverPartitions(dbCtx, dbName, objectAssets)
			if err != nil {
				log.Warn().Err(err).Str("database", dbName).Msg("Failed to discover which tables are partitions")
			}
			lineages = append(lineages, partitions...)
		}
		if s.config.DiscoverForeignKeys {
			log.Debug().Str("database", dbName).Msg("Starting foreign key discovery")
			fkLineages, keys, err := s.discoverForeignKeys(dbCtx, dbName)
			if err != nil {
				log.Warn().Err(err).Str("database", dbName).Msg("Failed to discover foreign key relationships")
			} else {
				addForeignKeys(objectAssets, keys)
				lineages = append(lineages, fkLineages...)
				log.Debug().Int("count", len(fkLineages)).Msg("Discovered foreign key relationships")
			}
		}
		log.Debug().Str("database", dbName).Msg("Starting view column-lineage discovery")
		viewLineages, err := s.discoverViewLineage(dbCtx, dbName, objectAssets)
		if err != nil {
			log.Warn().Err(err).Str("database", dbName).Msg("Failed to discover view column lineage")
		} else {
			lineages = append(lineages, viewLineages...)
			log.Debug().Int("count", len(viewLineages)).Msg("Discovered view column-lineage edges")
		}
		dbCancel()
	}
	if gone := s.droppedMeanwhile(ctx, unread); len(gone) > 0 {
		unread = slices.DeleteFunc(unread, func(d unreadDatabase) bool { return gone[assetMRN(s.config, "Database", d.name)] })
		assets = slices.DeleteFunc(assets, func(a pluginsdk.Asset) bool { return gone[*a.MRN] })
		statistics = slices.DeleteFunc(statistics, func(st pluginsdk.Statistic) bool { return gone[st.AssetMRN] })
	}
	return &pluginsdk.DiscoveryResult{
		Assets:     assets,
		Lineage:    lineages,
		Statistics: statistics,
		NotRead:    s.notReadParts(unread),

		ZoneBindings: bindings,
	}, nil
}

// connectTimeout is how long one connection may take to be made. Tests shorten it.
var connectTimeout = 15 * time.Second

func (s *Source) initConnection(ctx context.Context, database string) error {
	s.closeConnection()

	timeoutCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	// Built as a URL rather than formatted, so a password with %, @ or /
	// in it is escaped instead of breaking the parse.
	connURL := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(s.config.User, s.config.Password),
		Host:     net.JoinHostPort(s.config.Host, strconv.Itoa(s.config.Port)),
		Path:     "/" + database,
		RawQuery: url.Values{"sslmode": {s.config.SSLMode}}.Encode(),
	}

	config, err := pgxpool.ParseConfig(connURL.String())
	if err != nil {
		return fmt.Errorf("parsing connection string: %w", err)
	}

	config.MaxConns = 5
	config.MinConns = 1
	config.MaxConnLifetime = 2 * time.Minute
	config.MaxConnIdleTime = 30 * time.Second
	// Closing the pool waits for a connection that is still being made, which knows nothing of the context.
	config.ConnConfig.ConnectTimeout = connectTimeout
	tellErrorFromNoTLS(&config.ConnConfig.Config)

	s.config.signIn(ctx, config)
	config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	config.ConnConfig.RuntimeParams["statement_timeout"] = "30000"

	pool, err := pgxpool.NewWithConfig(timeoutCtx, config)
	if err != nil {
		return fmt.Errorf("creating connection pool: %w", err)
	}

	if err := pool.Ping(timeoutCtx); err != nil {
		pool.Close()
		return fmt.Errorf("pinging database: %w", err)
	}

	log.Debug().
		Str("host", s.config.Host).
		Int("port", s.config.Port).
		Str("database", database).
		Msg("Successfully connected to PostgreSQL")

	s.pool = pool
	return nil
}

func (s *Source) closeConnection() {
	if s.pool != nil {
		s.pool.Close()
		s.pool = nil
	}
}

// discoverDatabases returns one asset per database and each database's size as an asset.size_bytes statistic. Size is a statistic, not metadata, because pg_database_size moves between identical runs and would rewrite the asset every time.
func (s *Source) discoverDatabases(ctx context.Context) ([]pluginsdk.Asset, []pluginsdk.Statistic, error) {
	log.Debug().
		Str("host", s.config.Host).
		Int("port", s.config.Port).
		Msg("Discovering databases")

	query := `
		SELECT
			datname AS database_name,
			pg_catalog.pg_get_userbyid(datdba) AS owner,
			pg_catalog.shobj_description(d.oid, 'pg_database') AS description,
			pg_catalog.pg_encoding_to_char(d.encoding) AS encoding,
			datcollate AS collate,
			datctype AS ctype,
			datistemplate AS is_template,
			datallowconn AS allow_connections,
			datconnlimit AS connection_limit
		FROM
			pg_catalog.pg_database d
		WHERE
			datistemplate = false
		ORDER BY
			datname
	`

	rows, err := readCatalog(ctx, s.pool, query)
	if err != nil {
		return nil, nil, fmt.Errorf("querying databases: %w", err)
	}
	defer rows.Close()

	var assets []pluginsdk.Asset
	var statistics []pluginsdk.Statistic

	for rows.Next() {
		var (
			name            string
			owner           string
			description     sql.NullString
			encoding        string
			collate         string
			ctype           string
			isTemplate      bool
			allowConn       bool
			connectionLimit int
		)

		if err := rows.Scan(
			&name, &owner, &description, &encoding,
			&collate, &ctype, &isTemplate, &allowConn, &connectionLimit,
		); err != nil {
			log.Warn().Err(err).Msg("Failed to scan database row")
			continue
		}

		log.Debug().
			Str("database", name).
			Str("owner", owner).
			Msg("Found database")

		metadata := make(map[string]interface{})
		metadata["host"] = s.config.Host
		metadata["port"] = s.config.Port
		metadata["database"] = name
		metadata["owner"] = owner
		metadata["encoding"] = encoding
		metadata["collate"] = collate
		metadata["ctype"] = ctype
		metadata["is_template"] = isTemplate
		metadata["allow_connections"] = allowConn
		metadata["connection_limit"] = connectionLimit

		if description.Valid {
			metadata["comment"] = description.String
		}

		mrnValue := assetMRN(s.config, "Database", name)

		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		assets = append(assets, pluginsdk.Asset{
			Name:        &name,
			MRN:         &mrnValue,
			Type:        "Database",
			Providers:   []string{"PostgreSQL"},
			Description: written(description.String),
			Metadata:    metadata,
			Tags:        processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "PostgreSQL",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		})
	}

	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterating database rows: %w", err)
	}
	if !s.config.EnableMetrics {
		return assets, nil, nil
	}

	kept := assets[:0]
	for _, a := range assets {
		size, dropped, err := s.databaseSize(ctx, *a.Name)
		if err != nil {
			return nil, nil, err
		}
		if dropped {
			continue
		}
		kept = append(kept, a)
		if size != nil {
			statistics = append(statistics, pluginsdk.Statistic{AssetMRN: *a.MRN, MetricName: "asset.size_bytes", Value: float64(*size)})
		}
	}
	log.Debug().Int("count", len(kept)).Msg("Discovered databases")
	return kept, statistics, nil
}

func (s *Source) discoverTablesAndViews(ctx context.Context, dbName string) ([]pluginsdk.Asset, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := `
        SELECT
            n.nspname AS schema_name,
            c.relname AS name,
            CASE
                WHEN c.relkind IN ('r', 'p') THEN 'table'
                WHEN c.relkind = 'v' THEN 'view'
                WHEN c.relkind = 'm' THEN 'materialized_view'
            END AS object_type,
            pg_catalog.pg_get_userbyid(c.relowner) AS owner,
            CASE WHEN c.relkind <> 'p' THEN c.reltuples END AS estimated_row_count,
            pg_catalog.obj_description(c.oid, 'pg_class') AS description
        FROM
            pg_catalog.pg_class c
            JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
        WHERE
            c.relkind IN ('r', 'p', 'v', 'm')
            AND (n.nspname !~ '^pg_' OR NOT $1)
            AND n.nspname != 'information_schema'
        ORDER BY
            n.nspname, c.relname
    `

	rows, err := readCatalog(queryCtx, s.pool, query, s.config.ExcludeSystemSchemas)
	if err != nil {
		return nil, fmt.Errorf("querying tables: %w", err)
	}
	defer rows.Close()

	var assets []pluginsdk.Asset
	var schemaTables []struct {
		schema string
		table  string
	}

	for rows.Next() {
		var (
			schemaName    string
			objectName    string
			objectType    string
			owner         string
			estimatedRows sql.NullFloat64
			description   sql.NullString
		)

		if err := rows.Scan(
			&schemaName, &objectName, &objectType, &owner, &estimatedRows,
			&description,
		); err != nil {
			log.Warn().Err(err).Msg("Failed to scan row")
			continue
		}

		log.Debug().
			Str("schema", schemaName).
			Str("name", objectName).
			Str("type", objectType).
			Str("owner", owner).
			Msg("Found database object")

		metadata := make(map[string]interface{})
		metadata["host"] = s.config.Host
		metadata["port"] = s.config.Port
		metadata["database"] = dbName
		metadata["schema"] = schemaName
		metadata["table_name"] = objectName
		metadata["owner"] = owner
		metadata["object_type"] = objectType

		if estimatedRows.Valid && s.config.EnableMetrics {
			metadata["row_count"] = int64(estimatedRows.Float64)
		}

		if description.Valid {
			metadata["comment"] = description.String
		}

		if s.config.IncludeColumns {
			schemaTables = append(schemaTables, struct {
				schema string
				table  string
			}{
				schema: schemaName,
				table:  objectName,
			})
		}

		var assetType string

		switch objectType {
		case "table":
			assetType = "Table"
		case "view", "materialized_view":
			assetType = "View"
		default:
			continue
		}

		mrnValue := assetMRN(s.config, assetType, dbName, schemaName, objectName)

		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		assets = append(assets, pluginsdk.Asset{
			Name:        &objectName,
			MRN:         &mrnValue,
			Type:        assetType,
			Providers:   []string{"PostgreSQL"},
			Description: written(description.String),
			Metadata:    metadata,
			Schema:      make(map[string]string),
			Tags:        processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "PostgreSQL",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		})
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating table rows: %w", err)
	}

	if s.config.IncludeColumns && len(schemaTables) > 0 {
		columnInfoMap, err := s.getBulkColumnInfo(ctx, schemaTables)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to get bulk column information")
		} else {
			for i := range assets {
				schemaName, ok := assets[i].Metadata["schema"].(string)
				if !ok {
					continue
				}

				tableName, ok := assets[i].Metadata["table_name"].(string)
				if !ok {
					continue
				}

				key := schemaName + "." + tableName
				if columns, exists := columnInfoMap[key]; exists {
					jsonBytes, err := json.Marshal(columns)
					if err != nil {
						log.Warn().Err(err).Str("table", key).Msg("Failed to marshal columns")
						continue
					}
					assets[i].Schema["columns"] = string(jsonBytes)
				}
			}
		}
	}

	return assets, nil
}

func (s *Source) getBulkColumnInfo(ctx context.Context, schemaTables []struct {
	schema string
	table  string
}) (map[string][]interface{}, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := `
    SELECT
        n.nspname AS schema_name,
        c.relname AS table_name,
        a.attname AS column_name,
        ` + shown(`pg_catalog.format_type(a.atttypid, a.atttypmod)`) + ` AS data_type,
        CASE WHEN a.attnotnull THEN false ELSE true END AS is_nullable,
        ` + shown(`pg_catalog.pg_get_expr(d.adbin, d.adrelid)`) + ` AS column_default,
        CASE WHEN EXISTS (
            SELECT 1 FROM pg_catalog.pg_constraint con
            WHERE con.conrelid = a.attrelid
            AND a.attnum = ANY(con.conkey)
            AND con.contype = 'p'
        ) THEN true ELSE false END AS is_primary_key,
        (SELECT said.description FROM pg_catalog.pg_description said
         WHERE said.objoid = a.attrelid AND said.classoid = 'pg_catalog.pg_class'::regclass AND said.objsubid = a.attnum) AS comment,
        ARRAY(SELECT e.enumlabel::text FROM pg_catalog.pg_enum e WHERE e.enumtypid = a.atttypid ORDER BY e.enumsortorder) AS labels,
        ARRAY(SELECT ` + shown(`pg_catalog.pg_get_constraintdef(con.oid)`) + ` FROM pg_catalog.pg_constraint con
              WHERE con.conrelid = a.attrelid AND con.contype = 'c' AND con.convalidated AND con.conkey = ARRAY[a.attnum]
              -- Under some collations a list with 'a' allows 'A' too, and PostgreSQL checks nothing in a foreign table
              AND NOT EXISTS (SELECT 1 FROM pg_catalog.pg_collation col WHERE col.oid = a.attcollation AND pg_catalog.to_jsonb(col)->>'collisdeterministic' = 'false')
              AND c.relkind <> 'f'
              AND NOT (c.relhassubclass AND EXISTS (
                  WITH RECURSIVE part AS (
                      SELECT i.inhrelid FROM pg_catalog.pg_inherits i WHERE i.inhparent = c.oid
                      UNION
                      SELECT i.inhrelid FROM part JOIN pg_catalog.pg_inherits i ON i.inhparent = part.inhrelid)
                  SELECT 1 FROM part JOIN pg_catalog.pg_class f ON f.oid = part.inhrelid WHERE f.relkind = 'f'))
              ORDER BY con.conname) AS checks
    FROM
        pg_catalog.pg_attribute a
        JOIN pg_catalog.pg_class c ON a.attrelid = c.oid
        JOIN pg_catalog.pg_namespace n ON c.relnamespace = n.oid
        LEFT JOIN pg_catalog.pg_attrdef d ON a.attrelid = d.adrelid AND a.attnum = d.adnum
    WHERE
        a.attnum > 0
        AND NOT a.attisdropped
        AND (n.nspname, c.relname) IN (
    `

	placeholders := make([]string, 0, len(schemaTables))
	params := make([]interface{}, 0, len(schemaTables)*2)

	for i, st := range schemaTables {
		placeholders = append(placeholders, fmt.Sprintf("($%d, $%d)", i*2+1, i*2+2))
		params = append(params, st.schema, st.table)
	}

	query += strings.Join(placeholders, ", ") + ") ORDER BY n.nspname, c.relname, a.attnum"

	rows, err := readCatalog(queryCtx, s.pool, query, params...)
	if err != nil {
		return nil, fmt.Errorf("querying bulk column information: %w", err)
	}
	defer rows.Close()

	result := make(map[string][]interface{})

	for rows.Next() {
		var (
			schemaName    string
			tableName     string
			columnName    string
			dataType      string
			isNullable    bool
			columnDefault sql.NullString
			isPrimaryKey  bool
			comment       sql.NullString
			labels        []string
			checks        []string
		)

		if err := rows.Scan(
			&schemaName, &tableName, &columnName, &dataType, &isNullable,
			&columnDefault, &isPrimaryKey, &comment, &labels, &checks,
		); err != nil {
			log.Warn().Err(err).Msg("Failed to scan column row")
			continue
		}

		key := schemaName + "." + tableName

		column := map[string]interface{}{
			"column_name":    columnName,
			"data_type":      dataType,
			"is_nullable":    isNullable,
			"is_primary_key": isPrimaryKey,
		}

		if columnDefault.Valid {
			column["column_default"] = columnDefault.String
		}

		if comment.Valid {
			column["comment"] = comment.String
		}

		if allowed := allowedValues(columnName, labels, checks); len(allowed) > 0 {
			column["allowed_values"] = allowed
		}

		if _, exists := result[key]; !exists {
			result[key] = make([]interface{}, 0)
		}

		result[key] = append(result[key], column)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating bulk column rows: %w", err)
	}

	return result, nil
}

// discoverForeignKeys reads the database's foreign keys once, as the edges between its tables and as each table's keys by MRN.
func (s *Source) discoverForeignKeys(ctx context.Context, dbName string) ([]pluginsdk.LineageEdge, map[string][]foreignKey, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// pg_constraint rather than information_schema: the information_schema views only show constraints on tables the role owns or holds a privilege other than SELECT on, so a read-only catalog role saw none, and joining them by constraint name and schema mixed up two tables whose foreign keys share a name. A key to a partitioned table also has a copy for each partition, which the server adds; a copy names its original in conparentid, read through JSON since PostgreSQL 10 has no such column.
	query := `
    SELECT
        sn.nspname AS source_schema,
        sc.relname AS source_table,
        tn.nspname AS target_schema,
        tc.relname AS target_table,
        con.conname AS name,
        ARRAY(SELECT a.attname::text FROM pg_catalog.unnest(con.conkey) WITH ORDINALITY AS k(attnum, position)
              JOIN pg_catalog.pg_attribute a ON a.attrelid = con.conrelid AND a.attnum = k.attnum
              ORDER BY k.position) AS source_columns,
        ARRAY(SELECT a.attname::text FROM pg_catalog.unnest(con.confkey) WITH ORDINALITY AS k(attnum, position)
              JOIN pg_catalog.pg_attribute a ON a.attrelid = con.confrelid AND a.attnum = k.attnum
              ORDER BY k.position) AS target_columns,
        EXISTS (SELECT 1 FROM pg_catalog.pg_constraint original
                WHERE original.oid = (pg_catalog.to_jsonb(con)->>'conparentid')::oid AND original.conrelid = con.conrelid) AS is_copy
    FROM
        pg_catalog.pg_constraint con
        JOIN pg_catalog.pg_class sc ON sc.oid = con.conrelid
        JOIN pg_catalog.pg_namespace sn ON sn.oid = sc.relnamespace
        JOIN pg_catalog.pg_class tc ON tc.oid = con.confrelid
        JOIN pg_catalog.pg_namespace tn ON tn.oid = tc.relnamespace
    WHERE
        con.contype = 'f'
        AND (sn.nspname !~ '^pg_' OR NOT $1)
        AND sn.nspname != 'information_schema'
    ORDER BY 1, 2, 3, 4, 5
`

	rows, err := readCatalog(queryCtx, s.pool, query, s.config.ExcludeSystemSchemas)
	if err != nil {
		return nil, nil, fmt.Errorf("querying foreign keys: %w", err)
	}
	defer rows.Close()

	var lineages []pluginsdk.LineageEdge
	keys := map[string][]foreignKey{}
	linked := map[string]bool{}
	for rows.Next() {
		var (
			sourceSchema, sourceTable, targetSchema, targetTable string
			key                                                  foreignKey
			isCopy                                               bool
		)
		if err := rows.Scan(&sourceSchema, &sourceTable, &targetSchema, &targetTable, &key.Name, &key.Columns, &key.ReferencedColumns, &isCopy); err != nil {
			log.Warn().Err(err).Msg("Failed to scan foreign key row")
			continue
		}

		log.Debug().
			Str("source", sourceSchema+"."+sourceTable).
			Str("target", targetSchema+"."+targetTable).
			Msg("Found foreign key relationship")

		// Must match the identity the table assets were given above, or the
		// edge points at an MRN that is never created.
		edge := pluginsdk.LineageEdge{
			Source: assetMRN(s.config, "Table", dbName, sourceSchema, sourceTable),
			Target: assetMRN(s.config, "Table", dbName, targetSchema, targetTable),
			Type:   "FOREIGN_KEY",
		}
		if !isCopy {
			key.ReferencedTable = targetSchema + "." + targetTable
			keys[edge.Source] = append(keys[edge.Source], key)
		}
		// One edge per pair of tables, however many keys link them, and none from a table to itself.
		if pair := edge.Source + " " + edge.Target; edge.Source != edge.Target && !linked[pair] {
			linked[pair] = true
			lineages = append(lineages, edge)
		}
	}

	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterating foreign key rows: %w", err)
	}

	return lineages, keys, nil
}

func (s *Source) collectTableStatistics(ctx context.Context, dbName string, assets []pluginsdk.Asset) []pluginsdk.Statistic {
	var statistics []pluginsdk.Statistic

	query := `
		SELECT
			n.nspname || '.' || c.relname as table_name,
			c.reltuples::bigint as row_count,
			(SELECT pg_catalog.count(*) FROM information_schema.columns
			 WHERE table_schema = n.nspname AND table_name = c.relname) as column_count,
			pg_catalog.pg_total_relation_size(c.oid) as total_size_bytes,
			c.relkind = 'p' as is_partitioned
		FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind IN ('r', 'p')
		  AND n.nspname NOT LIKE 'pg_%'
		  AND n.nspname != 'information_schema'`

	partitioned, err := readAgain(func() (map[string]*partitionedTable, error) { return s.readPartitioned(ctx) })
	if err != nil {
		log.Warn().Err(err).Msg("Failed to read partitions, so partitioned tables have no row count or size")
	}

	rows, err := readCatalog(ctx, s.pool, query)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to collect table statistics")
		return statistics
	}
	defer rows.Close()

	// Key by schema-qualified name to match the stats query's
	// nspname || '.' || relname output.
	assetMap := make(map[string]string)
	for _, a := range assets {
		schemaName, ok := a.Metadata["schema"].(string)
		if !ok {
			continue
		}
		if tableName, ok := a.Metadata["table_name"].(string); ok {
			assetMap[schemaName+"."+tableName] = *a.MRN
		}
	}

	for rows.Next() {
		var tableName string
		var rowCount, columnCount int64
		var size *int64
		var isPartitioned bool

		if err := rows.Scan(&tableName, &rowCount, &columnCount, &size, &isPartitioned); err != nil {
			continue
		}
		// The table was dropped after the query began.
		if size == nil {
			continue
		}
		sizeBytes := *size

		assetMRN, ok := assetMap[tableName]
		if !ok {
			continue
		}

		statistics = append(statistics, pluginsdk.Statistic{
			AssetMRN:   assetMRN,
			MetricName: "asset.column_count",
			Value:      float64(columnCount),
		})
		if isPartitioned {
			held, ok := partitioned[tableName]
			if !ok {
				continue
			}
			rowCount, sizeBytes = held.rows, held.size
		}
		statistics = append(statistics,
			pluginsdk.Statistic{
				AssetMRN:   assetMRN,
				MetricName: "asset.row_count",
				Value:      float64(rowCount),
			},
			pluginsdk.Statistic{
				AssetMRN:   assetMRN,
				MetricName: "asset.size_bytes",
				Value:      float64(sizeBytes),
			},
		)
	}
	if err := rows.Err(); err != nil {
		log.Warn().Err(err).Msg("Failed to read all table statistics")
	}

	return statistics
}

// FetchSampleData implements the DataFetcher interface to retrieve sample data from a PostgreSQL table
func (s *Source) FetchSampleData(ctx context.Context, config pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]interface{}, error) {
	if a == nil || a.Metadata == nil {
		return nil, nil, fmt.Errorf("asset or asset metadata is nil")
	}

	parsedConfig, err := pluginsdk.UnmarshalConfig[Config](config)
	if err != nil {
		return nil, nil, fmt.Errorf("parsing plugin config: %w", err)
	}
	s.config = parsedConfig

	database, _ := a.Metadata["database"].(string)
	schema, _ := a.Metadata["schema"].(string)
	table, _ := a.Metadata["table_name"].(string)

	if database == "" {
		return nil, nil, fmt.Errorf("could not determine database from asset metadata")
	}
	if table == "" && a.Name != nil {
		table = *a.Name
	}
	if schema == "" {
		return nil, nil, fmt.Errorf("could not determine schema from asset metadata")
	}
	if table == "" {
		return nil, nil, fmt.Errorf("could not determine table name from asset metadata")
	}

	fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if err := s.initConnection(fetchCtx, database); err != nil {
		return nil, nil, fmt.Errorf("connecting to database %s: %w", database, err)
	}
	defer s.closeConnection()

	query := fmt.Sprintf(
		"SELECT * FROM %s.%s LIMIT 20",
		pgx.Identifier{schema}.Sanitize(),
		pgx.Identifier{table}.Sanitize(),
	)

	log.Debug().
		Str("database", database).
		Str("schema", schema).
		Str("table", table).
		Msg("Fetching sample data")

	rows, err := s.pool.Query(fetchCtx, query)
	if err != nil {
		return nil, nil, fmt.Errorf("querying table: %w", err)
	}
	defer rows.Close()

	fieldDescriptions := rows.FieldDescriptions()
	columnNames := make([]string, len(fieldDescriptions))
	for i, fd := range fieldDescriptions {
		columnNames[i] = string(fd.Name)
	}

	var dataRows [][]interface{}
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			log.Warn().Err(err).Msg("Failed to scan row, skipping")
			continue
		}

		// Convert pgx-specific types to JSON-friendly formats
		convertedValues := make([]interface{}, len(values))
		for i, val := range values {
			convertedValues[i] = convertPgxValue(val)
		}

		dataRows = append(dataRows, convertedValues)
	}

	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterating rows: %w", err)
	}

	log.Debug().
		Int("columns", len(columnNames)).
		Int("rows", len(dataRows)).
		Msg("Successfully fetched sample data")

	return columnNames, dataRows, nil
}

// convertPgxValue converts PostgreSQL-specific types to JSON-friendly formats
func convertPgxValue(val interface{}) interface{} {
	if val == nil {
		return nil
	}

	switch v := val.(type) {
	case []byte:
		// Convert byte arrays to hex string (for UUIDs, bytea, etc.)
		// Try to parse as UUID first
		if len(v) == 16 {
			// Format as UUID: xxxxxxxx-xxxx-xxxx-xxxx-xxxxxxxxxxxx
			return fmt.Sprintf("%x-%x-%x-%x-%x", v[0:4], v[4:6], v[6:8], v[8:10], v[10:16])
		}
		// For other byte arrays, return as hex string
		return fmt.Sprintf("\\x%x", v)
	case [16]byte:
		// UUID as fixed array
		return fmt.Sprintf("%x-%x-%x-%x-%x", v[0:4], v[4:6], v[6:8], v[8:10], v[10:16])
	case time.Time:
		// Return time as ISO string
		return v.Format(time.RFC3339)
	case map[string]interface{}:
		// JSON/JSONB already comes as map, keep as is
		return v
	case []interface{}:
		// Arrays - convert each element
		converted := make([]interface{}, len(v))
		for i, item := range v {
			converted[i] = convertPgxValue(item)
		}
		return converted
	default:
		// For other types, return as is
		return val
	}
}

// written returns the description someone wrote in the source, and nil when there is none.
func written(description string) *string {
	if strings.TrimSpace(description) == "" {
		return nil
	}
	return &description
}
