// Package atlan imports the connections, assets, Atlan tags, certificates, custom metadata, glossaries and lineage of an Atlan tenant into Marmot.
//
// Atlan catalogues systems that live elsewhere: a Table whose connector is snowflake is a Snowflake table. The plugin names such assets the way the technology's own Marmot plugin does (see mrn.go) and declares Federates, so both runs land on one asset, with the native plugin's schema and metadata and Atlan's tags, certificate, owners and glossary links added.
package atlan

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "atlan",
		MarmotVersion: ">=0.13.0",
		Name:          "Atlan",
		Description:   "Import connections, assets, Atlan tags, certificates, glossary terms and lineage from Atlan, merged onto the assets of the systems they describe",
		Icon:          "atlan",
		Category:      "catalog",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Glossary"},
		Federates:     true,
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(AtlanFields{}, "Atlan",
				"Where in Atlan an asset came from, with its certificate and custom metadata. It is set on every asset this plugin sends."),
			pluginsdk.AssetSchemaOf(CurationFields{}, "Curation",
				"The owners Atlan records on an asset."),
		},
	}
}

// Config for the Atlan plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	BaseURL  string `json:"base_url" label:"Tenant URL" description:"Address of the Atlan tenant, for example https://acme.atlan.com"`
	APIToken string `json:"api_token" group:"Authentication" label:"API token" description:"An Atlan API token, sent as a bearer token. Its personas decide which assets and glossaries the plugin can read" sensitive:"true"`

	Connections []string `json:"connections,omitempty" group:"Discovery" description:"Qualified names of the Atlan connections to import, such as default/snowflake/1700000000. Every connection the token can read when empty"`
	TypeNames   []string `json:"type_names,omitempty" group:"Discovery" label:"Type names" description:"Atlan asset types to import, such as Table, View or KafkaTopic. Every type that belongs to a connection when empty"`
	DSLQuery    string   `json:"dsl_query,omitempty" group:"Discovery" label:"Search query" description:"An Elasticsearch query, as a JSON object, that assets must also match to be imported, for example {\"term\":{\"certificateStatus\":\"VERIFIED\"}}"`

	IncludeColumns   bool     `json:"include_columns" group:"Discovery" description:"Import the columns of tables and views" default:"true"`
	IncludeLineage   bool     `json:"include_lineage" group:"Discovery" description:"Draw lineage from the processes that read and write the imported assets, with column lineage where Atlan records it" default:"true"`
	IncludeProcesses bool     `json:"include_processes" group:"Discovery" description:"Catalog each process as an asset between the assets it reads and writes. Turned off, lineage runs straight from inputs to outputs" default:"true"`
	IncludeGlossary  bool     `json:"include_glossary" group:"Discovery" description:"Import glossaries, their categories and terms, linked to the assets their terms are assigned to" default:"true"`
	Glossaries       []string `json:"glossaries,omitempty" group:"Discovery" description:"Names of the glossaries to import. Every glossary when empty"`

	AttachOnly      bool              `json:"attach_only" group:"Advanced" label:"Only add to existing assets" description:"Only add to assets another pipeline already catalogs for systems Marmot has a plugin for, such as Snowflake tables, instead of creating them. Connections, processes and other assets are still created" default:"false"`
	ConnectionZones map[string]string `json:"connection_zones,omitempty" group:"Advanced" label:"Connection zones" description:"Zone of each Atlan connection, keyed by its qualified name or its name, so its assets land on the assets that system's own pipeline made"`

	TimeoutSeconds int `json:"timeout_seconds" group:"Advanced" description:"Timeout for each request, in seconds" default:"60" validate:"min=1"`
}

// Example configuration for the plugin
var _ = `
base_url: "https://acme.atlan.com"
api_token: "${ATLAN_API_TOKEN}"
connections:
  - "default/snowflake/1700000000"
connection_zones:
  default/snowflake/1700000000: "prod"
`

// Source is the Atlan plugin.
type Source struct{}

// parseConfig decodes a raw config, fills in defaults and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	// ApplyDefaults sets a bool to its default only when rawConfig leaves its key out, so an explicit false stays false.
	pluginsdk.ApplyDefaults(config, rawConfig)
	if config.TimeoutSeconds == 0 {
		config.TimeoutSeconds = 60
	}
	config.BaseURL = strings.TrimRight(strings.TrimSpace(config.BaseURL), "/")
	config.APIToken = strings.TrimSpace(config.APIToken)
	config.DSLQuery = strings.TrimSpace(config.DSLQuery)
	config.Connections = trimAll(config.Connections)
	config.TypeNames = trimAll(config.TypeNames)
	config.Glossaries = trimAll(config.Glossaries)

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := checkBaseURL(config.BaseURL); err != nil {
		return nil, err
	}
	if config.APIToken == "" {
		return nil, fieldError("api_token", "api_token is required")
	}
	if config.DSLQuery != "" {
		var q map[string]any
		if json.Unmarshal([]byte(config.DSLQuery), &q) != nil || len(q) == 0 {
			return nil, fieldError("dsl_query", "dsl_query must be an Elasticsearch query written as a JSON object")
		}
	}
	return config, nil
}

// checkBaseURL accepts an https address with no path, query or user, or a plain http one on a loopback address for local testing. The API token is sent to it, so nothing else is let through.
func checkBaseURL(raw string) error {
	if raw == "" {
		return fieldError("base_url", "base_url is required, for example https://acme.atlan.com")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return fieldError("base_url", "base_url must be the tenant's address, such as https://acme.atlan.com")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if loopback(u.Hostname()) {
			return nil
		}
	}
	return fieldError("base_url", "base_url must use https")
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func trimAll(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// Validate checks the configuration and fills in defaults.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := parseConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover reads the connections and assets in scope, the processes between them and the glossaries. Any failed request fails the run, so a partial read never withdraws what Atlan holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := newCollector(config, newClient(ctx, config))
	if err := c.run(ctx); err != nil {
		return nil, err
	}
	log.Info().Int("assets", len(c.assets)).Int("lineage", len(c.lineage)).Int("glossary_terms", len(c.terms)).Msg("Atlan discovery completed")
	return &pluginsdk.DiscoveryResult{Assets: c.assets, Lineage: c.lineage, GlossaryTerms: c.terms}, nil
}
