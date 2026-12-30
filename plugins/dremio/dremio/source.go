// Package dremio catalogues a Dremio Software cluster or Dremio Cloud project through its REST API: sources, spaces, folders, tables and views with their columns, wikis, tags and reflections, with lineage from each view to the datasets it reads and from each table to the asset the source's own Marmot plugin gives it. It also answers read-only data queries, previews datasets, offers typed tools for jobs, reflections and metadata, and watches for failed reflection refreshes and jobs.
package dremio

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const provider = "Dremio"

// Asset types.
const (
	typeSource = "Source"
	typeSpace  = "Space"
	typeFolder = "Folder"
	typeTable  = "Table"
	typeView   = "View"
)

const (
	defaultQueryTimeout = 300
	defaultConcurrency  = 8
)

// Config for the Dremio plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL       string `json:"url" label:"Dremio URL" description:"The address of your Dremio cluster, such as https://dremio.example.com:9047, or of the Dremio Cloud API, https://api.dremio.cloud or https://api.eu.dremio.cloud." validate:"required"`
	ProjectID string `json:"project_id,omitempty" label:"Project ID" description:"The Dremio Cloud project to catalogue. Leave empty for Dremio Software."`

	Token    string `json:"token,omitempty" group:"Authentication" label:"Personal access token" description:"A personal access token for the user Marmot signs in as." sensitive:"true"`
	Username string `json:"username,omitempty" group:"Authentication" label:"Username" description:"The Dremio Software user to sign in as with a password, instead of a token."`
	Password string `json:"password,omitempty" group:"Authentication" label:"Password" description:"The password of that user." sensitive:"true" show_when:"username:set"`

	Sources            []string `json:"sources,omitempty" group:"Discovery" label:"Sources" description:"Only catalogue these sources, by name. Leave empty for every source the user can see."`
	Spaces             []string `json:"spaces,omitempty" group:"Discovery" label:"Spaces" description:"Only catalogue these spaces, by name. Leave empty for every space the user can see."`
	IncludeSources     bool     `json:"include_sources" group:"Discovery" label:"Sources and their tables" description:"Catalogue sources and the tables in them." default:"true"`
	IncludeSpaces      bool     `json:"include_spaces" group:"Discovery" label:"Spaces and their views" description:"Catalogue spaces and the folders and views in them." default:"true"`
	IncludeHomeSpaces  bool     `json:"include_home_spaces" group:"Discovery" label:"Home spaces" description:"Catalogue users' home spaces." default:"false"`
	IncludeWikis       bool     `json:"include_wikis" group:"Discovery" label:"Wikis" description:"Use each object's wiki as its description." default:"true"`
	IncludeTags        bool     `json:"include_tags" group:"Discovery" label:"Dremio tags" description:"Copy the tags on tables and views." default:"true"`
	IncludeReflections bool     `json:"include_reflections" group:"Discovery" label:"Reflections" description:"List each dataset's reflections in its metadata." default:"true"`
	IncludeLineage     bool     `json:"include_lineage" group:"Discovery" label:"Lineage" description:"Link views to the datasets they read and tables to the assets of the systems behind them." default:"true"`

	SourceZones map[string]string `json:"source_zones,omitempty" group:"Discovery" label:"Zones of the systems behind sources" description:"For each Dremio source, by name, the zone of the Marmot pipeline that catalogues the system behind it, so tables link to its assets. A source left out is matched by its host."`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which datasets and sources tools may change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner"`

	QueryTimeout int `json:"query_timeout_seconds,omitempty" group:"Advanced" label:"Query timeout in seconds" description:"How long a query, preview or tool statement may run before Marmot cancels it." default:"300" validate:"omitempty,min=1,max=3600"`
	Concurrency  int `json:"concurrency,omitempty" group:"Advanced" label:"Parallel requests" description:"How many datasets to read at once during discovery." default:"8" validate:"omitempty,min=1,max=32"`
}

// Example configuration for the plugin
var _ = `
url: "https://dremio.example.com:9047"
token: "${DREMIO_TOKEN}"
spaces:
  - "analytics"
source_zones:
  warehouse_pg: "prod-pg"
tags:
  - "dremio"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "dremio",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeNetwork,
		Name:          "Dremio",
		Description:   "Discover sources, spaces, tables and views from Dremio, with lineage from views to the datasets they read and from tables to the systems behind them",
		Icon:          "dremio",
		Category:      "query-engine",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas:  assetSchemas(),
	}
}

// Source implements the Dremio plugin.
type Source struct {
	// sleep replaces the waits between polls and retries, for tests.
	sleep func(context.Context, time.Duration) error
}

var _ pluginsdk.Source = (*Source)(nil)

var projectIDPattern = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// loadConfig decodes, defaults and validates a raw config without touching the Source, so concurrent query and tool calls each work from their own copy.
func loadConfig(raw pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// Go's zero value for a missing bool is false, so options documented as defaulting to true are switched on here unless the config sets them.
	for key, field := range map[string]*bool{
		"include_sources":     &config.IncludeSources,
		"include_spaces":      &config.IncludeSpaces,
		"include_wikis":       &config.IncludeWikis,
		"include_tags":        &config.IncludeTags,
		"include_reflections": &config.IncludeReflections,
		"include_lineage":     &config.IncludeLineage,
	} {
		if _, ok := raw[key]; !ok {
			*field = true
		}
	}
	if config.QueryTimeout == 0 {
		config.QueryTimeout = defaultQueryTimeout
	}
	if config.Concurrency == 0 {
		config.Concurrency = defaultConcurrency
	}
	config.ProjectID = strings.TrimSpace(config.ProjectID)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if _, err := config.baseURL(); err != nil {
		return nil, err
	}
	if config.ProjectID != "" && !projectIDPattern.MatchString(config.ProjectID) {
		return nil, invalid("project_id", "is not a Dremio Cloud project ID")
	}
	switch {
	case config.Token != "" && config.Username != "":
		return nil, invalid("token", "give either a token or a username and password, not both")
	case config.Token == "" && config.Username == "":
		return nil, invalid("token", "set a personal access token, or a username and password")
	case config.Username != "" && config.Password == "":
		return nil, invalid("password", "is required with a username")
	case config.Username != "" && config.ProjectID != "":
		return nil, invalid("username", "Dremio Cloud signs in with a personal access token only")
	}
	if err := config.Tools.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func invalid(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// baseURL is the configured address without a trailing slash or path. A plain http URL is accepted, as Dremio Software listens on http by default.
func (c *Config) baseURL() (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(c.URL), "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, invalid("url", "must be an address such as https://dremio.example.com:9047")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return nil, invalid("url", "must use http or https")
	}
	u.Path = ""
	return u, nil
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

// assetMRN is the single place a Dremio MRN is built, so assets, lineage, query plans and tools agree. The path is the object's full Dremio path, starting with its source or space.
func (c *Config) assetMRN(assetType string, path ...string) string {
	return c.AssetMRN(assetType, provider, path...)
}

// wantRoot reports whether a top-level container is in scope.
func (c *Config) wantRoot(containerType, name string) bool {
	switch containerType {
	case "SOURCE":
		return c.IncludeSources && (len(c.Sources) == 0 || contains(c.Sources, name))
	case "SPACE":
		return c.IncludeSpaces && (len(c.Spaces) == 0 || contains(c.Spaces, name))
	case "HOME":
		return c.IncludeHomeSpaces
	}
	return false
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// newClient builds a REST client for a config.
func (s *Source) newClient(ctx context.Context, config *Config) (*client, error) {
	base, err := config.baseURL()
	if err != nil {
		return nil, err
	}
	c := &client{
		base:     base,
		project:  config.ProjectID,
		http:     pluginsdk.HTTPClient(ctx),
		token:    config.Token,
		username: config.Username,
		password: config.Password,
		sleep:    sleepCtx,
	}
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	return c, nil
}

// Validate checks the configuration without calling Dremio.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Discover catalogues the cluster or project.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	c, err := s.newClient(ctx, config)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Minute)
	defer cancel()

	d := newDiscovery(config, c)
	if err := d.run(ctx); err != nil {
		return nil, err
	}
	return d.result(), nil
}
