// Package spanner catalogues Google Cloud Spanner: the instances in a project, their databases in either dialect, and each database's tables, views, change streams and sequences read from INFORMATION_SCHEMA, with lineage from interleaving, foreign keys and change streams. It also answers read-only data queries, previews tables and offers typed tools to read a database's schema, operations and backups and to back up an allow-listed database.
package spanner

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// provider is the service string every Spanner asset carries.
const provider = "Spanner"

// Asset types.
const (
	typeInstance     = "Instance"
	typeDatabase     = "Database"
	typeTable        = "Table"
	typeView         = "View"
	typeChangeStream = "ChangeStream"
	typeSequence     = "Sequence"
)

// Config for the Spanner plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.GCPConfig  `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	ProjectID string `json:"project_id" label:"Project ID" description:"Google Cloud project that holds the Spanner instances." validate:"required"`

	Instances             []string `json:"instances,omitempty" group:"Discovery" label:"Instances" description:"Only catalog these instances, by ID. Leave empty for every instance in the project."`
	Databases             []string `json:"databases,omitempty" group:"Discovery" label:"Databases" description:"Only catalog databases with these IDs, in any of the instances. Leave empty for every database."`
	IncludeViews          bool     `json:"include_views" group:"Discovery" label:"Views" description:"Catalog views with their SQL." default:"true"`
	IncludeChangeStreams  bool     `json:"include_change_streams" group:"Discovery" label:"Change streams" description:"Catalog change streams, with lineage from the tables they watch." default:"true"`
	IncludeSequences      bool     `json:"include_sequences" group:"Discovery" label:"Sequences" description:"Catalog sequences." default:"true"`
	IncludeForeignKeyEdge bool     `json:"include_foreign_key_lineage" group:"Discovery" label:"Foreign key lineage" description:"Add a lineage edge from each table to the tables its foreign keys reference." default:"true"`

	QueryInstance string `json:"query_instance,omitempty" group:"Discovery" label:"Query instance" description:"Instance that data queries run against when this source answers queries. Defaults to the only configured instance."`
	QueryDatabase string `json:"query_database,omitempty" group:"Discovery" label:"Query database" description:"Database that data queries run against when this source answers queries. Defaults to the only configured database."`

	DatabaseRole string `json:"database_role,omitempty" group:"Advanced" label:"Database role" description:"Fine-grained access control role to read schemas and data as. Leave empty to use the database-level IAM permissions of the credentials."`
	EmulatorHost string `json:"emulator_host,omitempty" group:"Advanced" label:"Emulator host" description:"host:port of a Spanner emulator's gRPC endpoint. Connects without TLS or credentials."`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" label:"Tools" description:"Which databases tools may back up. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
project_id: "company-prod"
instances:
  - "orders"
credentials:
  credentials_file: "/etc/marmot/spanner-service-account.json"
query_database: "orders-db"
tags:
  - "spanner"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "spanner",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Google Cloud Spanner",
		Description:   "Discover instances, databases, tables, views, change streams and sequences from Google Cloud Spanner, with lineage from interleaving, foreign keys and change streams",
		Icon:          "spanner",
		Category:      "database",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Query", "Data Preview", "Tools"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		SignIn:        []pluginsdk.SignInMethod{pluginsdk.GCPIdentitySignIn()},
		AssetSchemas:  assetSchemas(),
	}
}

// Source implements the Spanner plugin.
type Source struct {
	// connect replaces the Google clients in tests.
	connect func(ctx context.Context, config *Config) (backend, error)
	// now replaces the clock backup expiry is counted from, for tests.
	now func() time.Time
}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
)

// idPattern is the shape of a Spanner instance or database ID: instance IDs are 2 to 64 characters and database IDs 2 to 30, lower case, starting with a letter.
const idPattern = `[a-z][a-z0-9_-]{0,62}[a-z0-9]`

var (
	idRegexp      = regexp.MustCompile(`^` + idPattern + `$`)
	projectRegexp = regexp.MustCompile(`^[a-z0-9.:-]+$`)
)

// loadConfig decodes, defaults and validates a raw config without touching the Source, so concurrent query and tool calls each work from their own copy.
func loadConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, raw)

	config.ProjectID = strings.TrimSpace(config.ProjectID)
	config.EmulatorHost = strings.TrimSpace(config.EmulatorHost)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if !projectRegexp.MatchString(config.ProjectID) {
		return nil, invalid("project_id", fmt.Sprintf("%q is not a Google Cloud project ID", config.ProjectID))
	}
	for _, id := range config.Instances {
		if !idRegexp.MatchString(id) {
			return nil, invalid("instances", fmt.Sprintf("%q is not a Spanner instance ID", id))
		}
	}
	for _, id := range config.Databases {
		if !idRegexp.MatchString(id) {
			return nil, invalid("databases", fmt.Sprintf("%q is not a Spanner database ID", id))
		}
	}
	for key, id := range map[string]string{"query_instance": config.QueryInstance, "query_database": config.QueryDatabase} {
		if id != "" && !idRegexp.MatchString(id) {
			return nil, invalid(key, fmt.Sprintf("%q is not a Spanner ID", id))
		}
	}
	if config.EmulatorHost != "" {
		if config.Credentials.CredentialsJSON != "" || config.Credentials.CredentialsFile != "" || config.Credentials.WorkloadIdentityProvider != "" {
			return nil, invalid("emulator_host", "cannot be combined with credentials: an emulator has no Google account to sign in to")
		}
		if strings.Contains(config.EmulatorHost, "/") {
			return nil, invalid("emulator_host", "must be host:port, without a scheme or path")
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	if err := config.GCPConfig.Federate(raw); err != nil {
		return nil, err
	}
	return config, nil
}

func invalid(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// Validate checks the configuration without calling Google.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// backendFor connects to Spanner, or to the test double.
func (s *Source) backendFor(ctx context.Context, config *Config) (backend, error) {
	if s.connect != nil {
		return s.connect(ctx, config)
	}
	return newGoogleBackend(ctx, config)
}

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// Discover catalogues the project's instances and databases.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	b, err := s.backendFor(ctx, config)
	if err != nil {
		return nil, err
	}
	defer b.Close()

	d := newDiscovery(config, b)
	if err := d.run(ctx); err != nil {
		return nil, err
	}
	return d.result(), nil
}

// assetMRN is the single place a Spanner MRN is built, so assets, lineage, query plans and tools agree. The path runs from the project down: instance IDs are unique only within a project, database IDs within an instance and table names within a database, and a table outside the default schema carries its schema.
func (c *Config) assetMRN(assetType string, path ...string) string {
	return c.AssetMRN(assetType, provider, append([]string{c.ProjectID}, path...)...)
}

// objectMRN names an object inside a database, leaving the default schema out of the path.
func (c *Config) objectMRN(assetType, instance, database, schema, name string) string {
	if schema == "" {
		return c.assetMRN(assetType, instance, database, name)
	}
	return c.assetMRN(assetType, instance, database, schema, name)
}

// wantInstance reports whether an instance is in scope.
func (c *Config) wantInstance(id string) bool {
	return len(c.Instances) == 0 || contains(c.Instances, id)
}

// wantDatabase reports whether a database is in scope.
func (c *Config) wantDatabase(id string) bool {
	return len(c.Databases) == 0 || contains(c.Databases, id)
}

// queryTarget is the instance and database data queries run against: the query settings, else the only configured instance and database.
func (c *Config) queryTarget() (string, string, error) {
	instance, database := c.QueryInstance, c.QueryDatabase
	if instance == "" && len(c.Instances) == 1 {
		instance = c.Instances[0]
	}
	if database == "" && len(c.Databases) == 1 {
		database = c.Databases[0]
	}
	switch {
	case instance == "":
		return "", "", invalid("query_instance", "set the instance data queries run against")
	case database == "":
		return "", "", invalid("query_database", "set the database data queries run against")
	}
	return instance, database, nil
}

func contains(list []string, v string) bool {
	for _, item := range list {
		if item == v {
			return true
		}
	}
	return false
}
