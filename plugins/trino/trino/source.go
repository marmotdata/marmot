// Package trino discovers catalogs, schemas, tables, and views from
// Trino clusters, with optional AI enrichment.
package trino

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
	trinoclient "github.com/trinodb/trino-go-client/trino"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "trino",
		MarmotVersion: ">=0.17.0",
		Name:          "Trino",
		Description:   "Discover catalogs, schemas, and tables from Trino clusters",
		Icon:          "trino",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		Federates:     true,
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(TrinoCatalogFields{}, "Catalog",
				"Trino catalog metadata fields"),
			pluginsdk.AssetSchemaOf(TrinoSchemaFields{}, "Schema",
				"Trino schema metadata fields"),
			pluginsdk.AssetSchemaOf(TrinoTableFields{}, "Table",
				"Trino table/view metadata fields"),
			pluginsdk.AssetSchemaOf(TrinoColumnFields{}, "Column",
				"Trino column metadata fields"),
		},
	}
}

// Config for Trino plugin
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	// Connection
	Host        string `json:"host" validate:"required" description:"Trino coordinator hostname"`
	Port        int    `json:"port" validate:"omitempty,min=1,max=65535" description:"Trino coordinator port; left empty it is 8443 with secure on and 8080 with secure off"`
	User        string `json:"user" validate:"required" description:"Username for authentication"`
	Password    string `json:"password,omitempty" sensitive:"true" description:"Password; it is sent over HTTPS only, so it needs secure on"`
	Secure      bool   `json:"secure,omitempty" group:"Authentication" default:"true" description:"Use HTTPS"`
	SSLCertPath string `json:"ssl_cert_path,omitempty" group:"Authentication" label:"SSL Cert Path" description:"Path to TLS certificate file"`
	AccessToken string `json:"access_token,omitempty" group:"Authentication" sensitive:"true" description:"JWT bearer token"`

	// Scope
	CatalogMap      map[string]CatalogMapping `json:"catalog_map,omitempty" group:"Discovery" label:"Catalog Map" description:"Maps a catalog name to the native system it reads, as {zone, database}. A mapped catalog's tables get the MRN the native plugin gives them so both discover one asset; an unmapped catalog's tables stay Trino's own assets"`
	Catalog         string                    `json:"catalog,omitempty" group:"Discovery" description:"Specific catalog to discover (all if empty)"`
	ExcludeCatalogs []string                  `json:"exclude_catalogs,omitempty" group:"Discovery" default:"[\"system\",\"jmx\"]" description:"Catalogs to skip"`

	// Discovery options
	IncludeCatalogs bool `json:"include_catalogs" group:"Discovery" default:"true" description:"Create catalog-level assets"`
	IncludeColumns  bool `json:"include_columns" group:"Discovery" default:"true" description:"Include column info in table metadata"`
	IncludeStats    bool `json:"include_stats,omitempty" group:"Advanced" default:"false" description:"Collect table statistics (can be slow)"`

	// AI enrichment (requires Trino AI connector)
	AICatalog              string   `json:"ai_catalog,omitempty" group:"AI enrichment" label:"AI Catalog" description:"Name of the AI connector catalog (empty = disabled)"`
	AIGenerateDescriptions bool     `json:"ai_generate_descriptions,omitempty" group:"AI enrichment" label:"AI Generate Descriptions" default:"false" description:"Auto-generate descriptions for undocumented tables"`
	AIClassifyTables       bool     `json:"ai_classify_tables,omitempty" group:"AI enrichment" label:"AI Classify Tables" default:"false" description:"Auto-classify tables into categories"`
	AIClassifyLabels       []string `json:"ai_classify_labels,omitempty" group:"AI enrichment" label:"AI Classify Labels" description:"Custom classification labels" default:"[\"analytics\",\"operational\",\"pii\",\"financial\",\"logs\",\"reference\"]"`
	AIMaxEnrichments       int      `json:"ai_max_enrichments,omitempty" group:"AI enrichment" label:"AI Max Enrichments" default:"0" description:"Max tables to enrich with AI (0 = unlimited)"`
}

// Example configuration for the plugin
var _ = `
host: "trino.company.com"
port: 8080
user: "marmot_reader"
secure: false
exclude_catalogs:
  - "system"
  - "jmx"
catalog_map:
  warehouse_pg:
    zone: "prod-eu"
    database: "shop"
tags:
  - "trino"
  - "production"
`

// Source represents the Trino plugin
type Source struct {
	config            *Config
	db                *sql.DB
	catalogConnectors map[string]string // catalog name → connector name

	// query is the connection data queries share across calls.
	query queryConns
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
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

	// secure is documented as on, so plain HTTP is an explicit opt-out: it defaults to true only when its key is absent, since Go's zero value cannot tell unset from false.
	if _, ok := rawConfig["secure"]; !ok {
		config.Secure = true
	}
	// An absent port follows secure: Trino's usual HTTPS port 8443 while it is on, 8080 when it is off.
	if config.Port == 0 {
		config.Port = 8080
		if config.Secure {
			config.Port = 8443
		}
	}

	if config.ExcludeCatalogs == nil {
		config.ExcludeCatalogs = []string{"system", "jmx"}
	}

	// Default bool fields that should be true unless explicitly set to false
	if _, ok := rawConfig["include_catalogs"]; !ok {
		config.IncludeCatalogs = true
	}
	if _, ok := rawConfig["include_columns"]; !ok {
		config.IncludeColumns = true
	}

	if config.AIClassifyLabels == nil && config.AIClassifyTables {
		config.AIClassifyLabels = []string{"analytics", "operational", "pii", "financial", "logs", "reference"}
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if strings.ContainsAny(config.Host, "/@?#") {
		return nil, errors.New("host must be a host name or IP address: turn secure on for HTTPS, and the login goes in user and password")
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

	if err := s.initConnection(ctx); err != nil {
		return nil, fmt.Errorf("initializing connection: %w", err)
	}
	defer s.closeConnection()

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	viewSQL := map[string]string{}

	catalogs, err := s.discoverCatalogs(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering catalogs: %w", err)
	}

	log.Debug().Int("count", len(catalogs)).Msg("Discovered catalogs")

	var unread []unreadPart
	// withoutColumns are the tables whose columns could not be read, without which the SQL of a view doesn't tell that it reads them.
	var notRead, withoutColumns []pluginsdk.NotRead
	for _, catalogName := range catalogs {
		connector := s.catalogConnectors[catalogName]
		if reason := s.config.unmappedReason(catalogName, connector); reason != "" {
			log.Warn().Str("catalog", catalogName).Str("connector", connector).
				Msgf("Catalog is unmapped because %s, so its tables are Trino assets and won't merge with the native plugin's", reason)
		}

		// Create catalog asset
		if s.config.IncludeCatalogs {
			catalogAsset := s.createCatalogAsset(catalogName)
			assets = append(assets, catalogAsset)
		}

		schemas, err := s.discoverSchemas(ctx, catalogName)
		if err != nil {
			log.Warn().Err(err).Str("catalog", catalogName).Msg("Failed to discover schemas")
			unread = append(unread, unreadPart{catalogName, "the catalog " + catalogName, whyUnread(err)})
			continue
		}

		log.Debug().Str("catalog", catalogName).Int("count", len(schemas)).Msg("Discovered schemas")

		for _, schemaName := range schemas {
			tableAssets, err := s.discoverTables(ctx, catalogName, schemaName, connector)
			if err != nil {
				log.Warn().Err(err).Str("catalog", catalogName).Str("schema", schemaName).Msg("Failed to discover tables")
				unread = append(unread, unreadPart{catalogName, "the schema " + catalogName + "." + schemaName, whyUnread(err)})
				continue
			}

			log.Debug().Str("catalog", catalogName).Str("schema", schemaName).Int("count", len(tableAssets)).Msg("Discovered tables")

			if s.config.IncludeColumns && len(tableAssets) > 0 {
				if err := s.attachColumns(ctx, catalogName, schemaName, tableAssets); err != nil {
					log.Warn().Err(err).Str("catalog", catalogName).Str("schema", schemaName).Msg("Failed to query columns")
					for _, assetType := range []string{"Table", "View"} {
						withoutColumns = append(withoutColumns, linksNotRead(tableAssets, assetType, "columns of the schema "+catalogName+"."+schemaName)...)
					}
				}
			}

			s.attachDDL(ctx, catalogName, schemaName, tableAssets)
			notRead = append(notRead, s.collectViewDefinitions(ctx, catalogName, schemaName, tableAssets, viewSQL)...)

			// Catalog -> Table/View lineage
			if s.config.IncludeCatalogs {
				for i := range tableAssets {
					lineages = append(lineages, pluginsdk.LineageEdge{
						Source: s.config.catalogMRN(catalogName),
						Target: *tableAssets[i].MRN,
						Type:   "CONTAINS",
					})
				}
			}

			assets = append(assets, tableAssets...)
		}

		s.attachTableComments(ctx, catalogName, assets)
	}

	// Views can read tables in other catalogs, so they are parsed once
	// every catalog is in.
	lineages = append(lineages, viewLineage(ctx, assets, viewSQL)...)
	if len(viewSQL) > 0 {
		notRead = append(notRead, withoutColumns...)
	}

	if s.config.IncludeStats {
		s.collectStats(ctx, assets)
	}

	if s.config.AICatalog != "" {
		s.enrichWithAI(ctx, assets)
	}

	return &pluginsdk.DiscoveryResult{
		Assets:  assets,
		Lineage: lineages,
		NotRead: append(s.notReadParts(unread), notRead...),
		ZoneBindings: []pluginsdk.ZoneBinding{{
			Provider: trinoProvider,
			Host:     fmt.Sprintf("%s:%d", strings.ToLower(s.config.Host), s.config.Port),
			Zone:     s.config.Zone,
		}},
	}, nil
}

func (s *Source) initConnection(ctx context.Context) error {
	s.closeConnection()

	db, err := openDB(ctx, s.config)
	if err != nil {
		return err
	}
	s.db = db
	return nil
}

// driverConfig holds the connection settings, which go to the driver as they are and not as a string.
func (c *Config) driverConfig() *trinoclient.Config {
	server := url.URL{
		Scheme: "http",
		User:   url.User(c.User),
		Host:   net.JoinHostPort(strings.Trim(c.Host, "[]"), strconv.Itoa(c.Port)),
	}
	if c.Secure {
		server.Scheme = "https"
		// Trino takes a password over HTTPS only, and an access token signs in instead of one
		if c.Password != "" && c.AccessToken == "" {
			server.User = url.UserPassword(c.User, c.Password)
		}
	}
	return &trinoclient.Config{
		ServerURI:   server.String(),
		SSLCertPath: c.SSLCertPath,
		AccessToken: c.AccessToken,
	}
}

// openDB opens and pings a Trino connection for the given config.
func openDB(ctx context.Context, config *Config) (*sql.DB, error) {
	timeoutCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	unsent := ""
	if config.Password != "" && !config.Secure {
		unsent = "the password isn't sent, as Trino takes one over HTTPS only; turn secure on to sign in with it"
		log.Warn().Msg(unsent)
	}
	connector, err := trinoclient.NewConnector(config.driverConfig())
	if err != nil {
		return nil, fmt.Errorf("opening connection: %w", err)
	}
	db := sql.OpenDB(connector)

	db.SetMaxOpenConns(5)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(2 * time.Minute)
	db.SetConnMaxIdleTime(30 * time.Second)

	if err := db.PingContext(timeoutCtx); err != nil {
		db.Close()
		if unsent != "" {
			return nil, fmt.Errorf("pinging Trino: %w (%s)", err, unsent)
		}
		return nil, fmt.Errorf("pinging Trino: %w", err)
	}

	log.Debug().
		Str("host", config.Host).
		Int("port", config.Port).
		Msg("Successfully connected to Trino")

	return db, nil
}

func (s *Source) closeConnection() {
	if s.db != nil {
		s.db.Close()
		s.db = nil
	}
}

func (s *Source) discoverCatalogs(ctx context.Context) ([]string, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	rows, err := s.db.QueryContext(queryCtx, "SELECT catalog_name, connector_name FROM system.metadata.catalogs")
	if err != nil {
		return nil, fmt.Errorf("querying catalogs: %w", err)
	}
	defer rows.Close()

	s.catalogConnectors = make(map[string]string)
	var catalogs []string
	for rows.Next() {
		var name, connector string
		if err := rows.Scan(&name, &connector); err != nil {
			return nil, fmt.Errorf("reading a catalog: %w", err)
		}

		if s.config.Catalog != "" && name != s.config.Catalog {
			continue
		}

		if s.isExcludedCatalog(name) {
			log.Debug().Str("catalog", name).Msg("Skipping excluded catalog")
			continue
		}

		// Skip Trino-internal connectors (memory, tpch, etc.)
		if internalConnectors[connector] {
			log.Debug().Str("catalog", name).Str("connector", connector).Msg("Skipping internal connector")
			continue
		}

		s.catalogConnectors[name] = connector
		catalogs = append(catalogs, name)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating catalog rows: %w", err)
	}

	return catalogs, nil
}

func (s *Source) isExcludedCatalog(name string) bool {
	for _, excluded := range s.config.ExcludeCatalogs {
		if strings.EqualFold(name, excluded) {
			return true
		}
	}
	return false
}

func (s *Source) discoverSchemas(ctx context.Context, catalog string) ([]string, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := fmt.Sprintf( //nolint:gosec // G201: catalog is sanitized via quoteIdentifier
		"SELECT schema_name FROM %s.information_schema.schemata WHERE schema_name NOT IN ('information_schema', 'system', 'pg_catalog')",
		quoteIdentifier(catalog),
	)

	rows, err := s.db.QueryContext(queryCtx, query)
	if err != nil {
		return nil, fmt.Errorf("querying schemas in catalog %s: %w", catalog, err)
	}
	defer rows.Close()

	var schemas []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("reading a schema: %w", err)
		}
		schemas = append(schemas, name)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating schema rows: %w", err)
	}

	return schemas, nil
}

func (s *Source) discoverTables(ctx context.Context, catalog, schema, connector string) ([]pluginsdk.Asset, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := fmt.Sprintf( //nolint:gosec // G201: inputs sanitized via quoteIdentifier/escapeString
		"SELECT table_name, table_type FROM %s.information_schema.tables WHERE table_schema = '%s'",
		quoteIdentifier(catalog),
		escapeString(schema),
	)

	rows, err := s.db.QueryContext(queryCtx, query)
	if err != nil {
		return nil, fmt.Errorf("querying tables in %s.%s: %w", catalog, schema, err)
	}
	defer rows.Close()

	var assets []pluginsdk.Asset
	for rows.Next() {
		var tableName, tableType string
		if err := rows.Scan(&tableName, &tableType); err != nil {
			return nil, fmt.Errorf("reading a table: %w", err)
		}

		a := s.createTableAsset(catalog, schema, tableName, tableType, connector)
		assets = append(assets, a)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating table rows: %w", err)
	}

	return assets, nil
}

func (s *Source) attachColumns(ctx context.Context, catalog, schema string, assets []pluginsdk.Asset) error {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := fmt.Sprintf( //nolint:gosec // G201: inputs sanitized via quoteIdentifier/escapeString
		`SELECT table_name, column_name, data_type, is_nullable, ordinal_position
		 FROM %s.information_schema.columns
		 WHERE table_schema = '%s'
		 ORDER BY table_name, ordinal_position`,
		quoteIdentifier(catalog),
		escapeString(schema),
	)

	rows, err := s.db.QueryContext(queryCtx, query)
	if err != nil {
		return err
	}
	defer rows.Close()

	columnMap := make(map[string][]interface{})
	for rows.Next() {
		var tableName, columnName, dataType, isNullable string
		var ordinalPosition int
		if err := rows.Scan(&tableName, &columnName, &dataType, &isNullable, &ordinalPosition); err != nil {
			log.Warn().Err(err).Msg("Failed to scan column row")
			continue
		}

		col := map[string]interface{}{
			"column_name":      columnName,
			"data_type":        dataType,
			"is_nullable":      isNullable,
			"ordinal_position": ordinalPosition,
		}
		columnMap[tableName] = append(columnMap[tableName], col)
	}

	for i := range assets {
		tName, ok := assets[i].Metadata["table_name"].(string)
		if !ok {
			continue
		}
		if cols, exists := columnMap[tName]; exists {
			jsonBytes, err := json.Marshal(cols)
			if err != nil {
				log.Warn().Err(err).Str("table", tName).Msg("Failed to marshal columns")
				continue
			}
			if assets[i].Schema == nil {
				assets[i].Schema = make(map[string]string)
			}
			assets[i].Schema["columns"] = string(jsonBytes)
		}
	}
	return rows.Err()
}

func (s *Source) attachTableComments(ctx context.Context, catalog string, assets []pluginsdk.Asset) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := fmt.Sprintf( //nolint:gosec // G201: input sanitized via escapeString
		"SELECT schema_name, table_name, comment FROM system.metadata.table_comments WHERE catalog_name = '%s'",
		escapeString(catalog),
	)

	rows, err := s.db.QueryContext(queryCtx, query)
	if err != nil {
		log.Debug().Err(err).Str("catalog", catalog).Msg("Failed to query table comments (may not be supported)")
		return
	}
	defer rows.Close()

	type commentKey struct {
		schema string
		table  string
	}
	comments := make(map[commentKey]string)

	for rows.Next() {
		var schemaName, tableName string
		var comment sql.NullString
		if err := rows.Scan(&schemaName, &tableName, &comment); err != nil {
			continue
		}
		if comment.Valid && comment.String != "" {
			comments[commentKey{schema: schemaName, table: tableName}] = comment.String
		}
	}

	for i := range assets {
		schemaVal, _ := assets[i].Metadata["schema"].(string)
		tableVal, _ := assets[i].Metadata["table_name"].(string)
		if schemaVal == "" || tableVal == "" {
			continue
		}
		catalogVal, _ := assets[i].Metadata["catalog"].(string)
		if catalogVal != catalog {
			continue
		}
		if c, ok := comments[commentKey{schema: schemaVal, table: tableVal}]; ok {
			assets[i].Metadata["comment"] = c
			desc := c
			assets[i].Description = &desc
		}
	}
}

func (s *Source) collectStats(ctx context.Context, assets []pluginsdk.Asset) {
	for i := range assets {
		if assets[i].Type != "Table" {
			continue
		}

		catalogVal, _ := assets[i].Metadata["catalog"].(string)
		schemaVal, _ := assets[i].Metadata["schema"].(string)
		tableVal, _ := assets[i].Metadata["table_name"].(string)
		if catalogVal == "" || schemaVal == "" || tableVal == "" {
			continue
		}

		rowCount := s.getTableRowCount(ctx, catalogVal, schemaVal, tableVal)
		if rowCount >= 0 {
			assets[i].Metadata["row_count"] = rowCount
		}
	}
}

func (s *Source) getTableRowCount(ctx context.Context, catalog, schema, table string) int64 {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	query := fmt.Sprintf("SHOW STATS FOR %s.%s.%s",
		quoteIdentifier(catalog),
		quoteIdentifier(schema),
		quoteIdentifier(table),
	)

	rows, err := s.db.QueryContext(queryCtx, query)
	if err != nil {
		log.Debug().Err(err).Str("table", catalog+"."+schema+"."+table).Msg("Failed to get table stats")
		return -1
	}
	defer rows.Close()

	cols, err := rows.Columns()
	if err != nil {
		return -1
	}

	// SHOW STATS returns rows per column + a summary row.
	// The summary row has column_name = NULL and row_count set.
	colIdx := -1
	rowCountIdx := -1
	for i, c := range cols {
		if c == "column_name" {
			colIdx = i
		}
		if c == "row_count" {
			rowCountIdx = i
		}
	}
	if colIdx < 0 || rowCountIdx < 0 {
		return -1
	}

	for rows.Next() {
		values := make([]interface{}, len(cols))
		valuePtrs := make([]interface{}, len(cols))
		for i := range values {
			valuePtrs[i] = &values[i]
		}
		if err := rows.Scan(valuePtrs...); err != nil {
			continue
		}

		// Summary row has NULL column_name
		if values[colIdx] != nil {
			continue
		}

		if values[rowCountIdx] != nil {
			switch v := values[rowCountIdx].(type) {
			case float64:
				return int64(v)
			case int64:
				return v
			}
		}
	}

	return -1
}

// probeAICatalog checks that the AI catalog is reachable before starting enrichment.
func (s *Source) probeAICatalog(ctx context.Context) bool {
	queryCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	query := fmt.Sprintf("SELECT %s.ai.ai_gen('test')", quoteIdentifier(s.config.AICatalog)) //nolint:gosec // G201: input sanitized via quoteIdentifier
	var result sql.NullString
	if err := s.db.QueryRowContext(queryCtx, query).Scan(&result); err != nil {
		log.Warn().Err(err).Str("catalog", s.config.AICatalog).Msg("AI catalog not available, skipping enrichment")
		return false
	}
	return true
}

// enrichWithAI performs AI-powered enrichment on discovered assets
func (s *Source) enrichWithAI(ctx context.Context, assets []pluginsdk.Asset) {
	if !s.config.AIGenerateDescriptions && !s.config.AIClassifyTables {
		return
	}

	if !s.probeAICatalog(ctx) {
		return
	}

	enriched := 0
	limit := s.config.AIMaxEnrichments
	generateEnabled := s.config.AIGenerateDescriptions
	classifyEnabled := s.config.AIClassifyTables

	for i := range assets {
		if !generateEnabled && !classifyEnabled {
			break
		}

		if assets[i].Type != "Table" && assets[i].Type != "View" {
			continue
		}

		if limit > 0 && enriched >= limit {
			log.Debug().Int("limit", limit).Msg("Reached AI enrichment limit")
			break
		}

		columnSummary := buildColumnSummary(assets[i].Schema)
		schemaVal, _ := assets[i].Metadata["schema"].(string)
		tableVal, _ := assets[i].Metadata["table_name"].(string)

		if generateEnabled {
			if assets[i].Description == nil || *assets[i].Description == "" {
				desc, err := s.aiGenerateDescription(ctx, schemaVal, tableVal, columnSummary)
				if err != nil {
					log.Warn().Err(err).Msg("AI description generation failed, disabling for remaining tables")
					generateEnabled = false
				} else if desc != "" {
					assets[i].Description = &desc
					enriched++
				}
			}
		}

		if classifyEnabled {
			category, err := s.aiClassifyTable(ctx, tableVal, columnSummary)
			if err != nil {
				log.Warn().Err(err).Msg("AI classification failed, disabling for remaining tables")
				classifyEnabled = false
			} else if category != "" {
				assets[i].Metadata["ai_classification"] = category
				enriched++
			}
		}
	}

	log.Debug().Int("enriched", enriched).Msg("AI enrichment complete")
}

func (s *Source) aiGenerateDescription(ctx context.Context, schema, table, columnSummary string) (string, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	prompt := fmt.Sprintf(
		`Write a brief one-sentence description for a database table named "%s" in schema "%s" with columns: %s`,
		escapeString(table), escapeString(schema), escapeString(columnSummary),
	)

	query := fmt.Sprintf( //nolint:gosec // G201: inputs sanitized via quoteIdentifier/escapeString
		"SELECT %s.ai.ai_gen('%s')",
		quoteIdentifier(s.config.AICatalog),
		escapeString(prompt),
	)

	var result sql.NullString
	if err := s.db.QueryRowContext(queryCtx, query).Scan(&result); err != nil {
		return "", err
	}

	if result.Valid {
		return strings.TrimSpace(result.String), nil
	}
	return "", nil
}

func (s *Source) aiClassifyTable(ctx context.Context, table, columnSummary string) (string, error) {
	queryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	labels := make([]string, len(s.config.AIClassifyLabels))
	for i, l := range s.config.AIClassifyLabels {
		labels[i] = fmt.Sprintf("'%s'", escapeString(l))
	}
	arrayLiteral := "ARRAY[" + strings.Join(labels, ", ") + "]"

	prompt := fmt.Sprintf(
		`Table "%s" with columns: %s`,
		escapeString(table), escapeString(columnSummary),
	)

	query := fmt.Sprintf( //nolint:gosec // G201: inputs sanitized via quoteIdentifier/escapeString
		"SELECT %s.ai.ai_classify('%s', %s)",
		quoteIdentifier(s.config.AICatalog),
		escapeString(prompt),
		arrayLiteral,
	)

	var result sql.NullString
	if err := s.db.QueryRowContext(queryCtx, query).Scan(&result); err != nil {
		return "", err
	}

	if result.Valid {
		return strings.TrimSpace(strings.ToLower(result.String)), nil
	}
	return "", nil
}

func (s *Source) createCatalogAsset(catalogName string) pluginsdk.Asset {
	metadata := map[string]interface{}{
		"host":         s.config.Host,
		"port":         s.config.Port,
		"catalog_name": catalogName,
	}

	mrnValue := s.config.catalogMRN(catalogName)

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	return pluginsdk.Asset{
		Name:      &catalogName,
		MRN:       &mrnValue,
		Type:      "Catalog",
		Providers: []string{"Trino"},
		Metadata:  metadata,
		Tags:      processedTags,
		Sources: []pluginsdk.AssetSource{{
			Name:       "Trino",
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
}

func (s *Source) attachDDL(ctx context.Context, catalog, schema string, assets []pluginsdk.Asset) {
	for i := range assets {
		tName, ok := assets[i].Metadata["table_name"].(string)
		if !ok {
			continue
		}

		queryCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		query := fmt.Sprintf("SHOW CREATE TABLE %s.%s.%s",
			quoteIdentifier(catalog),
			quoteIdentifier(schema),
			quoteIdentifier(tName),
		)

		var ddl string
		err := s.db.QueryRowContext(queryCtx, query).Scan(&ddl)
		cancel()
		if err != nil {
			log.Debug().Err(err).Str("table", catalog+"."+schema+"."+tName).Msg("Failed to get DDL")
			continue
		}

		if ddl != "" {
			lang := "sql"
			assets[i].Query = &ddl
			assets[i].QueryLanguage = &lang
		}
	}
}

func (s *Source) createTableAsset(catalog, schema, tableName, tableType, connector string) pluginsdk.Asset {
	metadata := map[string]interface{}{
		"catalog":    catalog,
		"schema":     schema,
		"table_name": tableName,
		"table_type": tableType,
	}

	assetType := "Table"
	if strings.EqualFold(tableType, "VIEW") {
		assetType = "View"
	}

	target := s.config.targetFor(catalog, connector, schema, tableName)
	mrnValue := target.mrn(assetType)
	name := tableName

	processedTags := pluginsdk.InterpolateTags(s.config.Tags, metadata)

	return pluginsdk.Asset{
		Name:         &name,
		MRN:          &mrnValue,
		Type:         assetType,
		Providers:    []string{target.Provider},
		Metadata:     metadata,
		Tags:         processedTags,
		PreviousMRNs: previousMRNs(target, assetType, catalog, connector, schema, tableName),
		Sources: []pluginsdk.AssetSource{{
			Name:       "Trino",
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
}

// previousMRNs returns the MRN earlier releases gave a Trino-owned table when it was filed under a guessed provider with the catalog in its name, which is the only old identity that belonged to Trino alone. The guessed native names without a catalog were shared with the native plugin's own assets and are left alone.
func previousMRNs(target tableTarget, assetType, catalog, connector, schema, table string) []string {
	if target.Native {
		return nil
	}
	provider := connector
	if info, ok := connectorMap[connector]; ok {
		switch connector {
		case "iceberg", "delta_lake", "hive", "hudi":
			provider = info.Provider
		default:
			return nil
		}
	}
	if provider == "" || internalConnectors[connector] {
		return nil
	}
	return []string{mrn.Asset(assetType, provider, catalog+"."+schema+"."+table).LegacyString()}
}

// buildColumnSummary creates a concise column list for AI prompts
func buildColumnSummary(schema map[string]string) string {
	raw, ok := schema["columns"]
	if !ok || raw == "" {
		return "(no column info)"
	}

	var cols []map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &cols); err != nil {
		return "(no column info)"
	}

	var parts []string
	for _, colMap := range cols {
		name, _ := colMap["column_name"].(string)
		dtype, _ := colMap["data_type"].(string)
		if name != "" && dtype != "" {
			parts = append(parts, name+" "+dtype)
		}
	}

	if len(parts) == 0 {
		return "(no column info)"
	}
	return strings.Join(parts, ", ")
}

// quoteIdentifier wraps an identifier in double quotes for Trino SQL
func quoteIdentifier(id string) string {
	id = strings.ReplaceAll(id, "\x00", "")
	return `"` + strings.ReplaceAll(id, `"`, `""`) + `"`
}

// escapeString escapes single quotes in strings for SQL literals
func escapeString(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	return strings.ReplaceAll(s, "'", "''")
}
