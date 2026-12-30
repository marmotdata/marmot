// Package alation imports the data sources, schemas, tables, columns, documents, glossary terms, trust flags, stewards and lineage curated in an Alation Data Catalog into Marmot.
//
// Alation describes systems that live elsewhere: a table under a Snowflake data source is a Snowflake table. The plugin names such objects the way the technology's own Marmot plugin does (see mrn.go) and declares Federates, so both runs land on one asset, with the native plugin's description, schema and metadata on top and Alation's stewards, trust flags, custom fields and glossary links added.
package alation

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	authRefreshToken = "refresh_token"
	authOAuth        = "oauth"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "alation",
		MarmotVersion: ">=0.13.0",
		Name:          "Alation",
		Description:   "Import tables, columns, stewards, trust flags, documents, glossary terms and lineage from Alation Data Catalog, merged onto the assets of the systems they describe",
		Icon:          "alation",
		Category:      "catalog",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Glossary", "Documentation"},
		Federates:     true,
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(AlationFields{}, "Alation",
				"Where in Alation an asset came from and what was curated on it there. It is set on every asset this plugin sends."),
			pluginsdk.AssetSchemaOf(CurationFields{}, "Curation",
				"The stewards Alation records on an object."),
		},
	}
}

// Config for the Alation plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	URL        string `json:"url" label:"URL" description:"Address of the Alation instance, for example https://example.alationcloud.com" validate:"required,url"`
	AuthMethod string `json:"auth_method" label:"Sign-in method" description:"refresh_token to sign in with a user's refresh token, or oauth to sign in with the client ID and secret of an OAuth client application, which Alation Cloud Service offers" default:"refresh_token" validate:"omitempty,oneof=refresh_token oauth"`

	UserID       string `json:"user_id,omitempty" group:"Authentication" label:"User ID" description:"Numeric ID of the Alation user the refresh token belongs to" sensitive:"true" show_when:"auth_method:refresh_token"`
	RefreshToken string `json:"refresh_token,omitempty" group:"Authentication" description:"A refresh token the user created under Authentication in their Alation profile, exchanged for an API access token on every run. Everyone who can view assets in Marmot sees what this account can read, so choose one that sees only what everyone may." sensitive:"true" show_when:"auth_method:refresh_token"`
	ClientID     string `json:"client_id,omitempty" group:"Authentication" label:"Client ID" description:"Client ID of an OAuth client application registered in Alation under Admin Settings, Authorization. Everyone who can view assets in Marmot sees what this account can read, so choose one that sees only what everyone may." show_when:"auth_method:oauth"`
	ClientSecret string `json:"client_secret,omitempty" group:"Authentication" description:"Client secret of the OAuth client application" sensitive:"true" show_when:"auth_method:oauth"`

	DatasourceIDs    []int `json:"datasource_ids,omitempty" group:"Discovery" label:"Data source IDs" description:"IDs of the Alation data sources to import schemas, tables and columns from. Every data source the user can read when empty"`
	IncludeColumns   bool  `json:"include_columns" group:"Discovery" description:"Import the columns of tables and views, with their types and descriptions" default:"true"`
	IncludeDocuments bool  `json:"include_documents" group:"Discovery" description:"Import the documents of Alation's document hubs as Document assets, with their text as documentation" default:"true"`
	DocumentHubIDs   []int `json:"document_hub_ids,omitempty" group:"Discovery" label:"Document hub IDs" description:"IDs of the document hubs to import documents from. Every hub when empty. Leave out the Glossary Hub when its terms already come in through the glossary"`
	IncludeGlossary  bool  `json:"include_glossary" group:"Discovery" description:"Import glossaries and their terms as glossary terms, related to the terms and linked to the assets their object set fields name" default:"true"`
	IncludeLineage   bool  `json:"include_lineage" group:"Discovery" description:"Draw lineage from Alation's dataflows, with column lineage where Alation records it" default:"true"`
	IncludeProcesses bool  `json:"include_processes" group:"Discovery" description:"Catalog each dataflow as a Process asset between the objects it reads and writes. Turned off, lineage runs straight from sources to targets" default:"true"`
	IncludeBI        bool  `json:"include_bi" group:"Discovery" label:"Include BI" description:"Import the reports of the BI servers Alation catalogs, such as Tableau or Power BI. Alation lets only the Server Admin role read them, and that role sees more than everyone may." default:"false"`

	IncludeLimited bool `json:"include_limited" group:"Discovery" label:"Texts of unknown access" description:"Open the texts to search and assistants although Alation does not say who may see them. Turn it on when the account sees only what everyone may." default:"false"`

	AttachOnly  bool              `json:"attach_only" group:"Advanced" label:"Only add to existing assets" description:"Only add to the assets another pipeline already catalogs for objects of systems Marmot has a plugin for, such as Snowflake tables, instead of creating them. Documents, dataflows, reports and objects of other systems are still created" default:"false"`
	SystemZones map[string]string `json:"system_zones,omitempty" group:"Advanced" label:"System zones" description:"Zone of each system Alation describes, keyed by the data source's host or by its ID, so its objects land on the assets that system's own pipeline made"`

	TimeoutSeconds int `json:"timeout_seconds" group:"Advanced" description:"Timeout for each request, in seconds" default:"60" validate:"min=1"`
}

// Example configuration for the plugin
var _ = `
url: "https://example.alationcloud.com"
user_id: "102"
refresh_token: "${ALATION_REFRESH_TOKEN}"
datasource_ids:
  - 7
system_zones:
  acme.snowflakecomputing.com: "prod"
`

// Source is the Alation plugin.
type Source struct{}

// parseConfig decodes a raw config, fills in defaults and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)

	config.URL = strings.TrimSuffix(strings.TrimSpace(config.URL), "/")
	config.AuthMethod = strings.ToLower(strings.TrimSpace(config.AuthMethod))
	if config.AuthMethod == "" {
		config.AuthMethod = authRefreshToken
	}
	config.UserID = strings.TrimSpace(config.UserID)
	if config.TimeoutSeconds == 0 {
		config.TimeoutSeconds = 60
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(config.URL, "https://") && !strings.HasPrefix(config.URL, "http://") {
		return nil, fieldError("url", "url must start with https://")
	}
	switch config.AuthMethod {
	case authRefreshToken:
		if n, err := strconv.Atoi(config.UserID); err != nil || n <= 0 {
			return nil, fieldError("user_id", "user_id must be the numeric ID of the Alation user the refresh token belongs to")
		}
		if strings.TrimSpace(config.RefreshToken) == "" {
			return nil, fieldError("refresh_token", "refresh_token is required")
		}
	case authOAuth:
		if config.ClientID == "" || config.ClientSecret == "" {
			return nil, fieldError("client_secret", "OAuth sign-in needs client_id and client_secret")
		}
	}
	return config, nil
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

// Discover reads the data sources in scope with their schemas, tables and columns, the trust flags, documents, glossary and dataflows. Any failed request fails the run, so a partial read never withdraws what Alation holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	cl, err := newClient(ctx, config)
	if err != nil {
		return nil, err
	}
	if err := cl.signIn(ctx); err != nil {
		return nil, err
	}
	c := newCollector(config, cl)
	if err := c.run(ctx); err != nil {
		return nil, err
	}
	log.Info().Int("assets", len(c.assets)).Int("lineage", len(c.lineage)).Int("glossary_terms", len(c.terms)).Int("documentation", len(c.docs)).Msg("Alation discovery completed")
	result := &pluginsdk.DiscoveryResult{Assets: c.assets, Lineage: c.lineage, GlossaryTerms: c.terms, Documentation: c.docs}
	sayWhoMaySee(result, config.IncludeLimited, func(string) string { return closedReason })
	return result, nil
}
