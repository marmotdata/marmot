// Package neo4j catalogues a Neo4j server over Bolt: its databases, the node labels and relationship types in each with their properties as columns, the constraints and indexes on them and which labels each relationship type connects. It also answers read-only Cypher queries, previews the nodes of a label and offers typed tools for indexes.
package neo4j

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const provider = "Neo4j"

// Asset types, in Neo4j's own words.
const (
	typeDatabase     = "Database"
	typeLabel        = "Node Label"
	typeRelationship = "Relationship Type"
)

const (
	defaultPort         = "7687"
	defaultQueryTimeout = 120
)

// Config for the Neo4j plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URI      string `json:"uri" label:"URI" description:"The address of the server, such as neo4j+s://xxxxxxxx.databases.neo4j.io for Aura or bolt://neo4j.internal:7687. A +s scheme connects over TLS." validate:"required"`
	Username string `json:"username,omitempty" label:"Username" description:"The user to sign in as with a password." show_when:"token:unset"`
	Password string `json:"password,omitempty" label:"Password" description:"The user's password." sensitive:"true" show_when:"token:unset"`
	Token    string `json:"token,omitempty" group:"Authentication" label:"Bearer token" description:"A token from your single sign-on provider, to sign in without a password." sensitive:"true"`

	Databases []string `json:"databases,omitempty" group:"Discovery" label:"Databases" description:"Only catalogue these databases. Leave empty for every database except system."`

	QueryDatabase     string   `json:"query_database,omitempty" group:"Advanced" label:"Query database" description:"The database data queries run against when they do not name one with USE. Leave empty for the user's home database."`
	WritableDatabases []string `json:"writable_databases,omitempty" group:"Advanced" label:"Databases tools may change" description:"Databases where tools may create and drop the indexes they manage. Leave empty to allow no changes."`
	QueryTimeout      int      `json:"query_timeout_seconds,omitempty" group:"Advanced" label:"Query timeout in seconds" description:"How long one statement may run before it is stopped." default:"120" validate:"omitempty,min=1,max=3600"`
}

// Example configuration for the plugin
var _ = `
uri: "neo4j+s://xxxxxxxx.databases.neo4j.io"
username: "marmot"
password: "${NEO4J_PASSWORD}"
databases:
  - "neo4j"
tags:
  - "neo4j"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "neo4j",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeNetwork,
		Name:          "Neo4j",
		Description:   "Discover databases, node labels and relationship types from Neo4j, with their properties, constraints and indexes",
		Icon:          "neo4j",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas:  assetSchemas(),
	}
}

// Source implements the Neo4j plugin. It keeps no state between calls: the host starts a fresh process for each one.
type Source struct {
	// connect replaces the Bolt connection, for tests.
	connect func(ctx context.Context, config *Config) (conn, error)
}

var (
	_ pluginsdk.Source      = (*Source)(nil)
	_ pluginsdk.Querier     = (*Source)(nil)
	_ pluginsdk.DataFetcher = (*Source)(nil)
	_ pluginsdk.Toolset     = (*Source)(nil)
)

// loadConfig decodes, defaults and validates a raw config.
func loadConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if config.QueryTimeout == 0 {
		config.QueryTimeout = defaultQueryTimeout
	}
	config.URI = strings.TrimSpace(config.URI)
	config.QueryDatabase = strings.TrimSpace(config.QueryDatabase)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if _, err := parseURI(config.URI); err != nil {
		return nil, invalid("uri", err.Error())
	}
	switch {
	case config.Token != "" && (config.Username != "" || config.Password != ""):
		return nil, invalid("token", "give either a username and password or a token, not both")
	case config.Token == "" && config.Username == "":
		return nil, invalid("username", "set a username and password, or a token")
	}
	return config, nil
}

func invalid(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// parseURI checks that an address is one the Neo4j driver takes and carries no credentials.
func parseURI(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("is not an address such as neo4j+s://host or bolt://host:7687")
	}
	if u.User != nil {
		return nil, errors.New("must not hold credentials: set username and password instead")
	}
	if u.Hostname() == "" {
		return nil, errors.New("has no host: use an address such as bolt://host:7687")
	}
	switch u.Scheme {
	case "bolt", "bolt+s", "bolt+ssc", "neo4j", "neo4j+s", "neo4j+ssc":
	default:
		return nil, fmt.Errorf("scheme %q is not one of bolt, bolt+s, bolt+ssc, neo4j, neo4j+s or neo4j+ssc", u.Scheme)
	}
	return u, nil
}

// zoneHost is the host and port reported in the run's zone binding.
func (c *Config) zoneHost() string {
	u, err := parseURI(c.URI)
	if err != nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = defaultPort
	}
	return strings.ToLower(net.JoinHostPort(u.Hostname(), port))
}

func (c *Config) timeout() time.Duration {
	return time.Duration(c.QueryTimeout) * time.Second
}

// assetMRN is the single place a Neo4j MRN is built, so assets, lineage, query plans and tools agree.
func (c *Config) assetMRN(assetType string, path ...string) string {
	return c.AssetMRN(assetType, provider, path...)
}

// wantDatabase reports whether discovery covers a database.
func (c *Config) wantDatabase(name string) bool {
	if len(c.Databases) == 0 {
		return name != systemDatabase
	}
	for _, d := range c.Databases {
		if d == name {
			return true
		}
	}
	return false
}

// writable reports whether tools may change a database.
func (c *Config) writable(name string) bool {
	for _, d := range c.WritableDatabases {
		if d == name {
			return true
		}
	}
	return false
}

func (s *Source) open(ctx context.Context, config *Config) (conn, error) {
	if s.connect != nil {
		return s.connect(ctx, config)
	}
	return dial(ctx, config)
}

// Validate checks the configuration without calling Neo4j.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Discover catalogues the server.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	c, err := s.open(ctx, config)
	if err != nil {
		return nil, err
	}
	defer c.close(ctx)

	result, err := discover(ctx, config, c)
	if err != nil {
		return nil, err
	}
	if host := config.zoneHost(); host != "" {
		result.ZoneBindings = []pluginsdk.ZoneBinding{{Provider: provider, Host: host, Zone: config.Zone}}
	}
	return result, nil
}
