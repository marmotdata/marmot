// Package mysql discovers databases and tables from MySQL instances.
package mysql

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	_ "github.com/go-sql-driver/mysql"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "mysql",
		MarmotVersion: ">=0.17.0",
		Name:          "MySQL",
		Description:   "Discover databases and tables from MySQL instances",
		Icon:          "mysql",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(MySQLFields{}, "MySQL",
				"MySQL-specific metadata fields"),
			pluginsdk.AssetSchemaOf(MySQLColumnFields{}, "Column",
				"MySQL column-specific metadata fields"),
			pluginsdk.AssetSchemaOf(MySQLForeignKeyFields{}, "Foreign Key",
				"MySQL foreign key relationship fields"),
		},
	}
}

// Config for MySQL plugin
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	Host     string `json:"host" description:"MySQL server hostname or IP address" validate:"required"`
	Port     int    `json:"port" description:"MySQL server port" default:"3306" validate:"omitempty,min=1,max=65535"`
	User     string `json:"user" description:"Username for authentication. With Cloud SQL, the service account's email up to the @" validate:"required"`
	Password string `json:"password" description:"Password for authentication" sensitive:"true"`
	Database string `json:"database" description:"Database name to connect to" validate:"required"`
	TLS      string `json:"tls" group:"Authentication" description:"TLS configuration (false, true, skip-verify, preferred). Signing in with Marmot's identity needs TLS, so false and preferred become skip-verify" default:"false" validate:"omitempty,oneof=false true skip-verify preferred"`

	// Signing in with Marmot's identity to a database a cloud manages, instead of a password
	AWS *pluginsdk.AWSDatabaseIdentity `json:"aws,omitempty" label:"Amazon RDS" description:"The IAM role to connect to Amazon RDS or Aurora as"`
	GCP *pluginsdk.GCPDatabaseIdentity `json:"gcp,omitempty" label:"Cloud SQL" description:"The service account to connect to Cloud SQL as"`

	IncludeColumns      bool `json:"include_columns" group:"Discovery" description:"Whether to include column information in table metadata" default:"true"`
	IncludeRowCounts    bool `json:"include_row_counts" group:"Advanced" description:"Whether to include approximate row counts" default:"true"`
	DiscoverForeignKeys bool `json:"discover_foreign_keys" group:"Discovery" description:"Whether to discover foreign key relationships" default:"true"`
}

// Example configuration for the plugin
var _ = `
host: "mysql-prod.internal"
port: 3306
user: "marmot_user"
password: "mysql_secure_pass"
database: "ecommerce"
tls: "true"
tags:
  - "mysql"
  - "ecommerce"
`

// assetMRN is the single place a MySQL MRN is built, so assets, foreign keys and query plans agree. The path runs from the database down.
func assetMRN(cfg *Config, assetType string, path ...string) string {
	return cfg.AssetMRN(assetType, "MySQL", path...)
}

type Source struct {
	config *Config
	db     *sql.DB

	// query is the connection data queries share across calls.
	query queryConns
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
// the Source, so concurrent data query calls can each work from their own
// copy rather than one call's config racing another's.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if config.Port == 0 {
		config.Port = 3306
	}
	if config.TLS == "" {
		config.TLS = "false"
	}
	// Bools documented as true default to true only when their key is absent, since Go's zero value cannot tell unset from false.
	if _, ok := rawConfig["include_columns"]; !ok {
		config.IncludeColumns = true
	}
	if _, ok := rawConfig["include_row_counts"]; !ok {
		config.IncludeRowCounts = true
	}
	if _, ok := rawConfig["discover_foreign_keys"]; !ok {
		config.DiscoverForeignKeys = true
	}
	// A password made from a cloud's credentials goes as cleartext inside
	// TLS, so it is never sent without TLS. Cloud database certificates
	// are often from the cloud's own authority, which true would refuse
	// unless the host trusts it.
	if config.federated() && (config.TLS == "false" || config.TLS == "preferred") {
		config.TLS = "skip-verify"
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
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

	if err := s.initConnection(ctx, s.config.Database); err != nil {
		return nil, fmt.Errorf("initializing database connection: %w", err)
	}
	defer s.closeConnection()

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	var notRead []pluginsdk.NotRead

	// The database is an asset in its own right, the way it is for the
	// PostgreSQL, ClickHouse and MongoDB plugins. It is also what an
	// OpenMetadata import already creates for a MySQL service, so leaving
	// it out would strand that asset the day this plugin takes over.
	dbAsset := s.databaseAsset()
	assets = append(assets, dbAsset)

	log.Debug().Str("database", s.config.Database).Msg("Starting table and view discovery")
	objectAssets, err := s.discoverTablesAndViews(ctx, s.config.Database)
	if err != nil {
		return nil, fmt.Errorf("discovering tables: %w", err)
	}
	// One read of the columns serves both the asset schemas and the view lineage parser, which needs them to expand SELECT * and to attribute unqualified names in joins.
	columns, colErr := s.fetchColumns(ctx, s.config.Database)
	if colErr != nil {
		log.Warn().Err(colErr).Str("database", s.config.Database).Msg("Failed to read columns")
		notRead = append(notRead, linksNotRead(objectAssets, "View", "columns of the database "+s.config.Database)...)
	} else if s.config.IncludeColumns {
		attachColumns(objectAssets, columns)
	}

	assets = append(assets, objectAssets...)
	// What is still added to them is to reach the result
	objectAssets = assets[len(assets)-len(objectAssets):]
	for _, objAsset := range objectAssets {
		lineages = append(lineages, pluginsdk.LineageEdge{
			Source: *dbAsset.MRN,
			Target: *objAsset.MRN,
			Type:   "CONTAINS",
		})
	}
	log.Debug().Int("count", len(objectAssets)).Msg("Discovered tables and views")

	if colErr == nil {
		log.Debug().Str("database", s.config.Database).Msg("Starting view column-lineage discovery")
		viewLineages, views, err := s.discoverViewLineage(ctx, s.config.Database, objectAssets, lineageColumns(columns))
		if err != nil {
			log.Warn().Err(err).Str("database", s.config.Database).Msg("Failed to discover view column lineage")
			notRead = append(notRead, linksNotRead(objectAssets, "View", "views of the database "+s.config.Database)...)
		} else {
			lineages = append(lineages, viewLineages...)
			notRead = append(notRead, viewsWithoutSQL(ctx, objectAssets, views)...)
			log.Debug().Int("count", len(viewLineages)).Msg("Discovered view column-lineage edges")
		}
	}

	if s.config.DiscoverForeignKeys {
		log.Debug().Str("database", s.config.Database).Msg("Starting foreign key discovery")
		fkLineages, keys, err := s.discoverForeignKeys(ctx, s.config.Database)
		if err != nil {
			log.Warn().Err(err).Str("database", s.config.Database).Msg("Failed to discover foreign key relationships")
			notRead = append(notRead, linksNotRead(objectAssets, "Table", "foreign keys of the database "+s.config.Database)...)
		} else {
			keys.attach(assets)
			lineages = append(lineages, fkLineages...)
			log.Debug().Int("count", len(fkLineages)).Msg("Discovered foreign key relationships")
		}
	}

	return &pluginsdk.DiscoveryResult{
		Assets:  assets,
		Lineage: lineages,
		NotRead: notRead,
		ZoneBindings: []pluginsdk.ZoneBinding{{
			Provider: "MySQL",
			Host:     strings.ToLower(net.JoinHostPort(s.config.Host, strconv.Itoa(s.config.Port))),
			Zone:     s.config.Zone,
		}},
	}, nil
}

func (s *Source) initConnection(ctx context.Context, database string) error {
	s.closeConnection()

	timeoutCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	db, err := s.config.open(ctx, database)
	if err != nil {
		return fmt.Errorf("opening connection: %w", err)
	}

	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(2 * time.Minute)
	db.SetConnMaxIdleTime(30 * time.Second)

	if err := db.PingContext(timeoutCtx); err != nil {
		db.Close()
		return fmt.Errorf("pinging database: %w", err)
	}

	log.Debug().
		Str("host", s.config.Host).
		Int("port", s.config.Port).
		Str("database", database).
		Msg("Successfully connected to MySQL")

	s.db = db
	return nil
}

func (s *Source) closeConnection() {
	if s.db != nil {
		s.db.Close()
		s.db = nil
	}
}

func (s *Source) discoverTablesAndViews(ctx context.Context, dbName string) ([]pluginsdk.Asset, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := `
		SELECT
			TABLE_SCHEMA as schema_name,
			TABLE_NAME as name,
			TABLE_TYPE as object_type,
			ENGINE as engine,
			TABLE_ROWS as estimated_row_count,
			DATA_LENGTH as data_length,
			INDEX_LENGTH as index_length,
			TABLE_COLLATION as collation,
			CREATE_TIME as created,
			UPDATE_TIME as updated,
			TABLE_COMMENT as description
		FROM information_schema.TABLES
		WHERE TABLE_SCHEMA = ?
		ORDER BY TABLE_SCHEMA, TABLE_NAME
	`

	rows, err := s.db.QueryContext(queryCtx, query, dbName)
	if err != nil {
		return nil, fmt.Errorf("querying tables: %w", err)
	}
	defer rows.Close()

	var assets []pluginsdk.Asset

	for rows.Next() {
		var (
			schemaName    string
			objectName    string
			objectType    string
			engine        sql.NullString
			estimatedRows sql.NullInt64
			dataLength    sql.NullInt64
			indexLength   sql.NullInt64
			collation     sql.NullString
			created       sql.NullTime
			updated       sql.NullTime
			description   sql.NullString
		)

		if err := rows.Scan(
			&schemaName, &objectName, &objectType, &engine, &estimatedRows,
			&dataLength, &indexLength, &collation, &created, &updated,
			&description,
		); err != nil {
			log.Warn().Err(err).Msg("Failed to scan row")
			continue
		}

		log.Debug().
			Str("schema", schemaName).
			Str("name", objectName).
			Str("type", objectType).
			Str("engine", engine.String).
			Msg("Found database object")

		metadata := make(map[string]interface{})
		metadata["host"] = s.config.Host
		metadata["port"] = s.config.Port
		metadata["database"] = dbName
		metadata["schema"] = schemaName
		metadata["table_name"] = objectName
		metadata["created"] = time.Now().Format("2006-01-02 15:04:05")
		metadata["object_type"] = strings.ToLower(objectType)

		if engine.Valid {
			metadata["engine"] = engine.String
		}

		if estimatedRows.Valid && s.config.IncludeRowCounts {
			metadata["row_count"] = estimatedRows.Int64
		}

		if dataLength.Valid {
			metadata["data_length"] = dataLength.Int64
		}

		if indexLength.Valid {
			metadata["index_length"] = indexLength.Int64
		}

		if collation.Valid {
			metadata["collation"] = collation.String
		}

		if created.Valid {
			metadata["created"] = created.Time.Format("2006-01-02 15:04:05")
		}

		if updated.Valid {
			metadata["updated"] = updated.Time.Format("2006-01-02 15:04:05")
		}

		// A view can have no comment. MySQL says "VIEW" there, or what is wrong with one it can't open.
		if strings.Contains(strings.ToUpper(objectType), "VIEW") {
			description = sql.NullString{}
		}

		if description.Valid {
			metadata["comment"] = description.String
		}

		var assetType string

		if strings.Contains(strings.ToUpper(objectType), "VIEW") {
			assetType = "View"
		} else {
			assetType = "Table"
		}

		mrnValue := assetMRN(s.config, assetType, dbName, objectName)

		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		assets = append(assets, pluginsdk.Asset{
			Name:        &objectName,
			MRN:         &mrnValue,
			Type:        assetType,
			Providers:   []string{"MySQL"},
			Description: said(description.String),
			Metadata:    metadata,
			Tags:        processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "MySQL",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		})
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating table rows: %w", err)
	}

	return assets, nil
}

func (s *Source) discoverForeignKeys(ctx context.Context, dbName string) ([]pluginsdk.LineageEdge, tableKeys, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := `
		SELECT
			kcu.TABLE_SCHEMA AS source_schema,
			kcu.TABLE_NAME AS source_table,
			kcu.COLUMN_NAME AS source_column,
			kcu.REFERENCED_TABLE_SCHEMA AS target_schema,
			kcu.REFERENCED_TABLE_NAME AS target_table,
			kcu.REFERENCED_COLUMN_NAME AS target_column,
			kcu.CONSTRAINT_NAME AS constraint_name,
			rc.UPDATE_RULE AS update_rule,
			rc.DELETE_RULE AS delete_rule
		FROM information_schema.KEY_COLUMN_USAGE kcu
		JOIN information_schema.REFERENTIAL_CONSTRAINTS rc
			ON kcu.CONSTRAINT_NAME = rc.CONSTRAINT_NAME
			AND kcu.TABLE_SCHEMA = rc.CONSTRAINT_SCHEMA
			AND kcu.TABLE_NAME = rc.TABLE_NAME
		WHERE kcu.TABLE_SCHEMA = ?
			AND kcu.REFERENCED_TABLE_NAME IS NOT NULL
		ORDER BY kcu.TABLE_NAME, kcu.CONSTRAINT_NAME, kcu.ORDINAL_POSITION
	`

	rows, err := s.db.QueryContext(queryCtx, query, dbName)
	if err != nil {
		return nil, nil, fmt.Errorf("querying foreign keys: %w", err)
	}
	defer rows.Close()

	var lineages []pluginsdk.LineageEdge
	keys := tableKeys{}
	uniqueRelations := make(map[string]struct{})

	for rows.Next() {
		var (
			sourceSchema   string
			sourceTable    string
			sourceColumn   string
			targetSchema   sql.NullString
			targetTable    sql.NullString
			targetColumn   sql.NullString
			constraintName string
			updateRule     string
			deleteRule     string
		)

		if err := rows.Scan(
			&sourceSchema, &sourceTable, &sourceColumn,
			&targetSchema, &targetTable, &targetColumn,
			&constraintName, &updateRule, &deleteRule,
		); err != nil {
			log.Warn().Err(err).Msg("Failed to scan foreign key row")
			continue
		}

		if !targetSchema.Valid || !targetTable.Valid || !targetColumn.Valid {
			continue
		}

		log.Debug().
			Str("source", fmt.Sprintf("%s.%s.%s", sourceSchema, sourceTable, sourceColumn)).
			Str("target", fmt.Sprintf("%s.%s.%s", targetSchema.String, targetTable.String, targetColumn.String)).
			Str("constraint", constraintName).
			Msg("Found foreign key relationship")

		referenced := targetTable.String
		if targetSchema.String != dbName {
			referenced = targetSchema.String + "." + referenced
		}
		sourceMRN := assetMRN(s.config, "Table", dbName, sourceTable)
		keys.add(sourceMRN, constraintName, sourceColumn, referenced, targetColumn.String)

		// A foreign key may reference a table in another database. This run
		// only discovers the configured one, so an edge to it would point at
		// an asset that is never created.
		if targetSchema.String != dbName {
			log.Debug().
				Str("constraint", constraintName).
				Str("references", targetSchema.String+"."+targetTable.String).
				Msg("Skipping foreign key to a table outside the configured database")
			continue
		}

		// Must match the identity the table assets were given above, or the
		// edge points at an MRN that is never created.
		targetMRN := assetMRN(s.config, "Table", dbName, targetTable.String)

		if sourceMRN == targetMRN {
			continue
		}

		relationKey := fmt.Sprintf("%s:%s", sourceMRN, targetMRN)
		if _, exists := uniqueRelations[relationKey]; exists {
			continue
		}
		uniqueRelations[relationKey] = struct{}{}

		lineages = append(lineages, pluginsdk.LineageEdge{
			Source: sourceMRN,
			Target: targetMRN,
			Type:   "FOREIGN_KEY",
		})
	}

	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterating foreign key rows: %w", err)
	}

	return lineages, keys, nil
}

// FetchSampleData implements the DataFetcher interface to retrieve sample data from a MySQL table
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
	table, _ := a.Metadata["table_name"].(string)

	if database == "" {
		return nil, nil, fmt.Errorf("could not determine database from asset metadata")
	}
	if table == "" && a.Name != nil {
		table = *a.Name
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

	//nolint:gosec // G201: inputs sanitized via quoteIdentifier
	query := fmt.Sprintf("SELECT * FROM %s.%s LIMIT 20",
		quoteIdentifier(database),
		quoteIdentifier(table),
	)

	log.Debug().
		Str("database", database).
		Str("table", table).
		Msg("Fetching sample data")

	rows, err := s.db.QueryContext(fetchCtx, query)
	if err != nil {
		return nil, nil, fmt.Errorf("querying table: %w", err)
	}
	defer rows.Close()

	columnNames, err := rows.Columns()
	if err != nil {
		return nil, nil, fmt.Errorf("getting column names: %w", err)
	}

	var dataRows [][]interface{}
	for rows.Next() {
		// Create a slice of interface{} to scan into
		values := make([]interface{}, len(columnNames))
		valuePtrs := make([]interface{}, len(columnNames))
		for i := range columnNames {
			valuePtrs[i] = &values[i]
		}

		if err := rows.Scan(valuePtrs...); err != nil {
			log.Warn().Err(err).Msg("Failed to scan row, skipping")
			continue
		}

		// Convert MySQL-specific types to JSON-friendly formats
		convertedValues := make([]interface{}, len(values))
		for i, val := range values {
			convertedValues[i] = convertMySQLValue(val)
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

// quoteIdentifier wraps an identifier in backticks for MySQL SQL.
func quoteIdentifier(id string) string {
	id = strings.ReplaceAll(id, "\x00", "")
	return "`" + strings.ReplaceAll(id, "`", "``") + "`"
}

// convertMySQLValue converts MySQL-specific types to JSON-friendly formats
func convertMySQLValue(val interface{}) interface{} {
	if val == nil {
		return nil
	}

	switch v := val.(type) {
	case []byte:
		if utf8.Valid(v) {
			return string(v)
		}
		// For actual binary data, convert to hex string
		return fmt.Sprintf("0x%x", v)
	case time.Time:
		// Return time as ISO string
		return v.Format(time.RFC3339)
	default:
		// For other types, return as is
		return val
	}
}

// databaseAsset is the container the discovered tables and views hang
// from. Its MRN matches what an OpenMetadata import produces for the same
// database, so the two land on one asset.
func (s *Source) databaseAsset() pluginsdk.Asset {
	name := s.config.Database
	mrnValue := assetMRN(s.config, "Database", name)

	metadata := map[string]interface{}{
		"host":     s.config.Host,
		"port":     s.config.Port,
		"database": name,
	}

	return pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      "Database",
		Providers: []string{"MySQL"},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(s.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       "MySQL",
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
}

// said returns the description someone wrote in the source, and nil when there is none.
func said(description string) *string {
	if strings.TrimSpace(description) == "" {
		return nil
	}
	return &description
}
