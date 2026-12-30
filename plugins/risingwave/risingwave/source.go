// Package risingwave discovers databases, tables, materialized views, sources, sinks and their lineage from RisingWave.
package risingwave

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider        = "RisingWave"
	defaultPort     = 4566
	defaultDatabase = "dev"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "risingwave",
		MarmotVersion: ">=0.17.0",
		Name:          "RisingWave",
		Description:   "Discover tables, materialized views, sources and sinks from RisingWave, with lineage between them and to the Kafka topics and tables they read and write",
		Icon:          "risingwave",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Tools", "Triggers"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(RelationFields{}, "RisingWave", "Fields of RisingWave tables, materialized views, views, indexes, sources and sinks"),
			pluginsdk.AssetSchemaOf(ColumnFields{}, "RisingWave Column", "Fields of a RisingWave column"),
			pluginsdk.AssetSchemaOf(DatabaseFields{}, "RisingWave Database", "Fields of a RisingWave database"),
			pluginsdk.AssetSchemaOf(FunctionFields{}, "RisingWave Function", "Fields of a RisingWave user-defined function"),
		},
	}
}

// Config for the RisingWave plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	Host     string `json:"host" description:"RisingWave frontend hostname or IP address" validate:"required"`
	Port     int    `json:"port" description:"RisingWave frontend port" default:"4566" validate:"omitempty,min=1,max=65535"`
	User     string `json:"user" description:"Username for authentication" validate:"required"`
	Password string `json:"password" description:"Password for authentication" sensitive:"true"`
	Database string `json:"database" description:"Database to connect to first. Every database the user can reach is discovered" default:"dev"`
	SSLMode  string `json:"ssl_mode" group:"Authentication" label:"SSL mode" description:"SSL mode (disable, require, verify-ca, verify-full)" default:"disable" validate:"omitempty,oneof=disable require verify-ca verify-full"`

	IncludeColumns   bool `json:"include_columns" group:"Discovery" description:"Whether to record each table's, view's, source's and sink's columns" default:"true"`
	IncludeFunctions bool `json:"include_functions" group:"Discovery" description:"Whether to discover user-defined functions" default:"true"`

	ConnectorZones map[string]string `json:"connector_zones,omitempty" group:"Advanced" label:"Connector zones" description:"Marmot zone of the systems sources read and sinks write, as host:port or provider name to zone, for example kafka-1:9092: prod or Snowflake: snow. Without one, systems reached by host carry the host for Marmot to resolve."`

	QueryDatabase string `json:"query_database" label:"Query database" description:"Database that data queries run against when this source answers queries. Leave empty to use dev when it holds tables, else the Database setting, else the only database that holds tables."`

	// queryDatabaseSet is whether the config names the query database, which then always wins over the one found on the server.
	queryDatabaseSet bool

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" label:"Tools" description:"What tools may change. Empty allows no changes; reads need no entry."`
}

// Example configuration for the plugin
var _ = `
host: "risingwave.internal"
port: 4566
user: "marmot"
password: "${RISINGWAVE_PASSWORD}"
connector_zones:
  "kafka-1:9092": "prod"
tools:
  sources: ["dev.public.orders_kafka"]
`

// assetMRN is the single place a RisingWave MRN is built, so assets, lineage, statistics and query plans agree. The path runs from the database down.
func assetMRN(cfg *Config, assetType string, path ...string) string {
	return cfg.AssetMRN(assetType, provider, path...)
}

// Source is the RisingWave plugin.
type Source struct {
	config *Config

	// query is the connection pool data queries share across calls.
	query queryPools
	// defaults is the database queries run in for each config that names none.
	defaults queryDefaults
}

// Validate checks and defaults the config.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	s.config = config
	return rawConfig, nil
}

// parseConfig decodes, defaults and validates a raw config without touching the Source, so concurrent calls each work from their own copy.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if config.Port == 0 {
		config.Port = defaultPort
	}
	if config.SSLMode == "" {
		config.SSLMode = "disable"
	}
	if config.Database == "" {
		config.Database = defaultDatabase
	}
	config.queryDatabaseSet = config.QueryDatabase != ""
	if !config.queryDatabaseSet {
		config.QueryDatabase = defaultDatabase
	}
	// Go's zero value for a missing bool is false, so options documented as defaulting to true are switched on here unless the config sets them.
	for key, field := range map[string]*bool{
		"include_columns":   &config.IncludeColumns,
		"include_functions": &config.IncludeFunctions,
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

// hostPort is the frontend's address as other plugins and zone bindings spell it.
func (c *Config) hostPort() string {
	return strings.ToLower(net.JoinHostPort(c.Host, strconv.Itoa(c.Port)))
}

// connString builds the connection URL. Going through url.URL keeps a password with reserved characters from breaking the parse.
func connString(c *Config, database string) string {
	u := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(c.User, c.Password),
		Host:     net.JoinHostPort(c.Host, strconv.Itoa(c.Port)),
		Path:     "/" + database,
		RawQuery: url.Values{"sslmode": {c.SSLMode}}.Encode(),
	}
	return u.String()
}

// connect opens one connection to a database. RisingWave keeps a separate catalog per database, so discovery connects once per database it visits.
func connect(ctx context.Context, c *Config, database string) (*pgx.Conn, error) {
	cc, err := pgx.ParseConfig(connString(c, database))
	if err != nil {
		return nil, fmt.Errorf("parsing connection string: %w", err)
	}
	cc.ConnectTimeout = 15 * time.Second
	cc.RuntimeParams["application_name"] = "marmot"
	// The simple protocol keeps catalog reads to one round trip each and avoids prepared statements piling up in the frontend.
	cc.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	conn, err := pgx.ConnectConfig(ctx, cc)
	if err != nil {
		return nil, fmt.Errorf("connecting to RisingWave database %s: %w", database, err)
	}
	if _, err := conn.Exec(ctx, "SET statement_timeout = '30s'"); err != nil {
		_ = conn.Close(ctx)
		return nil, fmt.Errorf("setting statement timeout: %w", err)
	}
	return conn, nil
}

// Discover catalogues every database the user can reach.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover cannot rely on state set by an earlier Validate call.
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	first, err := connect(ctx, s.config, s.config.Database)
	if err != nil {
		return nil, err
	}
	databases, err := listDatabases(ctx, first)
	_ = first.Close(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}

	d := &discovery{cfg: s.config}
	for _, db := range databases {
		assets, lineage := len(d.assets), len(d.lineage)
		err := d.connectAndRead(ctx, db)
		if err != nil && isGone(ctx, s.config, db.name) {
			log.Info().Str("database", db.name).Msg("Database was dropped during the run")
			d.assets, d.lineage = d.assets[:assets], d.lineage[:lineage]
			continue
		}
		if err != nil {
			// A database read halfway would send its objects with fields missing, which would wipe what the catalog holds, so the run fails instead.
			return nil, fmt.Errorf("discovering database %s: %w", db.name, err)
		}
	}
	log.Debug().Int("assets", len(d.assets)).Int("lineage", len(d.lineage)).Msg("RisingWave discovery finished")

	return &pluginsdk.DiscoveryResult{
		Assets:       d.assets,
		Lineage:      d.lineage,
		ZoneBindings: []pluginsdk.ZoneBinding{{Provider: provider, Host: s.config.hostPort(), Zone: s.config.Zone}},
	}, nil
}

func (d *discovery) connectAndRead(ctx context.Context, db databaseInfo) error {
	conn, err := connect(ctx, d.cfg, db.name)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	return d.database(ctx, conn, db)
}

// isGone reports whether a database that could not be read is no longer in the server's list, read again. Where the list can't be read it isn't, so the run still fails.
func isGone(ctx context.Context, c *Config, database string) bool {
	conn, err := connect(ctx, c, c.Database)
	if err != nil {
		return false
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	databases, err := listDatabases(ctx, conn)
	return err == nil && !slices.ContainsFunc(databases, func(d databaseInfo) bool { return d.name == database })
}
