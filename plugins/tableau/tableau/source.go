// Package tableau discovers workbooks, sheets, dashboards and data sources from Tableau Server and Tableau Cloud, with lineage from the database tables they read, and offers tools to read and run extract refreshes.
package tableau

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const provider = "Tableau"

// Config for the Tableau plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	ServerURL string `json:"server_url" label:"Server URL" description:"Tableau Server or Tableau Cloud address, such as https://prod-uk-a.online.tableau.com" validate:"required,url"`
	Site      string `json:"site,omitempty" description:"Site content URL, the part after /site/ in the browser address. Leave it empty for the default site of Tableau Server"`

	TokenName   string `json:"token_name,omitempty" group:"Authentication" label:"Personal access token name" description:"Name of a personal access token. Give the pipeline its own token: Tableau allows one session per token, so signing in with it elsewhere ends the pipeline's session"`
	TokenSecret string `json:"token_secret,omitempty" group:"Authentication" label:"Personal access token secret" description:"Secret of the personal access token" sensitive:"true"`
	ClientID    string `json:"client_id,omitempty" group:"Authentication" label:"Connected app client ID" description:"Client ID of a direct trust connected app"`
	SecretID    string `json:"secret_id,omitempty" group:"Authentication" label:"Connected app secret ID" description:"ID of the connected app's secret"`
	SecretValue string `json:"secret_value,omitempty" group:"Authentication" label:"Connected app secret value" description:"Value of the connected app's secret" sensitive:"true"`
	Username    string `json:"username,omitempty" group:"Authentication" description:"Tableau user the connected app signs in as"`

	DiscoverLineage bool `json:"discover_lineage" group:"Discovery" description:"Link database tables, data sources, workbooks, sheets and dashboards" default:"true"`
	ColumnLineage   bool `json:"column_lineage" group:"Discovery" description:"Map data source fields to the table columns they read" default:"true"`

	VerifySSL  bool   `json:"verify_ssl" group:"Advanced" label:"Verify SSL" description:"Verify the server's TLS certificate" default:"true"`
	APIVersion string `json:"api_version" group:"Advanced" label:"REST API version" description:"REST API version to call, such as 3.24 for Tableau Server 2024.2" default:"3.24"`
	PageSize   int    `json:"page_size" group:"Advanced" description:"Objects per page of the REST and Metadata APIs. Lower it when a run fails because the Metadata API returned partial results over its node limit" default:"100" validate:"min=1,max=1000"`

	// Tools bounds what tools may change. A runner sets it in its own config, so a caller choosing a tool cannot widen it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner" hidden:"true"`
}

var apiVersionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+$`)

func (c *Config) usesConnectedApp() bool {
	return c.ClientID != "" || c.SecretID != "" || c.SecretValue != ""
}

// Example configuration for the plugin
var _ = `
server_url: "https://prod-uk-a.online.tableau.com"
site: "analytics"
token_name: "marmot"
token_secret: "${TABLEAU_TOKEN_SECRET}"
tags:
  - "tableau"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "tableau",
		MarmotVersion: ">=0.13.0",
		Name:          "Tableau",
		Description:   "Discover workbooks, sheets, dashboards and data sources from Tableau Server and Tableau Cloud, with lineage from the tables they read",
		Icon:          "tableau",
		Category:      "dashboard",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn: []pluginsdk.SignInMethod{
			{
				ID: "token", Label: "Personal access token", Description: "Paste a personal access token's name and secret.",
				Fields: []string{"token_name", "token_secret"}, Required: []string{"token_name", "token_secret"}, Recommended: 1,
			},
			{
				ID: "connected_app", Label: "Connected app", Description: "Paste a direct trust connected app's IDs and secret, and the user it signs in as.",
				Fields: []string{"client_id", "secret_id", "secret_value", "username"}, Required: []string{"client_id", "secret_id", "secret_value", "username"},
			},
		},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkbookFields{}, "Workbook", "The metadata fields the plugin emits for Workbook assets."),
			pluginsdk.AssetSchemaOf(SheetFields{}, "Chart", "The metadata fields the plugin emits for Chart assets, one per worksheet."),
			pluginsdk.AssetSchemaOf(DashboardFields{}, "Dashboard", "The metadata fields the plugin emits for Dashboard assets."),
			pluginsdk.AssetSchemaOf(DataSourceFields{}, "Data Source", "The metadata fields the plugin emits for Data Source assets, published or embedded."),
			pluginsdk.AssetSchemaOf(FieldColumn{}, "Column", "The per-field entries in a data source's schema."),
		},
	}
}

// Source implements the Tableau plugin.
type Source struct {
	config *Config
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

func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	config.ServerURL = strings.TrimSuffix(strings.TrimSpace(config.ServerURL), "/")
	config.Site = strings.TrimSpace(config.Site)
	if config.APIVersion == "" {
		config.APIVersion = "3.24"
	}
	if config.PageSize == 0 {
		config.PageSize = 100
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if !apiVersionPattern.MatchString(config.APIVersion) {
		return nil, fmt.Errorf("api_version %q must look like 3.24", config.APIVersion)
	}
	if u, err := url.Parse(config.ServerURL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("server_url must be an http or https address")
	}
	if config.usesConnectedApp() {
		if config.ClientID == "" || config.SecretID == "" || config.SecretValue == "" || config.Username == "" {
			return nil, fmt.Errorf("a connected app needs client_id, secret_id, secret_value and username")
		}
		if config.TokenName != "" || config.TokenSecret != "" {
			return nil, fmt.Errorf("set either a personal access token or a connected app, not both")
		}
	} else if config.TokenName == "" || config.TokenSecret == "" {
		return nil, fmt.Errorf("token_name and token_secret are required, or a connected app's client_id, secret_id, secret_value and username")
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// Discover discovers Tableau content.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover cannot rely on state set by an earlier Validate call.
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, fmt.Errorf("validating config: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	c := newClient(s.config, 60*time.Second)
	if err := c.signIn(ctx, s.config); err != nil {
		return nil, err
	}
	defer c.signOut(ctx)

	d := newDiscovery(s.config)
	if err := d.read(ctx, c); err != nil {
		return nil, err
	}
	d.build()

	log.Info().Int("assets", len(d.assets)).Int("lineage", len(d.lineage)).Msg("Tableau discovery completed")

	return &pluginsdk.DiscoveryResult{
		Assets:       d.assets,
		Lineage:      d.lineage,
		ZoneBindings: zoneBindings(s.config),
	}, nil
}

// zoneBindings tells Marmot which zone the Tableau server this run connected to is.
func zoneBindings(cfg *Config) []pluginsdk.ZoneBinding {
	u, err := url.Parse(cfg.ServerURL)
	if err != nil || u.Hostname() == "" {
		return nil
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	return []pluginsdk.ZoneBinding{{Provider: provider, Host: net.JoinHostPort(strings.ToLower(u.Hostname()), port), Zone: cfg.Zone}}
}
