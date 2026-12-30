// Package databricks discovers a Databricks workspace over its REST API: the Unity Catalog objects it can see, its jobs, Lakeflow Declarative Pipelines, SQL warehouses and dashboards, and the lineage Unity Catalog records between them. It also runs read queries and data previews on a SQL warehouse, offers typed tools that run, cancel and repair jobs, start and stop warehouses and start pipeline updates, and watches for failed job runs.
package databricks

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// ucProvider is the provider of every Unity Catalog object. It is the Unity Catalog plugin's provider string, so a table this plugin finds has the same MRN as the one that plugin finds and the two merge into one asset.
const ucProvider = "Unity Catalog"

// provider is the provider of the workspace's own objects: jobs, pipelines, warehouses and dashboards.
const provider = "Databricks"

// Lineage sources a pipeline can choose.
const (
	lineageAPI          = "api"
	lineageSystemTables = "system_tables"
	lineageNone         = "none"
)

// Config for the Databricks plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	Host string `json:"host" label:"Workspace URL" description:"The workspace URL, such as https://dbc-a1b2c3d4-e5f6.cloud.databricks.com" validate:"required,url"`
	// WarehouseID is untagged because queries, previews and system table lineage need it, though discovery does not.
	WarehouseID string `json:"warehouse_id,omitempty" label:"SQL warehouse ID" description:"The SQL warehouse that runs queries, data previews and system table lineage. Leave empty to turn them off"`

	// Token, ClientID and ClientSecret are asked for only without a connection: connected, Marmot sets Token to an OAuth access token before every call.
	Token        string `json:"token,omitempty" group:"Authentication" label:"Personal access token" description:"A personal access token. Leave empty to sign in as a service principal" sensitive:"true" show_when:"connection:unset"`
	ClientID     string `json:"client_id,omitempty" group:"Authentication" label:"Service principal" description:"The application ID of the service principal to sign in as, with its OAuth secret or through a federation policy that trusts this pipeline" show_when:"connection:unset"`
	ClientSecret string `json:"client_secret,omitempty" group:"Authentication" label:"OAuth secret" description:"The service principal's OAuth secret, for machine-to-machine sign-in" sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Databricks" stores. It is not a credential the plugin uses: Marmot trades it for an access token in Token before each call.
	Connection string `json:"connection,omitempty" label:"Databricks connection" description:"Set by Marmot when the pipeline is connected to Databricks." hidden:"true" sensitive:"true"`

	Catalogs        []string `json:"catalogs,omitempty" group:"Discovery" description:"Catalogs to discover. Leave empty for every catalog the principal can see"`
	ExcludeCatalogs []string `json:"exclude_catalogs,omitempty" group:"Discovery" description:"Catalogs to skip" default:"[\"system\",\"__databricks_internal\",\"samples\"]"`

	IncludeColumns    bool `json:"include_columns" group:"Discovery" description:"Whether to record each table's columns" default:"true"`
	IncludeVolumes    bool `json:"include_volumes" group:"Discovery" description:"Whether to discover volumes" default:"true"`
	IncludeFunctions  bool `json:"include_functions" group:"Discovery" description:"Whether to discover functions" default:"true"`
	IncludeModels     bool `json:"include_models" group:"Discovery" description:"Whether to discover registered models" default:"true"`
	IncludeJobs       bool `json:"include_jobs" group:"Discovery" description:"Whether to discover jobs" default:"true"`
	IncludePipelines  bool `json:"include_pipelines" group:"Discovery" description:"Whether to discover Lakeflow Declarative Pipelines" default:"true"`
	IncludeWarehouses bool `json:"include_warehouses" group:"Discovery" label:"Include SQL warehouses" description:"Whether to discover SQL warehouses" default:"true"`
	IncludeDashboards bool `json:"include_dashboards" group:"Discovery" description:"Whether to discover AI/BI dashboards" default:"true"`
	IncludeRunHistory bool `json:"include_run_history" group:"Discovery" description:"Whether to record each job's recent runs" default:"true"`

	LineageSource        string `json:"lineage_source,omitempty" group:"Discovery" description:"Where table lineage comes from: api reads the lineage API one table at a time, system_tables queries system.access.table_lineage and system.access.column_lineage through the SQL warehouse, and none skips lineage" default:"api" validate:"omitempty,oneof=api system_tables none"`
	IncludeColumnLineage bool   `json:"include_column_lineage" group:"Discovery" description:"Whether to record which columns each column is derived from. Through the lineage API this makes one request per column"`

	LineageDays     int `json:"lineage_days,omitempty" group:"Advanced" description:"Days of history the lineage system tables are read over" default:"90" validate:"omitempty,min=1,max=395"`
	RunHistoryLimit int `json:"run_history_limit,omitempty" group:"Advanced" description:"Recent runs recorded for each job" default:"25" validate:"omitempty,min=1,max=25"`
	PageSize        int `json:"page_size,omitempty" group:"Advanced" description:"Objects requested per API page" default:"100" validate:"omitempty,min=1,max=100"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which jobs, pipelines and warehouses tools may change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner"`
}

// Example configuration for the plugin
var _ = `
host: "https://dbc-a1b2c3d4-e5f6.cloud.databricks.com"
client_id: "6b2f0c1e-0000-4000-8000-000000000000"
client_secret: "${DATABRICKS_CLIENT_SECRET}"
warehouse_id: "4b9b953939869799"
catalogs:
  - "shop"
lineage_source: "api"
include_column_lineage: true
tools:
  job_ids: [1001]
  warehouse_ids: ["4b9b953939869799"]
tags:
  - "databricks"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "databricks",
		MarmotVersion: ">=0.13.0",
		Name:          "Databricks",
		Description:   "Discover Unity Catalog tables, jobs, pipelines, SQL warehouses and dashboards from a Databricks workspace, with their lineage",
		Icon:          "databricks",
		Category:      "data-warehouse",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Statistics", "Run History", "Query", "Data Preview", "Tools", "Triggers"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(CatalogFields{}, "Catalog", "The metadata fields emitted for catalog assets."),
			pluginsdk.AssetSchemaOf(TableFields{}, "Table", "The metadata fields emitted for table and view assets."),
			pluginsdk.AssetSchemaOf(ColumnFields{}, "Column", "The per-column fields embedded in an asset's schema."),
			pluginsdk.AssetSchemaOf(VolumeFields{}, "Volume", "The metadata fields emitted for volume assets."),
			pluginsdk.AssetSchemaOf(FunctionFields{}, "Function", "The metadata fields emitted for function assets."),
			pluginsdk.AssetSchemaOf(ModelFields{}, "Model", "The metadata fields emitted for registered model assets."),
			pluginsdk.AssetSchemaOf(JobFields{}, "Job", "The metadata fields emitted for job assets."),
			pluginsdk.AssetSchemaOf(PipelineFields{}, "Pipeline", "The metadata fields emitted for pipeline assets."),
			pluginsdk.AssetSchemaOf(WarehouseFields{}, "Warehouse", "The metadata fields emitted for SQL warehouse assets."),
			pluginsdk.AssetSchemaOf(DashboardFields{}, "Dashboard", "The metadata fields emitted for dashboard assets."),
		},
	}
}

// Source is the Databricks plugin.
type Source struct {
	config *Config
	// sleep waits between polls and retries; tests replace it.
	sleep func(ctx context.Context, d time.Duration) error
	// httpClient, when set, replaces the SDK's client, for tests against a TLS fake.
	httpClient *http.Client
}

// boolDefaults are the switches that default to true. Go's zero value cannot tell an unset switch from false, so each is set only when its key is absent (R-PLUGIN-3).
var boolDefaults = []string{
	"include_columns", "include_volumes", "include_functions", "include_models",
	"include_jobs", "include_pipelines", "include_warehouses", "include_dashboards", "include_run_history",
}

// parseConfig unmarshals and checks a raw config without touching the Source, so the query, tool and trigger paths, which may run at once for several sources, never share one.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	applyDefaults(config, rawConfig)

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := config.validateAuth(rawConfig); err != nil {
		return nil, err
	}
	if config.LineageSource == lineageSystemTables && config.WarehouseID == "" {
		return nil, invalid("warehouse_id", "lineage from the system tables runs on a SQL warehouse; set one or choose the lineage API")
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// applyDefaults sets every default explicitly (R-PLUGIN-2): the default tags only document them.
func applyDefaults(config *Config, rawConfig pluginsdk.RawConfig) {
	config.Host = strings.TrimSuffix(strings.TrimSpace(config.Host), "/")
	if _, set := rawConfig["exclude_catalogs"]; !set {
		config.ExcludeCatalogs = []string{"system", "__databricks_internal", "samples"}
	}
	for _, key := range boolDefaults {
		if _, set := rawConfig[key]; set {
			continue
		}
		switch key {
		case "include_columns":
			config.IncludeColumns = true
		case "include_volumes":
			config.IncludeVolumes = true
		case "include_functions":
			config.IncludeFunctions = true
		case "include_models":
			config.IncludeModels = true
		case "include_jobs":
			config.IncludeJobs = true
		case "include_pipelines":
			config.IncludePipelines = true
		case "include_warehouses":
			config.IncludeWarehouses = true
		case "include_dashboards":
			config.IncludeDashboards = true
		case "include_run_history":
			config.IncludeRunHistory = true
		}
	}
	if config.LineageSource == "" {
		config.LineageSource = lineageAPI
	}
	if config.LineageDays == 0 {
		config.LineageDays = 90
	}
	if config.RunHistoryLimit == 0 {
		config.RunHistoryLimit = 25
	}
	if config.PageSize == 0 {
		config.PageSize = 100
	}
}

// validateAuth requires exactly one way to sign in: a personal access token, a service principal's OAuth secret or Marmot's identity.
func (c *Config) validateAuth(rawConfig pluginsdk.RawConfig) error {
	u, err := url.Parse(c.Host)
	if err != nil || u.Host == "" {
		return invalid("host", "must be the workspace URL, such as https://dbc-a1b2c3d4-e5f6.cloud.databricks.com")
	}
	if u.Scheme != "https" {
		return invalid("host", "must be an https URL: the workspace is only served over TLS and the plugin sends credentials to it")
	}
	if c.Connection != "" {
		// Marmot writes the connection's access token into Token before each call; without it the plugin says so when it first signs in.
		if c.ClientSecret != "" {
			return invalid("client_secret", "a pipeline connected to Databricks needs no OAuth secret; remove it")
		}
		return nil
	}
	if pluginsdk.Federated(rawConfig) {
		return federate(c, rawConfig)
	}
	switch {
	case c.Token != "" && (c.ClientID != "" || c.ClientSecret != ""):
		return invalid("token", "set a personal access token or a service principal, not both")
	case c.Token != "":
		return nil
	case c.ClientID != "" && c.ClientSecret != "":
		return nil
	case c.ClientID != "":
		return invalid("client_secret", "is required to sign in as a service principal")
	case c.ClientSecret != "":
		return invalid("client_id", "is required with an OAuth secret")
	}
	return invalid("token", "set a personal access token, or a service principal's ID and OAuth secret")
}

func invalid(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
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

// Discover reads the workspace and returns its assets, lineage, statistics and run history. Any read that fails fails the run, so a denied listing never withdraws what the catalog already holds (R-PLUGIN-8).
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	client, err := s.newClient(ctx, s.config, rawConfig, "")
	if err != nil {
		return nil, err
	}
	d := newDiscovery(s.config, client)

	log.Debug().Str("host", s.config.Host).Msg("Starting Databricks discovery")

	if err := d.discoverUnityCatalog(ctx); err != nil {
		return nil, err
	}
	if s.config.IncludeJobs {
		if err := d.discoverJobs(ctx); err != nil {
			return nil, err
		}
	}
	if s.config.IncludePipelines {
		if err := d.discoverPipelines(ctx); err != nil {
			return nil, err
		}
	}
	if s.config.IncludeWarehouses {
		if err := d.discoverWarehouses(ctx); err != nil {
			return nil, err
		}
	}
	if s.config.IncludeDashboards {
		if err := d.discoverDashboards(ctx); err != nil {
			return nil, err
		}
	}

	// Every object is known by now, so references between them resolve against this run's own assets.
	d.buildReferenceLineage()
	d.buildWorkspaceLineage()
	switch s.config.LineageSource {
	case lineageAPI:
		if err := d.apiLineage(ctx); err != nil {
			return nil, err
		}
	case lineageSystemTables:
		if err := d.systemTableLineage(ctx); err != nil {
			return nil, err
		}
	}

	log.Info().
		Int("assets", len(d.assets)).
		Int("lineages", len(d.lineage)).
		Int("statistics", len(d.statistics)).
		Msg("Databricks discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:       d.assets,
		Lineage:      d.lineage,
		Statistics:   d.statistics,
		RunHistory:   d.runHistory,
		ZoneBindings: s.zoneBindings(),
	}, nil
}

// zoneBindings names the workspace host so other plugins' host hints for it land in this zone, for both providers this plugin names assets under.
func (s *Source) zoneBindings() []pluginsdk.ZoneBinding {
	u, err := url.Parse(s.config.Host)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	host := strings.ToLower(u.Hostname()) + ":" + port
	return []pluginsdk.ZoneBinding{
		{Provider: ucProvider, Host: host, Zone: s.config.Zone},
		{Provider: provider, Host: host, Zone: s.config.Zone},
	}
}

// wantsCatalog applies the catalogs allow list and the exclude list.
func (c *Config) wantsCatalog(name string) bool {
	for _, excluded := range c.ExcludeCatalogs {
		if strings.EqualFold(excluded, name) {
			return false
		}
	}
	if len(c.Catalogs) == 0 {
		return true
	}
	for _, wanted := range c.Catalogs {
		if strings.EqualFold(wanted, name) {
			return true
		}
	}
	return false
}

func (s *Source) sleeper() func(ctx context.Context, d time.Duration) error {
	if s.sleep != nil {
		return s.sleep
	}
	return sleepContext
}

func sleepContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
