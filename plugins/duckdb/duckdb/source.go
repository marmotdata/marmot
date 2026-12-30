// Package duckdb discovers schemas, tables, views and foreign key
// relationships from DuckDB database files.
package duckdb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	duckdb "github.com/duckdb/duckdb-go/v2"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/filesource"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// Config for the DuckDB plugin.
type Config struct {
	pluginsdk.BaseConfig         `json:",inline"`
	*filesource.FileSourceConfig `json:",inline"`

	Path string `json:"path" description:"Path to the DuckDB database file (local path, s3://bucket/key or git::url)" validate:"required"`

	IncludeColumns       bool `json:"include_columns" group:"Discovery" description:"Whether to include column information in table metadata" default:"true"`
	EnableMetrics        bool `json:"enable_metrics" group:"Advanced" description:"Whether to include table metrics (row counts and sizes)" default:"true"`
	DiscoverForeignKeys  bool `json:"discover_foreign_keys" group:"Discovery" description:"Whether to discover foreign key relationships" default:"true"`
	ExcludeSystemSchemas bool `json:"exclude_system_schemas" group:"Discovery" description:"Whether to exclude system schemas (information_schema, pg_catalog)" default:"true"`
}

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "duckdb",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeFile,
		Name:          "DuckDB",
		Description:   "Discover schemas, tables, views and foreign key relationships from DuckDB database files",
		Icon:          "duckdb",
		Category:      "database",
		Status:        "experimental",
		// Discover returns CONTAINS edges for schemas and DEPENDS_ON edges
		// for foreign keys, so the manifest declares Lineage.
		Features:   []string{"Assets", "Lineage"},
		ConfigSpec: pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(DuckDBFields{}, "DuckDB",
				"The metadata fields DuckDB emits for table and view assets."),
			pluginsdk.AssetSchemaOf(DuckDBColumnFields{}, "Column",
				"The per-column fields embedded in an asset's schema."),
			pluginsdk.AssetSchemaOf(DuckDBForeignKeyFields{}, "Foreign Key",
				"The fields of a discovered foreign key relationship."),
		},
	}
}

// Source represents the DuckDB plugin.
type Source struct {
	config *Config
	db     *sql.DB

	// database is DuckDB's catalog name for the file being discovered, taken from the configured path before a remote file is swapped for its local copy.
	database string

	// query caches the connections ExecuteQuery and PlanQuery open, one per source config, independently of the config Discover last validated.
	query queryConns
}

// Validate validates and normalises the plugin configuration.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}

	// Default bool fields that should be true unless explicitly set to false
	if _, ok := rawConfig["include_columns"]; !ok {
		config.IncludeColumns = true
	}
	if _, ok := rawConfig["enable_metrics"]; !ok {
		config.EnableMetrics = true
	}
	if _, ok := rawConfig["discover_foreign_keys"]; !ok {
		config.DiscoverForeignKeys = true
	}
	if _, ok := rawConfig["exclude_system_schemas"]; !ok {
		config.ExcludeSystemSchemas = true
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	s.config = config
	return rawConfig, nil
}

// Discover discovers DuckDB tables, views and foreign key relationships.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	localPath, cleanup, err := filesource.ResolveFilePath(ctx, s.config.FileSourceConfig, s.config.Path)
	if err != nil {
		return nil, fmt.Errorf("resolving file path: %w", err)
	}
	defer cleanup()

	origPath := s.config.Path
	s.database = databaseName(origPath)
	s.config.Path = localPath
	defer func() { s.config.Path = origPath }()

	if err := s.initConnection(ctx); err != nil {
		return nil, fmt.Errorf("initialising database connection: %w", err)
	}
	defer s.closeConnection()

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	var statistics []pluginsdk.Statistic

	log.Debug().Str("path", s.config.Path).Msg("Starting DuckDB discovery")

	var notRead []pluginsdk.NotRead
	tableAssets, err := s.discoverTablesAndViews(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering tables and views: %w", err)
	}
	assets = append(assets, tableAssets...)
	log.Debug().Int("count", len(tableAssets)).Msg("Discovered tables and views")

	if s.config.EnableMetrics {
		tableStats := s.collectTableStatistics(ctx, tableAssets)
		statistics = append(statistics, tableStats...)
	}

	if s.config.DiscoverForeignKeys {
		log.Debug().Msg("Starting foreign key discovery")
		fkLineages, keys, err := s.discoverForeignKeys(ctx)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to discover foreign key relationships")
			notRead = linksNotRead(tableAssets, "Table", "foreign keys")
		} else {
			keys.attach(assets)
			lineages = append(lineages, fkLineages...)
			log.Debug().Int("count", len(fkLineages)).Msg("Discovered foreign key relationships")
		}
	}

	log.Info().
		Int("assets", len(assets)).
		Int("lineages", len(lineages)).
		Int("statistics", len(statistics)).
		Msg("DuckDB discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:     assets,
		Lineage:    lineages,
		Statistics: statistics,
		NotRead:    notRead,
	}, nil
}

// readOnlyDSN builds the DSN both discovery and the query path open a DuckDB file with. access_mode=read_only is the hard boundary a statement cannot lift; enable_external_access=false additionally blocks file and network table functions, ATTACH, COPY and extension loading, and autoinstall_known_extensions/autoload_known_extensions=false stop an extension loading itself as a side effect of calling an unrecognised function. lock_configuration=true, applied last, stops a statement from turning any of the above back on with its own SET. DuckDB caches at most one open database per file path within a process and refuses a second connection that asks for different settings while the first is still open, so discovery and the query path must agree on this DSN byte for byte; readOnlyDSN is the single place it is built so the two can never drift apart.
func readOnlyDSN(path string) string {
	return path +
		"?access_mode=read_only" +
		"&enable_external_access=false" +
		"&autoinstall_known_extensions=false" +
		"&autoload_known_extensions=false" +
		"&lock_configuration=true"
}

// openReadOnly opens a file with readOnlyDSN. The driver takes what follows a ? for settings, so a path with one is refused. It loses the settings after a #, so a file with that in its path is opened through a link with a plain name.
func openReadOnly(path string) (*sql.DB, error) {
	if strings.Contains(path, "?") {
		return nil, errors.New("DuckDB cannot open a file with a ? in its path: rename it, or leave out the settings after the path")
	}
	if !strings.Contains(path, "#") {
		return sql.Open("duckdb", readOnlyDSN(path))
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "marmot-duckdb-")
	if err != nil {
		return nil, err
	}
	link := filepath.Join(dir, strings.ReplaceAll(filepath.Base(path), "#", "_"))
	// Changes not yet in the file stand beside it, and DuckDB looks for them beside the link
	for _, suffix := range []string{"", ".wal"} {
		if err := os.Symlink(path+suffix, link+suffix); err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
	}
	connector, err := duckdb.NewConnector(readOnlyDSN(link), nil)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	return sql.OpenDB(&linked{Connector: connector, dir: dir}), nil
}

// linked is an open database with the directory of its link, where DuckDB also puts what does not fit in memory. Both go when it is closed.
type linked struct {
	*duckdb.Connector
	dir string
}

func (l *linked) Close() error {
	return errors.Join(l.Connector.Close(), os.RemoveAll(l.dir))
}

func (s *Source) initConnection(ctx context.Context) error {
	s.closeConnection()

	db, err := openReadOnly(s.config.Path)
	if err != nil {
		return fmt.Errorf("opening database: %w", err)
	}

	db.SetMaxOpenConns(1)

	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return fmt.Errorf("pinging database: %w", err)
	}

	log.Debug().
		Str("path", s.config.Path).
		Msg("Successfully connected to DuckDB")

	s.db = db
	return nil
}

func (s *Source) closeConnection() {
	if s.db != nil {
		s.db.Close()
		s.db = nil
	}
}

func (s *Source) discoverTablesAndViews(ctx context.Context) ([]pluginsdk.Asset, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := `
		SELECT
			table_schema,
			table_name,
			table_type
		FROM information_schema.tables
		WHERE 1=1
	`

	if s.config.ExcludeSystemSchemas {
		query += ` AND table_schema NOT IN ('information_schema', 'pg_catalog')`
	}

	query += ` ORDER BY table_schema, table_name`

	rows, err := s.db.QueryContext(queryCtx, query)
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
		var schemaName, tableName, tableType string

		if err := rows.Scan(&schemaName, &tableName, &tableType); err != nil {
			log.Warn().Err(err).Msg("Failed to scan table row")
			continue
		}

		log.Debug().
			Str("schema", schemaName).
			Str("name", tableName).
			Str("type", tableType).
			Msg("Found database object")

		var assetType string
		switch tableType {
		case "BASE TABLE":
			assetType = "Table"
		case "VIEW":
			assetType = "View"
		default:
			continue
		}

		metadata := map[string]interface{}{
			"path":        s.config.Path,
			"schema":      schemaName,
			"table_name":  tableName,
			"object_type": tableType,
		}

		mrnValue := s.tableMRN(assetType, schemaName, tableName)
		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		a := pluginsdk.Asset{
			Name:      &tableName,
			MRN:       &mrnValue,
			Type:      assetType,
			Providers: []string{"DuckDB"},
			Metadata:  metadata,
			Schema:    make(map[string]string),
			Tags:      processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "DuckDB",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
			// Earlier releases left the database out of the MRN.
			PreviousMRNs: []string{mrn.New(assetType, "DuckDB", assetName(schemaName, tableName))},
		}

		schemaTables = append(schemaTables, struct {
			schema string
			table  string
		}{
			schema: schemaName,
			table:  tableName,
		})

		assets = append(assets, a)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating table rows: %w", err)
	}

	if s.config.IncludeColumns && len(schemaTables) > 0 {
		columnInfoMap, err := s.getBulkColumnInfo(ctx, schemaTables)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to get column information")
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
			table_schema,
			table_name,
			column_name,
			data_type,
			is_nullable,
			column_default,
			ordinal_position
		FROM information_schema.columns
		WHERE 1=1
	`

	if s.config.ExcludeSystemSchemas {
		query += ` AND table_schema NOT IN ('information_schema', 'pg_catalog')`
	}

	query += ` ORDER BY table_schema, table_name, ordinal_position`

	rows, err := s.db.QueryContext(queryCtx, query)
	if err != nil {
		return nil, fmt.Errorf("querying columns: %w", err)
	}
	defer rows.Close()

	tableSet := make(map[string]bool)
	for _, st := range schemaTables {
		tableSet[st.schema+"."+st.table] = true
	}

	result := make(map[string][]interface{})

	for rows.Next() {
		var (
			schemaName    string
			tableName     string
			columnName    string
			dataType      string
			isNullable    string
			columnDefault sql.NullString
			ordinalPos    int
		)

		if err := rows.Scan(
			&schemaName, &tableName, &columnName, &dataType,
			&isNullable, &columnDefault, &ordinalPos,
		); err != nil {
			log.Warn().Err(err).Msg("Failed to scan column row")
			continue
		}

		key := schemaName + "." + tableName
		if !tableSet[key] {
			continue
		}

		column := map[string]interface{}{
			"column_name": columnName,
			"data_type":   dataType,
			"is_nullable": isNullable == "YES",
		}

		if columnDefault.Valid {
			column["column_default"] = columnDefault.String
		}

		result[key] = append(result[key], column)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating column rows: %w", err)
	}

	return result, nil
}

func (s *Source) discoverForeignKeys(ctx context.Context) ([]pluginsdk.LineageEdge, tableKeys, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// DuckDB makes a key's name from its table's and columns' names, so two keys can share one, and information_schema tells them apart by nothing else. A key never leaves its schema.
	query := `
		SELECT schema_name, table_name, constraint_name, constraint_column_names, referenced_table, referenced_column_names
		FROM duckdb_constraints()
		WHERE constraint_type = 'FOREIGN KEY'
	`

	if s.config.ExcludeSystemSchemas {
		query += ` AND schema_name NOT IN ('information_schema', 'pg_catalog')`
	}

	query += ` ORDER BY schema_name, table_name, constraint_name, constraint_index`

	rows, err := s.db.QueryContext(queryCtx, query)
	if err != nil {
		return nil, nil, fmt.Errorf("querying foreign keys: %w", err)
	}
	defer rows.Close()

	var lineages []pluginsdk.LineageEdge
	keys := tableKeys{}
	uniqueRelations := make(map[string]struct{})

	for rows.Next() {
		var (
			schema, sourceTable, targetTable string
			key                              tableKey
			columns, targetColumns           duckdb.Composite[[]string]
		)

		if err := rows.Scan(&schema, &sourceTable, &key.Name, &columns, &targetTable, &targetColumns); err != nil {
			log.Warn().Err(err).Msg("Failed to scan foreign key row")
			continue
		}
		key.Columns, key.ReferencedColumns = columns.Get(), targetColumns.Get()
		key.ReferencedTable = schema + "." + targetTable

		log.Debug().
			Str("source", schema+"."+sourceTable).
			Str("target", key.ReferencedTable).
			Str("constraint", key.Name).
			Msg("Found foreign key relationship")

		sourceMRN := s.tableMRN("Table", schema, sourceTable)
		targetMRN := s.tableMRN("Table", schema, targetTable)
		keys[sourceMRN] = append(keys[sourceMRN], key)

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

func (s *Source) collectTableStatistics(ctx context.Context, assets []pluginsdk.Asset) []pluginsdk.Statistic {
	var statistics []pluginsdk.Statistic

	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := `
		SELECT
			schema_name,
			table_name,
			estimated_size,
			column_count
		FROM duckdb_tables()
	`

	rows, err := s.db.QueryContext(queryCtx, query)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to collect table statistics")
		return statistics
	}
	defer rows.Close()

	assetMap := make(map[string]string)
	for _, a := range assets {
		schemaName, _ := a.Metadata["schema"].(string)
		tableName, _ := a.Metadata["table_name"].(string)
		key := schemaName + "." + tableName
		assetMap[key] = *a.MRN
	}

	for rows.Next() {
		var schemaName, tableName string
		var estimatedSize, columnCount int64

		if err := rows.Scan(&schemaName, &tableName, &estimatedSize, &columnCount); err != nil {
			continue
		}

		key := schemaName + "." + tableName
		assetMRN, ok := assetMap[key]
		if !ok {
			continue
		}

		statistics = append(statistics,
			pluginsdk.Statistic{
				AssetMRN:   assetMRN,
				MetricName: "asset.size_bytes",
				Value:      float64(estimatedSize),
			},
			pluginsdk.Statistic{
				AssetMRN:   assetMRN,
				MetricName: "asset.column_count",
				Value:      float64(columnCount),
			},
		)
	}

	return statistics
}

// assetName is the schema.table form earlier releases used in MRNs, kept to build the previous MRN of an asset.
func assetName(schema, table string) string {
	return fmt.Sprintf("%s.%s", schema, table)
}

// databaseName is DuckDB's catalog name for a database file: the file name without its directory, query string or extension. A path may be a local file, an S3 key or a Git URL, and the same file always gives the same name.
func databaseName(filePath string) string {
	if i := strings.IndexByte(filePath, '?'); i >= 0 {
		filePath = filePath[:i]
	}
	base := path.Base(strings.ReplaceAll(filePath, `\`, "/"))
	return strings.TrimSuffix(base, path.Ext(base))
}

// assetMRN is the single place a DuckDB MRN is built. The asset pass, the foreign key pass and the query planner all go through it so they can never drift into addressing the same table differently. The path runs database, schema, table.
func assetMRN(cfg *Config, database, assetType, schema, table string) string {
	return cfg.AssetMRN(assetType, "DuckDB", database, schema, table)
}

func (s *Source) tableMRN(assetType, schema, table string) string {
	return assetMRN(s.config, s.database, assetType, schema, table)
}
