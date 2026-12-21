// Package atlas imports the entities, classifications, glossary and lineage of Apache Atlas, and of the Data Map of Microsoft Purview, which serves the same Atlas v2 REST API, into Marmot.
//
// Atlas describes systems that live elsewhere: a hive_table entity is a Hive table. The plugin names such entities the way the technology's own Marmot plugin does (see mrn.go) and declares Federates, so both runs land on one asset, with the native plugin's description, schema and metadata on top and Atlas's classifications, owners and business metadata added.
package atlas

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	flavorAtlas   = "atlas"
	flavorPurview = "purview"
)

var (
	// accountPattern is what Azure accepts as a Purview account name. It becomes part of a host name, so nothing else is let through.
	accountPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{1,61}[A-Za-z0-9])?$`)
	// tenantPattern also takes a verified domain such as contoso.onmicrosoft.com, which Entra ID accepts in place of the tenant ID.
	tenantPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "atlas",
		MarmotVersion: ">=0.13.0",
		Name:          "Apache Atlas and Microsoft Purview",
		Description:   "Import entities, classifications, glossary terms and lineage from Apache Atlas or the Microsoft Purview Data Map, merged onto the assets of the systems they describe",
		Icon:          "atlas",
		Category:      "catalog",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Glossary"},
		Federates:     true,
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(AtlasFields{}, "Atlas",
				"Where in Atlas or Purview an asset came from. It is set on every asset this plugin sends."),
			pluginsdk.AssetSchemaOf(CurationFields{}, "Curation",
				"The owners Atlas records on an entity."),
		},
	}
}

// Config for the Atlas plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	Flavor string `json:"flavor" label:"Catalog" description:"atlas to read an Apache Atlas server, purview to read the Data Map of a Microsoft Purview account" default:"atlas" validate:"omitempty,oneof=atlas purview"`
	URL    string `json:"url,omitempty" label:"URL" description:"Address of the Atlas server, for example http://atlas:21000" show_when:"flavor:atlas" validate:"omitempty,url"`

	Account string `json:"account,omitempty" label:"Purview account" description:"Name of the Purview account, the first part of its endpoint https://<account>.purview.azure.com" show_when:"flavor:purview"`

	Username     string `json:"username,omitempty" group:"Authentication" description:"Atlas user to sign in as with basic authentication" show_when:"flavor:atlas"`
	Password     string `json:"password,omitempty" group:"Authentication" description:"Password of the Atlas user" sensitive:"true" show_when:"flavor:atlas"`
	TenantID     string `json:"tenant_id,omitempty" group:"Authentication" label:"Tenant ID" description:"Entra tenant ID of the Purview account, or a verified domain of the tenant such as contoso.onmicrosoft.com" show_when:"flavor:purview"`
	ClientID     string `json:"client_id,omitempty" group:"Authentication" label:"Client ID" description:"Application (client) ID of the app registration Marmot signs in as. It needs the Data Reader role on the collections to import" show_when:"flavor:purview"`
	ClientSecret string `json:"client_secret,omitempty" group:"Authentication" description:"A client secret of the app registration" sensitive:"true" show_when:"flavor:purview"`

	TypeNames   []string `json:"type_names,omitempty" group:"Discovery" label:"Type names" description:"Entity types to import, such as hive_table or azure_sql_table. Atlas includes their subtypes. Every entity type when empty"`
	Collections []string `json:"collections,omitempty" group:"Discovery" description:"IDs of the Purview collections to import entities from. Every collection the app can read when empty" show_when:"flavor:purview"`
	SearchQuery string   `json:"search_query,omitempty" group:"Discovery" description:"Free-text search that entities must match to be imported, passed to the catalog's own search. Leave empty to import every entity of the chosen types"`

	IncludeColumns   bool     `json:"include_columns" group:"Discovery" description:"Import the columns of tables and views" default:"true"`
	IncludeLineage   bool     `json:"include_lineage" group:"Discovery" description:"Draw lineage from the processes that read and write the imported entities, with column lineage where the catalog records it" default:"true"`
	IncludeProcesses bool     `json:"include_processes" group:"Discovery" description:"Catalog each process as an asset between the entities it reads and writes. Turned off, lineage runs straight from inputs to outputs" default:"true"`
	IncludeGlossary  bool     `json:"include_glossary" group:"Discovery" description:"Import glossaries, their categories and terms, linked to the assets their terms are assigned to" default:"true"`
	Glossaries       []string `json:"glossaries,omitempty" group:"Discovery" description:"Names of the glossaries to import. Every glossary when empty"`

	AttachOnly  bool              `json:"attach_only" group:"Advanced" label:"Only add to existing assets" description:"Only add to assets another pipeline already catalogs for entities of systems Marmot has a plugin for, such as Hive tables, instead of creating them. Processes and other entities are still created" default:"false"`
	SystemZones map[string]string `json:"system_zones,omitempty" group:"Advanced" label:"System zones" description:"Zone of each system the catalog describes, keyed by Atlas cluster name, such as primary in db.table@primary, or by server or storage account host for Purview, so its entities land on the assets that system's own pipeline made"`

	TimeoutSeconds     int  `json:"timeout_seconds" group:"Advanced" description:"Timeout for each request, in seconds" default:"60" validate:"min=1"`
	InsecureSkipVerify bool `json:"insecure_skip_verify" group:"Advanced" description:"Skip verifying the Atlas server's TLS certificate" default:"false" show_when:"flavor:atlas"`
}

// Example configuration for the plugin
var _ = `
flavor: "atlas"
url: "http://atlas:21000"
username: "marmot"
password: "${ATLAS_PASSWORD}"
type_names:
  - "hive_table"
system_zones:
  primary: "prod"
`

// Source is the Atlas plugin.
type Source struct {
	// credential and purviewBase stand in for Entra ID and the Purview endpoint in tests.
	credential  azcore.TokenCredential
	purviewBase string
}

// parseConfig decodes a raw config, fills in defaults and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)

	config.Flavor = strings.ToLower(strings.TrimSpace(config.Flavor))
	if config.Flavor == "" {
		config.Flavor = flavorAtlas
	}
	config.URL = strings.TrimSuffix(strings.TrimSpace(config.URL), "/")
	config.Account = strings.TrimSpace(config.Account)
	if config.TimeoutSeconds == 0 {
		config.TimeoutSeconds = 60
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	switch config.Flavor {
	case flavorAtlas:
		if config.URL == "" {
			return nil, fieldError("url", "url is required for Atlas")
		}
		if (config.Username == "") != (config.Password == "") {
			return nil, fieldError("password", "set both username and password, or neither")
		}
	case flavorPurview:
		if !accountPattern.MatchString(config.Account) {
			return nil, fieldError("account", "account must be the Purview account name, the first part of https://<account>.purview.azure.com")
		}
		if !tenantPattern.MatchString(config.TenantID) {
			return nil, fieldError("tenant_id", "tenant_id must be the tenant's ID or one of its domains")
		}
		if config.ClientID == "" || config.ClientSecret == "" {
			return nil, fieldError("client_secret", "Purview needs client_id and client_secret")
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

// Discover reads the entities in scope, the processes between them and the glossaries. Any failed request fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	cl, err := newClient(ctx, config, s)
	if err != nil {
		return nil, err
	}
	c := newCollector(config, cl)
	if err := c.run(ctx); err != nil {
		return nil, err
	}
	log.Info().Str("flavor", config.Flavor).Int("assets", len(c.assets)).Int("lineage", len(c.lineage)).Int("glossary_terms", len(c.terms)).Msg("Atlas discovery completed")
	return &pluginsdk.DiscoveryResult{Assets: c.assets, Lineage: c.lineage, GlossaryTerms: c.terms}, nil
}
