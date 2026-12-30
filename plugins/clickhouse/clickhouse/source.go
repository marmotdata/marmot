// Package clickhouse discovers databases, tables, and views from
// ClickHouse instances.
package clickhouse

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/google/uuid"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
	"github.com/shopspring/decimal"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "clickhouse",
		MarmotVersion: ">=0.17.0",
		Name:          "ClickHouse",
		Description:   "Discover databases, tables, and views from ClickHouse instances",
		Icon:          "clickhouse",
		Category:      "database",
		Status:        "experimental",
		// Discover returns a CONTAINS edge for every table it finds, so the
		// manifest has to declare Lineage the way postgresql and mysql do.
		Features:   []string{"Assets", "Lineage"},
		ConfigSpec: pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ClickHouseDatabaseFields{}, "Database",
				"ClickHouse database-specific metadata fields."),
			pluginsdk.AssetSchemaOf(ClickHouseTableFields{}, "Table",
				"ClickHouse table-specific metadata fields."),
			pluginsdk.AssetSchemaOf(ClickHouseColumnFields{}, "Column",
				"ClickHouse column-specific metadata fields."),
		},
	}
}

// Config for ClickHouse plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	Host     string `json:"host" description:"ClickHouse server hostname or IP address" validate:"required"`
	Protocol string `json:"protocol" description:"How to talk to ClickHouse: native, its own TCP protocol, or http, its HTTP interface" default:"native" validate:"omitempty,oneof=native http"`
	Port     int    `json:"port" description:"ClickHouse port; left empty it is 9440 for native and 8443 for http with secure on, and 9000 for native and 8123 for http with secure off" validate:"omitempty,min=1,max=65535"`
	User     string `json:"user" description:"Username for authentication; with a client certificate, the user whose ssl_certificates match the certificate's common name" validate:"required"`
	Password string `json:"password" description:"Password for authentication; leave empty to sign in with a client certificate" sensitive:"true"`
	Database string `json:"database" description:"Default database to connect to" default:"default"`
	Secure   bool   `json:"secure" group:"Authentication" description:"Connect over TLS. On unless set to false, so a server that only speaks plaintext needs secure: false" default:"true"`

	CAFile     string `json:"ca_file,omitempty" file:"true" group:"Authentication" label:"CA file" description:"Path to a PEM file of the CA certificates that signed the server certificate; the system's CAs when empty" show_when:"secure:true"`
	CertFile   string `json:"cert_file,omitempty" file:"true" group:"Authentication" label:"Client certificate file" description:"Path to the PEM client certificate to sign in with, read again on every new connection so renewals need no restart" show_when:"secure:true"`
	KeyFile    string `json:"key_file,omitempty" file:"true" group:"Authentication" label:"Client key file" description:"Path to the PEM private key of the client certificate" show_when:"secure:true"`
	ServerName string `json:"server_name,omitempty" group:"Authentication" label:"TLS server name" description:"Name to expect on the server certificate and send as SNI, when it differs from host" show_when:"secure:true"`

	IncludeDatabases    bool `json:"include_databases" group:"Discovery" description:"Whether to discover databases" default:"true"`
	IncludeColumns      bool `json:"include_columns" group:"Discovery" description:"Whether to include column information in table metadata" default:"true"`
	EnableMetrics       bool `json:"enable_metrics" group:"Advanced" description:"Whether to include table metrics (row counts, sizes)" default:"true"`
	ExcludeSystemTables bool `json:"exclude_system_tables" group:"Discovery" description:"Whether to exclude system tables" default:"true"`
}

// Example configuration for the plugin
var _ = `
host: "clickhouse.company.com"
protocol: native
port: 9000
user: "default"
password: "${CLICKHOUSE_PASSWORD}"
database: "default"
secure: false
include_databases: true
include_columns: true
enable_metrics: true
exclude_system_tables: true
filter:
  include:
    - "^analytics.*"
  exclude:
    - ".*_temp$"
tags:
  - "clickhouse"
  - "analytics"
`

// Source represents the ClickHouse plugin.
type Source struct {
	config *Config
	conn   clickhouse.Conn
	// allow is which per-query settings conn's user may send, worked out when it opens.
	allow settingsAllowance

	// query holds the connections data queries use, kept separate from conn because discovery and queries run concurrently against the same long-lived plugin process.
	query queryConns
}

// Validate validates and normalizes the plugin configuration.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}

	s.config = config
	return rawConfig, nil
}

// parseConfig decodes, defaults and validates a raw config without touching the Source, so concurrent query calls can each work from their own copy rather than the one Validate or Discover last set.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if config.Protocol == "" {
		config.Protocol = protocolNative
	}
	// secure is documented as on, so plaintext is an explicit opt-out: it defaults to true only when its key is absent, since Go's zero value cannot tell unset from false. It is set before the port, whose default depends on it.
	if _, ok := rawConfig["secure"]; !ok {
		config.Secure = true
	}
	if config.Port == 0 {
		config.Port = defaultPort(config.Protocol, config.Secure)
	}

	if config.Database == "" {
		config.Database = "default"
	}
	// Discovery switches documented as true default to true only when their key is absent, since Go's zero value cannot tell unset from false.
	for key, field := range map[string]*bool{
		"include_databases":     &config.IncludeDatabases,
		"include_columns":       &config.IncludeColumns,
		"enable_metrics":        &config.EnableMetrics,
		"exclude_system_tables": &config.ExcludeSystemTables,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := checkConnection(config); err != nil {
		return nil, err
	}

	return config, nil
}

// Discover discovers ClickHouse databases, tables, and views.
func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover
	// cannot rely on state set by an earlier Validate call.
	if _, err := s.Validate(pluginConfig); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	if err := s.initConnection(ctx); err != nil {
		return nil, fmt.Errorf("initializing database connection: %w", err)
	}
	defer s.closeConnection()
	ctx = s.allow.apply(ctx, false, 0)

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	var statistics []pluginsdk.Statistic

	log.Debug().Msg("Starting ClickHouse discovery")

	databases, err := s.discoverDatabases(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering databases: %w", err)
	}
	assets = append(assets, databases...)
	log.Debug().Int("count", len(databases)).Msg("Discovered databases")

	var unread []unreadDatabase
	for _, dbAsset := range databases {
		if dbAsset.Type != "Database" {
			continue
		}
		dbName := *dbAsset.Name

		tableAssets, sizes, err := s.discoverTables(ctx, dbName)
		if err != nil {
			log.Warn().Err(err).Str("database", dbName).Msg("Failed to discover tables")
			unread = append(unread, unreadDatabase{dbName, whyUnread(err)})
			continue
		}
		assets = append(assets, tableAssets...)
		log.Debug().Str("database", dbName).Int("count", len(tableAssets)).Msg("Discovered tables")

		if s.config.EnableMetrics {
			tableStats := s.collectTableStatistics(ctx, dbName, tableAssets, sizes)
			statistics = append(statistics, tableStats...)
		}

		for _, tableAsset := range tableAssets {
			lineages = append(lineages, pluginsdk.LineageEdge{
				Source: *dbAsset.MRN,
				Target: *tableAsset.MRN,
				Type:   "CONTAINS",
			})
		}
	}

	log.Info().
		Int("assets", len(assets)).
		Int("lineages", len(lineages)).
		Int("statistics", len(statistics)).
		Msg("ClickHouse discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:     assets,
		Lineage:    lineages,
		Statistics: statistics,
		NotRead:    s.notReadParts(unread),
		ZoneBindings: []pluginsdk.ZoneBinding{{
			Provider: "ClickHouse",
			Host:     strings.ToLower(net.JoinHostPort(s.config.Host, strconv.Itoa(s.config.Port))),
			Zone:     s.config.Zone,
		}},
	}, nil
}

// assetMRN is the single place a ClickHouse MRN is built, so assets, statistics and query plans agree. The path runs from the database down.
func assetMRN(cfg *Config, assetType string, path ...string) string {
	return cfg.AssetMRN(assetType, "ClickHouse", path...)
}

func (s *Source) initConnection(ctx context.Context) error {
	s.closeConnection()

	conn, allow, err := openConn(ctx, s.config)
	if err != nil {
		return err
	}

	log.Debug().
		Str("host", s.config.Host).
		Int("port", s.config.Port).
		Str("protocol", s.config.Protocol).
		Str("database", s.config.Database).
		Msg("Successfully connected to ClickHouse")

	s.conn = conn
	s.allow = allow
	return nil
}

func (s *Source) closeConnection() {
	if s.conn != nil {
		s.conn.Close()
		s.conn = nil
	}
}

func (s *Source) discoverDatabases(ctx context.Context) ([]pluginsdk.Asset, error) {
	query := `
		SELECT
			name,
			engine,
			comment
		FROM system.databases
		WHERE name NOT IN ('system', 'information_schema', 'INFORMATION_SCHEMA')
		ORDER BY name
	`

	rows, err := s.conn.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("querying databases: %w", err)
	}
	defer rows.Close()

	var assets []pluginsdk.Asset

	for rows.Next() {
		var name, engine, comment string
		if err := rows.Scan(&name, &engine, &comment); err != nil {
			return nil, fmt.Errorf("reading a database: %w", err)
		}

		metadata := map[string]interface{}{
			"host":     s.config.Host,
			"port":     s.config.Port,
			"database": name,
			"engine":   engine,
		}

		if comment != "" {
			metadata["comment"] = comment
		}

		mrnValue := assetMRN(s.config, "Database", name)
		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		assets = append(assets, pluginsdk.Asset{
			Name:      &name,
			MRN:       &mrnValue,
			Type:      "Database",
			Providers: []string{"ClickHouse"},
			Metadata:  metadata,
			Tags:      processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "ClickHouse",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		})
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating database rows: %w", err)
	}

	return assets, nil
}

// discoverTables returns one asset per table and view, and the bytes each table takes by its MRN. A size is no metadata, because it moves as ClickHouse merges parts and would rewrite the asset every time.
func (s *Source) discoverTables(ctx context.Context, dbName string) ([]pluginsdk.Asset, map[string]int64, error) {
	query := `
		SELECT
			name,
			engine,
			total_rows,
			total_bytes,
			comment,
			create_table_query
		FROM system.tables
		WHERE database = ?
	`

	if s.config.ExcludeSystemTables {
		query += ` AND NOT startsWith(name, '.')`
	}

	query += ` ORDER BY name`

	rows, err := s.conn.Query(ctx, query, dbName)
	if err != nil {
		return nil, nil, fmt.Errorf("querying tables: %w", err)
	}
	defer rows.Close()

	var assets []pluginsdk.Asset
	var tableNames []string
	sizes := map[string]int64{}

	for rows.Next() {
		var name, engine, comment, createQuery string
		var totalRows, totalBytes sql.NullInt64

		if err := rows.Scan(&name, &engine, &totalRows, &totalBytes, &comment, &createQuery); err != nil {
			return nil, nil, fmt.Errorf("reading a table: %w", err)
		}

		assetType := "Table"
		if engine == "View" || engine == "MaterializedView" {
			assetType = "View"
		}

		metadata := map[string]interface{}{
			"host":       s.config.Host,
			"port":       s.config.Port,
			"database":   dbName,
			"table_name": name,
			"engine":     engine,
		}

		if totalRows.Valid {
			metadata["row_count"] = totalRows.Int64
		}
		if comment != "" {
			metadata["comment"] = comment
		}

		tableNames = append(tableNames, name)

		mrnValue := assetMRN(s.config, assetType, dbName, name)
		if totalBytes.Valid {
			sizes[mrnValue] = totalBytes.Int64
		}
		processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

		a := pluginsdk.Asset{
			Name:      &name,
			MRN:       &mrnValue,
			Type:      assetType,
			Providers: []string{"ClickHouse"},
			Metadata:  metadata,
			Tags:      processedTags,
			Sources: []pluginsdk.AssetSource{{
				Name:       "ClickHouse",
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		}

		// Earlier releases had no zone, so the old MRN only differs once one is set.
		if previous := mrn.New(assetType, "ClickHouse", dbName+"."+name); previous != mrnValue {
			a.PreviousMRNs = []string{previous}
		}

		if createQuery != "" {
			lang := "sql"
			a.Query = &createQuery
			a.QueryLanguage = &lang
		}

		assets = append(assets, a)
	}

	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterating table rows: %w", err)
	}

	if s.config.IncludeColumns && len(tableNames) > 0 {
		columnMap, err := s.getColumnsForTables(ctx, dbName, tableNames)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to get column information")
		} else {
			for i := range assets {
				tableName := *assets[i].Name
				if columns, exists := columnMap[tableName]; exists {
					jsonBytes, err := json.Marshal(columns)
					if err != nil {
						log.Warn().Err(err).Str("table", tableName).Msg("Failed to marshal columns")
						continue
					}
					if assets[i].Schema == nil {
						assets[i].Schema = make(map[string]string)
					}
					assets[i].Schema["columns"] = string(jsonBytes)
				}
			}
		}
	}

	return assets, sizes, nil
}

func (s *Source) getColumnsForTables(ctx context.Context, dbName string, tableNames []string) (map[string][]map[string]interface{}, error) {
	query := `
		SELECT
			table,
			name,
			type,
			default_kind,
			default_expression,
			comment,
			is_in_primary_key,
			is_in_sorting_key
		FROM system.columns
		WHERE database = ?
		ORDER BY table, position
	`

	rows, err := s.conn.Query(ctx, query, dbName)
	if err != nil {
		return nil, fmt.Errorf("querying columns: %w", err)
	}
	defer rows.Close()

	tableSet := make(map[string]bool)
	for _, name := range tableNames {
		tableSet[name] = true
	}

	result := make(map[string][]map[string]interface{})

	for rows.Next() {
		var tableName, columnName, dataType, defaultKind, defaultExpr, comment string
		var isPrimaryKey, isSortingKey uint8

		if err := rows.Scan(&tableName, &columnName, &dataType, &defaultKind, &defaultExpr, &comment, &isPrimaryKey, &isSortingKey); err != nil {
			log.Warn().Err(err).Msg("Failed to scan column row")
			continue
		}

		if !tableSet[tableName] {
			continue
		}

		column := map[string]interface{}{
			"column_name":    columnName,
			"data_type":      dataType,
			"is_primary_key": isPrimaryKey == 1,
			"is_sorting_key": isSortingKey == 1,
		}

		if defaultKind != "" {
			column["default_kind"] = defaultKind
			column["default_expression"] = defaultExpr
		}
		if comment != "" {
			column["comment"] = comment
		}

		result[tableName] = append(result[tableName], column)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating column rows: %w", err)
	}

	return result, nil
}

func (s *Source) collectTableStatistics(ctx context.Context, dbName string, assets []pluginsdk.Asset, sizes map[string]int64) []pluginsdk.Statistic {
	var statistics []pluginsdk.Statistic

	for _, a := range assets {
		if a.Type != "Table" {
			continue
		}

		if rowCount, ok := a.Metadata["row_count"].(int64); ok {
			statistics = append(statistics, pluginsdk.Statistic{
				AssetMRN:   *a.MRN,
				MetricName: "asset.row_count",
				Value:      float64(rowCount),
			})
		}

		if sizeBytes, ok := sizes[*a.MRN]; ok {
			statistics = append(statistics, pluginsdk.Statistic{
				AssetMRN:   *a.MRN,
				MetricName: "asset.size_bytes",
				Value:      float64(sizeBytes),
			})
		}

		if raw, ok := a.Schema["columns"]; ok {
			var columns []map[string]interface{}
			if err := json.Unmarshal([]byte(raw), &columns); err == nil {
				statistics = append(statistics, pluginsdk.Statistic{
					AssetMRN:   *a.MRN,
					MetricName: "asset.column_count",
					Value:      float64(len(columns)),
				})
			}
		}
	}

	return statistics
}

// FetchSampleData implements the DataFetcher interface to retrieve sample data from a ClickHouse table.
func (s *Source) FetchSampleData(ctx context.Context, config pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]interface{}, error) {
	if a == nil || a.Metadata == nil {
		return nil, nil, fmt.Errorf("asset or asset metadata is nil")
	}

	parsedConfig, err := parseConfig(config)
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

	if err := s.initConnection(fetchCtx); err != nil {
		return nil, nil, fmt.Errorf("connecting to ClickHouse: %w", err)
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
		Msg("Fetching sample data from ClickHouse")

	rows, err := s.conn.Query(s.allow.apply(fetchCtx, true, 20), query)
	if err != nil {
		return nil, nil, fmt.Errorf("querying table: %w", err)
	}
	defer rows.Close()

	colTypes := rows.ColumnTypes()

	columnNames := make([]string, len(colTypes))
	for i, ct := range colTypes {
		columnNames[i] = ct.Name()
	}

	var dataRows [][]interface{}
	for rows.Next() {
		scanPtrs := make([]reflect.Value, len(colTypes))
		scanDests := make([]interface{}, len(colTypes))
		for i, ct := range colTypes {
			ptr := reflect.New(ct.ScanType())
			scanPtrs[i] = ptr
			scanDests[i] = ptr.Interface()
		}

		if err := scanRow(rows, scanDests); err != nil {
			log.Warn().Err(err).Msg("Failed to scan row, skipping")
			continue
		}

		converted := make([]interface{}, len(colTypes))
		for i, ptr := range scanPtrs {
			converted[i] = convertClickHouseValue(ptr.Elem().Interface())
		}
		dataRows = append(dataRows, converted)
	}

	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("iterating rows: %w", err)
	}

	log.Debug().
		Int("columns", len(columnNames)).
		Int("rows", len(dataRows)).
		Msg("Successfully fetched sample data from ClickHouse")

	return columnNames, dataRows, nil
}

// convertClickHouseValue converts ClickHouse-specific types to JSON-friendly formats. Nullable columns scan into a pointer, so a nil pointer becomes nil and a non-nil one is converted by its pointee's own case below.
func convertClickHouseValue(val interface{}) interface{} {
	if val == nil {
		return nil
	}
	if rv := reflect.ValueOf(val); rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return nil
		}
		return convertClickHouseValue(rv.Elem().Interface())
	}
	switch v := val.(type) {
	case []byte:
		return fmt.Sprintf("0x%x", v)
	case time.Time:
		return v.Format(time.RFC3339)
	case decimal.Decimal:
		return v.String()
	case uuid.UUID:
		return v.String()
	case net.IP:
		return v.String()
	default:
		return val
	}
}

// quoteIdentifier wraps an identifier in backticks for ClickHouse SQL.
func quoteIdentifier(id string) string {
	id = strings.ReplaceAll(id, "\x00", "")
	return "`" + strings.ReplaceAll(id, "`", "``") + "`"
}
