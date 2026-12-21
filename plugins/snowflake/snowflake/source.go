// Package snowflake catalogues a Snowflake account through its SQL API v2: databases, schemas, tables (dynamic, external and event tables included), views and materialised views with their columns and tags, stages, pipes, streams, tasks, functions, procedures and warehouses, with lineage from object dependencies and access history. It also answers read-only data queries, previews tables, offers typed tools for warehouses, tasks, dynamic tables and table grants, and watches for failed task runs.
package snowflake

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

const provider = "Snowflake"

// Asset types. Dynamic, external and event tables are Tables and materialised views are Views, with the kind in object_type, so the MRN of a table is the same whichever tool names it.
const (
	typeDatabase  = "Database"
	typeSchema    = "Schema"
	typeTable     = "Table"
	typeView      = "View"
	typeStage     = "Stage"
	typePipe      = "Pipe"
	typeStream    = "Stream"
	typeTask      = "Task"
	typeFunction  = "Function"
	typeProcedure = "Procedure"
	typeWarehouse = "Warehouse"
)

const (
	defaultLookbackDays     = 7
	defaultStatementTimeout = 300
)

// systemDatabases are left out unless the config names them: SNOWFLAKE holds the account's own usage views and SNOWFLAKE_SAMPLE_DATA is a shared sample.
var systemDatabases = map[string]bool{"SNOWFLAKE": true, "SNOWFLAKE_SAMPLE_DATA": true}

// Config for the Snowflake plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Account string `json:"account" label:"Account identifier" description:"Your account identifier, such as myorg-analytics, or an account locator with its region, such as xy12345.eu-west-1." validate:"required"`

	// User, PrivateKey, Token and TokenType are asked for only without a connection: connected, Marmot sets Token to an OAuth access token from the Snowflake connection before every run.
	User       string `json:"user,omitempty" label:"User" description:"The Snowflake user to sign in as with a key pair." show_when:"connection:unset"`
	PrivateKey string `json:"private_key,omitempty" group:"Authentication" label:"Private key" description:"The user's unencrypted RSA private key in PEM form, whose public key is set with ALTER USER ... SET RSA_PUBLIC_KEY. Encrypted keys are refused." sensitive:"true" show_when:"connection:unset"`
	Token      string `json:"token,omitempty" group:"Authentication" label:"Token" description:"A programmatic access token or an OAuth access token, to sign in without a key pair." sensitive:"true" show_when:"connection:unset"`
	TokenType  string `json:"token_type,omitempty" group:"Authentication" label:"Token type" description:"Whether the token is a programmatic access token or an OAuth access token." default:"programmatic_access_token" validate:"omitempty,oneof=programmatic_access_token oauth" show_when:"token:set"`
	// Connection is what "Connect to Snowflake" stores. It is not a credential: Marmot trades it for an OAuth access token and sets Token.
	Connection string `json:"connection,omitempty" label:"Snowflake connection" description:"Set by Marmot when the pipeline is connected to Snowflake." hidden:"true" sensitive:"true"`

	Role      string `json:"role,omitempty" label:"Role" description:"The role statements run as. Leave empty for the user's default role."`
	Warehouse string `json:"warehouse,omitempty" label:"Warehouse" description:"The warehouse that runs discovery, lineage and data queries. Leave empty for the user's default warehouse."`

	Databases              []string `json:"databases,omitempty" group:"Discovery" label:"Databases" description:"Only catalogue these databases, by name as Snowflake stores it. Leave empty for every database the role can see."`
	ExcludeSystemDatabases bool     `json:"exclude_system_databases" group:"Discovery" label:"Skip system databases" description:"Leave out the SNOWFLAKE and SNOWFLAKE_SAMPLE_DATA databases unless they are named." default:"true"`
	LineageLookbackDays    int      `json:"lineage_lookback_days,omitempty" group:"Discovery" label:"Lineage lookback in days" description:"How many days of access history to read lineage from." default:"7" validate:"omitempty,min=1,max=365"`

	IncludeStages        bool `json:"include_stages" group:"Discovery" label:"Stages" description:"Catalogue stages." default:"true"`
	IncludePipes         bool `json:"include_pipes" group:"Discovery" label:"Pipes" description:"Catalogue Snowpipe pipes." default:"true"`
	IncludeStreams       bool `json:"include_streams" group:"Discovery" label:"Streams" description:"Catalogue streams." default:"true"`
	IncludeTasks         bool `json:"include_tasks" group:"Discovery" label:"Tasks" description:"Catalogue tasks." default:"true"`
	IncludeDynamicTables bool `json:"include_dynamic_tables" group:"Discovery" label:"Dynamic table settings" description:"Read each dynamic table's target lag, refresh mode and warehouse." default:"true"`
	IncludeFunctions     bool `json:"include_functions" group:"Discovery" label:"Functions and procedures" description:"Catalogue user-defined functions and stored procedures." default:"true"`
	IncludeWarehouses    bool `json:"include_warehouses" group:"Discovery" label:"Warehouses" description:"Catalogue warehouses." default:"true"`
	IncludeTags          bool `json:"include_tags" group:"Discovery" label:"Object tags" description:"Read object and column tags from the account usage views. Without IMPORTED PRIVILEGES ON DATABASE SNOWFLAKE, turn this off or the run fails." default:"true"`
	IncludeLineage       bool `json:"include_lineage" group:"Discovery" label:"Lineage" description:"Read lineage from object dependencies and access history in the account usage views. Without IMPORTED PRIVILEGES ON DATABASE SNOWFLAKE, turn this off or the run fails." default:"true"`

	URL              string `json:"url,omitempty" group:"Advanced" label:"Account URL" description:"The address to reach Snowflake at, such as a private connectivity address. Leave empty for the account's own address."`
	StatementTimeout int    `json:"statement_timeout_seconds,omitempty" group:"Advanced" label:"Statement timeout in seconds" description:"How long Snowflake may run one statement before cancelling it." default:"300" validate:"omitempty,min=1,max=3600"`
}

// Example configuration for the plugin
var _ = `
account: "myorg-analytics"
user: "MARMOT"
private_key: "${SNOWFLAKE_PRIVATE_KEY}"
role: "MARMOT_READER"
warehouse: "MARMOT_WH"
databases:
  - "ANALYTICS"
tags:
  - "snowflake"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "snowflake",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeNetwork,
		Name:          "Snowflake",
		Description:   "Discover databases, tables, views, pipelines and warehouses from Snowflake, with lineage from its access history",
		Icon:          "snowflake",
		Category:      "data-warehouse",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Statistics", "Query", "Data Preview", "Tools", "Triggers"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas:  assetSchemas(),
	}
}

// Source implements the Snowflake plugin.
type Source struct {
	// sleep replaces the waits between polls and retries, for tests.
	sleep func(context.Context, time.Duration) error
	// now replaces the clock key-pair JWTs are stamped with, for tests.
	now func() time.Time
}

var _ pluginsdk.Source = (*Source)(nil)

// loadConfig decodes, defaults and validates a raw config without touching the Source, so concurrent query and tool calls each work from their own copy.
func loadConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// Go's zero value for a missing bool is false, so options documented as defaulting to true are switched on here unless the config sets them.
	for key, field := range map[string]*bool{
		"exclude_system_databases": &config.ExcludeSystemDatabases,
		"include_stages":           &config.IncludeStages,
		"include_pipes":            &config.IncludePipes,
		"include_streams":          &config.IncludeStreams,
		"include_tasks":            &config.IncludeTasks,
		"include_dynamic_tables":   &config.IncludeDynamicTables,
		"include_functions":        &config.IncludeFunctions,
		"include_warehouses":       &config.IncludeWarehouses,
		"include_tags":             &config.IncludeTags,
		"include_lineage":          &config.IncludeLineage,
	} {
		if _, ok := raw[key]; !ok {
			*field = true
		}
	}
	if config.TokenType == "" {
		config.TokenType = "programmatic_access_token"
	}
	if config.LineageLookbackDays == 0 {
		config.LineageLookbackDays = defaultLookbackDays
	}
	if config.StatementTimeout == 0 {
		config.StatementTimeout = defaultStatementTimeout
	}
	config.Account = strings.TrimSpace(config.Account)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if _, err := config.baseURL(); err != nil {
		return nil, err
	}
	if config.Connection == "" {
		switch {
		case config.PrivateKey != "" && config.Token != "":
			return nil, invalid("token", "give either a private key or a token, not both")
		case config.PrivateKey != "":
			if config.User == "" {
				return nil, invalid("user", "key-pair authentication needs the user the key belongs to")
			}
			if _, err := parsePrivateKey(config.PrivateKey); err != nil {
				return nil, invalid("private_key", err.Error())
			}
		case config.Token == "":
			return nil, invalid("private_key", "set a private key or a token, or connect the pipeline to Snowflake")
		}
	}
	return config, nil
}

func invalid(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// errConnectionNotExchanged is returned for a connected config that no Marmot traded for a token.
var errConnectionNotExchanged = errors.New("this pipeline is connected to Snowflake, which this Marmot cannot use; set a private key or a token instead")

// authenticator picks the credential to call Snowflake with. A connected pipeline signs in with the OAuth access token Marmot set from the connection.
func (c *Config) authenticator() (authenticator, error) {
	if c.Connection != "" {
		if c.Token == "" {
			return nil, errConnectionNotExchanged
		}
		return staticToken{value: c.Token, kind: tokenOAuth}, nil
	}
	if c.PrivateKey != "" {
		return newKeyPair(c.PrivateKey, c.Account, c.User)
	}
	if c.TokenType == "oauth" {
		return staticToken{value: c.Token, kind: tokenOAuth}, nil
	}
	return staticToken{value: c.Token, kind: tokenPAT}, nil
}

// baseURL is the account's address: the configured URL, or https://<account>.snowflakecomputing.com with the account in lower case and underscores as hyphens, as Snowflake's host names are. A plain http URL is accepted only for a loopback address, for local emulators.
func (c *Config) baseURL() (*url.URL, error) {
	if c.URL == "" {
		host := strings.TrimSuffix(strings.ToLower(c.Account), ".snowflakecomputing.com")
		host = strings.ReplaceAll(host, "_", "-")
		if host == "" || strings.ContainsAny(host, "/:@?# ") {
			return nil, invalid("account", "is not an account identifier")
		}
		return &url.URL{Scheme: "https", Host: host + ".snowflakecomputing.com"}, nil
	}
	u, err := url.Parse(strings.TrimRight(c.URL, "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || (u.Path != "" && u.Path != "/") {
		return nil, invalid("url", "must be an address such as https://myorg-analytics.privatelink.snowflakecomputing.com")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopback(u.Hostname()) {
			return nil, invalid("url", "must use https unless it is a loopback address")
		}
	default:
		return nil, invalid("url", "must use https")
	}
	u.Path = ""
	return u, nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// zoneHost is the host and port reported in the run's zone binding.
func (c *Config) zoneHost() string {
	u, err := c.baseURL()
	if err != nil {
		return ""
	}
	port := u.Port()
	if port == "" {
		port = "443"
		if u.Scheme == "http" {
			port = "80"
		}
	}
	return strings.ToLower(net.JoinHostPort(u.Hostname(), port))
}

// newClient builds a SQL API client for a config.
func (s *Source) newClient(ctx context.Context, config *Config) (*client, error) {
	base, err := config.baseURL()
	if err != nil {
		return nil, err
	}
	auth, err := config.authenticator()
	if err != nil {
		return nil, err
	}
	c := &client{
		base:      base,
		http:      pluginsdk.HTTPClient(ctx),
		auth:      auth,
		warehouse: config.Warehouse,
		role:      config.Role,
		timeout:   config.StatementTimeout,
		now:       time.Now,
		sleep:     sleepCtx,
	}
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	if s.now != nil {
		c.now = s.now
	}
	return c, nil
}

// assetMRN is the single place a Snowflake MRN is built, so assets, lineage, statistics, query plans and tools agree.
func (c *Config) assetMRN(assetType string, path ...string) string {
	return c.AssetMRN(assetType, provider, path...)
}

// wantDatabase reports whether a database is in scope.
func (c *Config) wantDatabase(name string) bool {
	if len(c.Databases) > 0 {
		for _, d := range c.Databases {
			if d == name {
				return true
			}
		}
		return false
	}
	return !(c.ExcludeSystemDatabases && systemDatabases[name])
}

// Validate checks the configuration without calling Snowflake.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Discover catalogues the account.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	c, err := s.newClient(ctx, config)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	d := newDiscovery(config, c)
	if err := d.run(ctx); err != nil {
		return nil, err
	}
	return d.result(), nil
}
