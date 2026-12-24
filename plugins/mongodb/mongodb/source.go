// Package mongodb discovers databases and collections from MongoDB
// instances.
package mongodb

import (
	"context"
	"fmt"
	"math"
	"net"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/mongo"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "mongodb",
		MarmotVersion: ">=0.13.0",
		Name:          "MongoDB",
		Description:   "Discover databases and collections from MongoDB instances",
		Icon:          "mongodb",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(MongoDBFields{}, "MongoDB",
				"MongoDB-specific metadata fields"),
			pluginsdk.AssetSchemaOf(MongoDBIndexFields{}, "Index",
				"MongoDB index metadata"),
			pluginsdk.AssetSchemaOf(MongoDBSchemaFields{}, "Schema",
				"MongoDB schema metadata from schema sampling"),
		},
	}
}

// Config for MongoDB plugin
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	ConnectionURI string `json:"connection_uri" label:"Connection URI" description:"MongoDB connection URI (overrides host/port/user/password)" validate:"omitempty,uri" sensitive:"true"`
	Host          string `json:"host" description:"MongoDB server hostname or IP address" validate:"required_without=ConnectionURI"`
	Port          int    `json:"port" description:"MongoDB server port" default:"27017" validate:"omitempty,min=1,max=65535"`
	User          string `json:"user" description:"Username for authentication"`
	Password      string `json:"password" description:"Password for authentication" sensitive:"true"`
	AuthSource    string `json:"auth_source" group:"Authentication" description:"Authentication database name" default:"admin"`
	TLS           bool   `json:"tls" group:"Authentication" description:"Enable TLS/SSL for connection" default:"true"`
	TLSInsecure   bool   `json:"tls_insecure" group:"Authentication" label:"TLS Insecure" description:"Skip verification of server certificate" default:"false"`

	IncludeDatabases   bool `json:"include_databases" group:"Discovery" description:"Whether to discover databases" default:"true"`
	IncludeCollections bool `json:"include_collections" group:"Discovery" description:"Whether to discover collections" default:"true"`
	IncludeViews       bool `json:"include_views" group:"Discovery" description:"Whether to include views" default:"true"`
	IncludeIndexes     bool `json:"include_indexes" group:"Discovery" description:"Whether to include index information" default:"true"`
	SampleSchema       bool `json:"sample_schema" group:"Discovery" description:"Sample documents to infer schema" default:"true"`
	SampleSize         int  `json:"sample_size" group:"Advanced" description:"Number of documents to sample (-1 for entire collection)" default:"1000" validate:"omitempty,min=-1"`
	UseRandomSampling  bool `json:"use_random_sampling" group:"Advanced" description:"Use random sampling for schema inference" default:"true"`
	MaxColumns         int  `json:"max_columns" group:"Advanced" description:"Most columns to keep per collection from schema sampling; a sample with more fields keeps the first ones in name order and notes the total in metadata" default:"500" validate:"omitempty,min=1"`
	ExcludeSystemDbs   bool `json:"exclude_system_dbs" group:"Discovery" description:"Whether to exclude system databases (admin, config, local)" default:"true"`
}

// Example configuration for the plugin
var _ = `
host: "mongo-cluster.company.com"
port: 27017
user: "analytics_reader"
password: "mongo_pass_456"
auth_source: "admin"
tls: true
tags:
  - "mongodb"
  - "analytics"
`

type Source struct {
	config     *Config
	client     *mongo.Client
	timeout    time.Duration
	sampleSize int32
}

func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}

	if config.Port == 0 {
		config.Port = 27017
	}
	if config.AuthSource == "" {
		config.AuthSource = "admin"
	}
	if _, ok := rawConfig["sample_size"]; !ok {
		config.SampleSize = 1000
	}
	if _, ok := rawConfig["max_columns"]; !ok {
		config.MaxColumns = 500
	}
	// Bools documented as true default to true only when their key is absent, since Go's zero value cannot tell unset from false.
	for key, field := range map[string]*bool{
		"tls":                 &config.TLS,
		"include_databases":   &config.IncludeDatabases,
		"include_collections": &config.IncludeCollections,
		"include_views":       &config.IncludeViews,
		"include_indexes":     &config.IncludeIndexes,
		"sample_schema":       &config.SampleSchema,
		"use_random_sampling": &config.UseRandomSampling,
		"exclude_system_dbs":  &config.ExcludeSystemDbs,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	if config.ConnectionURI == "" && len(config.hosts()) == 0 {
		return nil, fmt.Errorf("either host or connection_uri is required")
	}

	switch {
	case config.SampleSize == -1:
		s.sampleSize = 0
	case config.SampleSize > math.MaxInt32:
		s.sampleSize = math.MaxInt32
	default:
		s.sampleSize = int32(config.SampleSize) //nolint:gosec // G115: bounds checked above
	}

	s.config = config
	s.timeout = 2 * time.Minute
	return rawConfig, nil
}

func (s *Source) Discover(ctx context.Context, pluginConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover
	// cannot rely on state set by an earlier Validate call.
	if _, err := s.Validate(pluginConfig); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	if err := s.connect(ctx); err != nil {
		return nil, fmt.Errorf("connecting to MongoDB: %w", err)
	}
	defer s.disconnect(ctx)

	var assets []pluginsdk.Asset
	var lineages []pluginsdk.LineageEdge
	var statistics []pluginsdk.Statistic

	if s.config.IncludeDatabases {
		databaseAssets, sizes, err := s.discoverDatabases(ctx)
		if err != nil {
			log.Warn().Err(err).Msg("Failed to discover databases")
		} else {
			assets = append(assets, databaseAssets...)
			statistics = append(statistics, sizes...)
			log.Debug().Int("count", len(databaseAssets)).Msg("Discovered databases")
		}

		for _, dbAsset := range databaseAssets {
			if dbAsset.Type != "Database" {
				continue
			}

			dbName := *dbAsset.Name

			if s.config.ExcludeSystemDbs && (dbName == "admin" || dbName == "config" || dbName == "local") {
				log.Debug().Str("database", dbName).Msg("Skipping system database")
				continue
			}

			if s.config.IncludeCollections {
				collectionAssets, sizes, err := s.discoverCollections(ctx, dbName)
				if err != nil {
					log.Warn().Err(err).Str("database", dbName).Msg("Failed to discover collections")
					continue
				}

				assets = append(assets, collectionAssets...)
				statistics = append(statistics, sizes...)
				log.Debug().Str("database", dbName).Int("count", len(collectionAssets)).Msg("Discovered collections")

				lineages = append(lineages, buildCollectionLineage(dbName, dbAsset, collectionAssets)...)
			}
		}
	}

	var bindings []pluginsdk.ZoneBinding
	for _, host := range mongoHosts(s.config) {
		bindings = append(bindings, pluginsdk.ZoneBinding{Provider: "MongoDB", Host: host, Zone: s.config.Zone})
	}

	return &pluginsdk.DiscoveryResult{
		Assets:       assets,
		Lineage:      lineages,
		Statistics:   statistics,
		ZoneBindings: bindings,
	}, nil
}

// assetMRN is the single place a MongoDB MRN is built, so databases, collections and views agree. The path runs from the database down.
func assetMRN(cfg *Config, assetType string, path ...string) string {
	return cfg.AssetMRN(assetType, "MongoDB", path...)
}

// mongoHosts lists the lowercase host:port addresses the plugin connects to. A mongodb+srv URI names no host and port to bind, so it yields none.
func mongoHosts(cfg *Config) []string {
	if cfg.ConnectionURI == "" {
		return []string{strings.ToLower(net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port)))}
	}

	uri, ok := strings.CutPrefix(cfg.ConnectionURI, "mongodb://")
	if !ok {
		return nil
	}
	authority, _, _ := strings.Cut(uri, "/")
	authority, _, _ = strings.Cut(authority, "?")
	if i := strings.LastIndexByte(authority, '@'); i >= 0 {
		authority = authority[i+1:]
	}

	var hosts []string
	for _, entry := range strings.Split(authority, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(entry); err != nil {
			entry = net.JoinHostPort(strings.Trim(entry, "[]"), "27017")
		}
		hosts = append(hosts, strings.ToLower(entry))
	}
	return hosts
}

// buildCollectionLineage links a database to the collections and views
// discovered inside it, and each view to the collection or view it reads
// from.
//
// Every edge is resolved against the assets this run actually built. A
// view can be defined on another view, which this plugin catalogues as
// type View rather than Collection, so the source's asset type cannot be
// guessed from the name alone; and a source that was filtered out has no
// asset at all. The server silently discards an edge whose endpoints do
// not exist, so a guessed MRN loses the lineage without any error.
func buildCollectionLineage(dbName string, dbAsset pluginsdk.Asset, collectionAssets []pluginsdk.Asset) []pluginsdk.LineageEdge {
	var lineages []pluginsdk.LineageEdge

	collectionMRNs := make(map[string]string, len(collectionAssets))
	for _, collAsset := range collectionAssets {
		if collAsset.Name != nil && collAsset.MRN != nil {
			collectionMRNs[*collAsset.Name] = *collAsset.MRN
		}
	}

	for _, collAsset := range collectionAssets {
		if collAsset.MRN == nil {
			continue
		}

		lineages = append(lineages, pluginsdk.LineageEdge{
			Source: *dbAsset.MRN,
			Target: *collAsset.MRN,
			Type:   "CONTAINS",
		})

		if collAsset.Type != "View" {
			continue
		}

		viewOn, ok := collAsset.Metadata["view_on"].(string)
		if !ok || viewOn == "" {
			continue
		}

		sourceCollMRN, found := collectionMRNs[viewOn]
		if !found {
			log.Debug().Str("database", dbName).Str("view_on", viewOn).
				Msg("Skipping VIEW_OF edge, source collection not discovered")
			continue
		}

		lineages = append(lineages, pluginsdk.LineageEdge{
			Source: sourceCollMRN,
			Target: *collAsset.MRN,
			Type:   "VIEW_OF",
		})
	}

	return lineages
}
