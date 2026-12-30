// Package timescale discovers databases, tables, views, hypertables and
// continuous aggregates from TimescaleDB instances.
package timescale

import (
	"context"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// provider is the service every asset is filed under. TimescaleDB is a
// PostgreSQL extension, so a TimescaleDB server is a PostgreSQL server and its
// tables belong in the same catalog entries the PostgreSQL plugin creates. A
// separate provider string would split one database across two catalogs.
const provider = "PostgreSQL"

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "timescale",
		MarmotVersion: ">=0.17.0",
		Name:          "TimescaleDB",
		Description:   "Discover databases, tables, hypertables and continuous aggregates from TimescaleDB instances",
		Icon:          "postgresql",
		Category:      "database",
		Status:        "experimental",
		// Discover emits CONTAINS, FOREIGN_KEY and VIEW_OF edges, so the
		// manifest declares Lineage alongside Assets.
		Features:   []string{"Assets", "Lineage"},
		ConfigSpec: pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(TimescaleFields{}, "TimescaleDB",
				"The metadata every discovered object carries."),
			pluginsdk.AssetSchemaOf(TimescaleHypertableFields{}, "Hypertable",
				"The metadata a table carries when TimescaleDB partitions it into chunks."),
			pluginsdk.AssetSchemaOf(TimescaleAggregateFields{}, "Aggregate",
				"The metadata a view carries when it is a continuous aggregate."),
			pluginsdk.AssetSchemaOf(TimescaleColumnFields{}, "Column",
				"The per-column metadata attached to an asset's schema."),
		},
	}
}

// Config for the TimescaleDB plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	// Connection configuration
	Host     string `json:"host" description:"TimescaleDB server hostname or IP address" validate:"required"`
	Port     int    `json:"port" description:"TimescaleDB server port" default:"5432" validate:"omitempty,min=1,max=65535"`
	User     string `json:"user" description:"Username for authentication" validate:"required"`
	Password string `json:"password" description:"Password for authentication" sensitive:"true"`
	Database string `json:"database" description:"Database to discover. When empty, every database on the server is discovered"`
	SSLMode  string `json:"ssl_mode" group:"Authentication" label:"SSL Mode" description:"SSL mode (disable, require, verify-ca, verify-full)" default:"disable" validate:"omitempty,oneof=disable require verify-ca verify-full"`

	// Discovery configuration
	IncludeColumns       bool     `json:"include_columns" group:"Discovery" description:"Whether to include column information in table metadata" default:"true"`
	IncludeStatistics    bool     `json:"include_statistics" group:"Advanced" description:"Whether to collect row, column and size statistics" default:"true"`
	DiscoverForeignKeys  bool     `json:"discover_foreign_keys" group:"Discovery" description:"Whether to discover foreign key relationships" default:"true"`
	ExcludeSystemSchemas bool     `json:"exclude_system_schemas" group:"Discovery" description:"Whether to exclude PostgreSQL and TimescaleDB internal schemas" default:"true"`
	ExcludeDatabases     []string `json:"exclude_databases" group:"Discovery" description:"Databases to skip"`

	// TimescaleDB configuration
	IncludeHypertables          bool `json:"include_hypertables" group:"Discovery" description:"Whether to record hypertable dimensions, chunk counts and policies" default:"true"`
	IncludeContinuousAggregates bool `json:"include_continuous_aggregates" group:"Discovery" description:"Whether to record continuous aggregates and their source hypertable lineage" default:"true"`
	IncludeCompression          bool `json:"include_compression" group:"Discovery" description:"Whether to record compression segment and order columns" default:"true"`
	IncludeChunks               bool `json:"include_chunks" group:"Discovery" description:"Whether to read the oldest and newest chunk range. Off by default because a busy hypertable has thousands of chunks" default:"false"`

	// Data query configuration
	QueryDatabase string `json:"query_database" label:"Query Database" description:"Database that data queries run against when this source answers queries. Leave empty to use the database discovery is limited to, or the only one that holds tables. With tables in several databases, set it, or queries run against postgres."`

	// queryDatabaseSet is whether the config settles the query database, by naming it or by limiting discovery to one, which then always wins over the one found on the server.
	queryDatabaseSet bool
}

// Example configuration for the plugin
var _ = `
host: "timescale.company.com"
port: 5432
user: "marmot_reader"
password: "secure_password_123"
database: "metrics"
ssl_mode: "require"
include_chunks: true
tags:
  - "timescale"
  - "production"
`

// Source represents the TimescaleDB plugin.
type Source struct {
	config *Config
	pool   *pgxpool.Pool

	// query is the connection pool data queries share across calls.
	query queryPools
	// defaults is the database queries run in for each config that names none.
	defaults queryDefaults
}

// Validate validates and normalises the plugin configuration.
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
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}

	pluginsdk.ApplyDefaults(config, rawConfig)

	// Queries need one database to connect to. Left unset, they run against whatever discovery was pointed at, or against the one queryConfig finds when discovery reads every database on the server.
	if config.QueryDatabase == "" {
		config.QueryDatabase = config.Database
	}
	config.queryDatabaseSet = config.QueryDatabase != ""
	if !config.queryDatabaseSet {
		config.QueryDatabase = defaultQueryDatabase
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	return config, nil
}

// Discover discovers databases, tables, views and TimescaleDB objects.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover cannot
	// rely on state set by an earlier Validate call.
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	// The database list lives in a shared catalog, so any database can be
	// asked for it. Prefer the configured one so a server that only grants
	// access to that database still works.
	bootstrap := s.config.Database
	if bootstrap == "" {
		bootstrap = "postgres"
	}
	if err := s.connect(ctx, bootstrap); err != nil {
		return nil, fmt.Errorf("connecting to %s: %w", bootstrap, err)
	}
	defer s.disconnect()

	databaseAssets, statistics, err := s.discoverDatabases(ctx)
	if err != nil {
		return nil, fmt.Errorf("discovering databases: %w", err)
	}

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	var notRead []pluginsdk.NotRead

	assets = append(assets, databaseAssets...)

	var unread []string
	for _, dbAsset := range databaseAssets {
		dbName := *dbAsset.Name

		dbCtx, dbCancel := context.WithTimeout(ctx, 5*time.Minute)
		result, err := s.discoverDatabase(dbCtx, dbName, *dbAsset.MRN)
		dbCancel()
		if err != nil {
			// One unreachable database must not lose the rest of the server.
			log.Warn().Err(err).Str("database", dbName).Msg("Failed to discover database")
			unread = append(unread, dbName)
			continue
		}

		assets = append(assets, result.Assets...)
		lineages = append(lineages, result.Lineage...)
		statistics = append(statistics, result.Statistics...)
		notRead = append(notRead, result.NotRead...)
	}
	if gone := s.droppedMeanwhile(ctx, bootstrap, unread); len(gone) > 0 {
		assets = slices.DeleteFunc(assets, func(a pluginsdk.Asset) bool { return gone[*a.MRN] })
		statistics = slices.DeleteFunc(statistics, func(st pluginsdk.Statistic) bool { return gone[st.AssetMRN] })
	}

	log.Info().
		Int("assets", len(assets)).
		Int("lineages", len(lineages)).
		Int("statistics", len(statistics)).
		Msg("TimescaleDB discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:     assets,
		Lineage:    lineages,
		Statistics: statistics,
		NotRead:    notRead,
		ZoneBindings: []pluginsdk.ZoneBinding{{
			Provider: provider,
			Host:     strings.ToLower(net.JoinHostPort(s.config.Host, strconv.Itoa(s.config.Port))),
			Zone:     s.config.Zone,
		}},
	}, nil
}

// discoverDatabase reads one database: its objects, their columns, the
// TimescaleDB catalog on top of them, and the edges between them.
func (s *Source) discoverDatabase(ctx context.Context, dbName, dbMRN string) (*pluginsdk.DiscoveryResult, error) {
	if err := s.connect(ctx, dbName); err != nil {
		return nil, fmt.Errorf("connecting: %w", err)
	}

	log.Debug().Str("database", dbName).Msg("Starting object discovery")

	objects, err := readAgain(func() ([]object, error) { return s.discoverObjects(ctx, dbName) })
	if err != nil {
		return nil, fmt.Errorf("discovering tables and views: %w", err)
	}

	// TimescaleDB is an extension, so an instance can hold databases that do
	// not have it installed. Those are discovered as plain PostgreSQL.
	ts, tsErr := s.readTimescale(ctx)
	if tsErr != nil {
		log.Warn().Err(tsErr).Str("database", dbName).Msg("Failed to read the TimescaleDB catalog, continuing with PostgreSQL metadata only")
		ts = nil
	}

	assets := s.buildAssets(objects, ts)
	var notRead []pluginsdk.NotRead
	if tsErr != nil {
		// A continuous aggregate reads a hidden table, and only the TimescaleDB catalog says which one a person knows.
		notRead = linksNotRead(assets, "View", "TimescaleDB catalog", dbName, tsErr)
	}

	var lineages []pluginsdk.LineageEdge
	for i := range assets {
		lineages = append(lineages, pluginsdk.LineageEdge{
			Source: dbMRN,
			Target: *assets[i].MRN,
			Type:   "CONTAINS",
		})
	}

	viewLineages, late, err := s.discoverViewLineage(ctx, dbName, objects, ts)
	if err != nil {
		log.Warn().Err(err).Str("database", dbName).Msg("Failed to discover view lineage")
		notRead = append(notRead, linksNotRead(assets, "View", "views", dbName, err)...)
	}
	lineages = append(lineages, viewLineages...)
	notRead = append(notRead, viewsNotRead(late)...)

	if s.config.DiscoverForeignKeys {
		fkLineages, keys, err := s.discoverForeignKeys(ctx, dbName)
		if err != nil {
			log.Warn().Err(err).Str("database", dbName).Msg("Failed to discover foreign key relationships")
			notRead = append(notRead, linksNotRead(assets, "Table", "foreign keys", dbName, err)...)
		} else {
			keys.attach(assets)
			lineages = append(lineages, fkLineages...)
			log.Debug().Int("count", len(fkLineages)).Msg("Discovered foreign key relationships")
		}
	}

	var statistics []pluginsdk.Statistic
	if s.config.IncludeStatistics {
		statistics = s.collectStatistics(ctx, objects, ts)
	}

	return &pluginsdk.DiscoveryResult{
		Assets:     assets,
		Lineage:    lineages,
		Statistics: statistics,
		NotRead:    notRead,
	}, nil
}

// buildAssets turns the discovered objects into assets, layering the
// TimescaleDB catalog on top of the PostgreSQL metadata where it applies.
func (s *Source) buildAssets(objects []object, ts *timescaleInfo) []pluginsdk.Asset {
	assets := make([]pluginsdk.Asset, 0, len(objects))

	for _, obj := range objects {
		metadata := obj.metadata()

		assetType := "Table"
		if obj.Kind != kindTable {
			assetType = "View"
		}

		query := obj.Definition
		if ts != nil {
			if cagg, ok := ts.aggregates[obj.key()]; ok {
				// The rewritten definition PostgreSQL reports for a
				// continuous aggregate points at the internal
				// materialization hypertable, so the catalog's copy of the
				// original query is the one worth showing.
				query = cagg.Definition
				applyAggregateMetadata(metadata, cagg, ts)
			}
			if ht, ok := ts.hypertables[obj.key()]; ok {
				applyHypertableMetadata(metadata, ht, ts, s.config.IncludeChunks)
			}
		}

		mrnValue := objectMRN(s.config, obj)

		asset := pluginsdk.Asset{
			Name:        &obj.Name,
			MRN:         &mrnValue,
			Type:        assetType,
			Providers:   []string{provider},
			Description: written(obj.Comment),
			Metadata:    metadata,
			Schema:      make(map[string]string),
			Tags:        pluginsdk.InterpolateTags(s.config.Tags, metadata),
			Sources: []pluginsdk.AssetSource{{
				Name:       provider,
				LastSyncAt: time.Now(),
				Properties: metadata,
				Priority:   1,
			}},
		}

		if query != "" {
			language := "sql"
			asset.Query = &query
			asset.QueryLanguage = &language
		}

		if len(obj.Columns) > 0 {
			if err := pluginsdk.SetColumns(&asset, obj.Columns); err != nil {
				log.Warn().Err(err).Str("table", obj.key()).Msg("Failed to set columns")
			}
		}

		assets = append(assets, asset)
	}

	return assets
}

// assetMRN is the single place a TimescaleDB MRN is built. Object discovery, foreign keys and view lineage all go through it so the three can never drift into addressing the same table differently. The path runs from the database down under the PostgreSQL provider, byte for byte what the PostgreSQL plugin produces, so a run of either plugin against the same server updates the same assets instead of duplicating them.
func assetMRN(cfg *Config, assetType string, path ...string) string {
	return cfg.AssetMRN(assetType, provider, path...)
}

// objectMRN is the MRN of a discovered table or view.
func objectMRN(cfg *Config, obj object) string {
	assetType := "Table"
	if obj.Kind != kindTable {
		assetType = "View"
	}
	return assetMRN(cfg, assetType, obj.Database, obj.Schema, obj.Name)
}

// written returns the description someone wrote in the source, and nil when there is none.
func written(description string) *string {
	if strings.TrimSpace(description) == "" {
		return nil
	}
	return &description
}
