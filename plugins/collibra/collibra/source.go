// Package collibra imports the communities, domains, assets, business glossary and lineage relations of a Collibra Data Intelligence Platform tenant into Marmot over the Core REST API 2.0.
//
// Collibra describes systems that live elsewhere: a Table asset that Edge registered from a Snowflake connection is a Snowflake table. The plugin names such assets the way the technology's own Marmot plugin does (see mrn.go) and declares Federates, so both runs land on one asset, with the native plugin's description, schema and metadata on top and Collibra's owners, attributes, tags and glossary links added.
package collibra

import (
	"context"
	"fmt"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "collibra",
		MarmotVersion: ">=0.17.0",
		Name:          "Collibra",
		Description:   "Import communities, domains, assets, the business glossary and lineage relations from Collibra, merged onto the assets of the systems they describe",
		Icon:          "collibra",
		Category:      "catalog",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Glossary", "Unread Parts"},
		Federates:     true,
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(CollibraFields{}, "Collibra",
				"Where in Collibra an asset came from and what Collibra records on it. It is set on every asset this plugin sends."),
			pluginsdk.AssetSchemaOf(CurationFields{}, "Curation",
				"The owners Collibra records on an asset."),
		},
	}
}

// Config for the Collibra plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	URL string `json:"url" label:"URL" description:"Address of the Collibra tenant, for example https://acme.collibra.com" validate:"required,url"`

	Username string `json:"username,omitempty" group:"Authentication" description:"Collibra user to sign in as with basic authentication. It needs read access to the communities to import"`
	Password string `json:"password,omitempty" group:"Authentication" description:"Password of the Collibra user" sensitive:"true"`
	Token    string `json:"token,omitempty" group:"Authentication" label:"JSON Web Token" description:"A JSON Web Token from the identity provider Collibra is set up to trust, sent as a bearer token in place of a username and password" sensitive:"true"`

	Communities     []string `json:"communities,omitempty" group:"Discovery" description:"Names of the communities to import, with their sub-communities. Every community the user can read when empty"`
	AssetTypes      []string `json:"asset_types,omitempty" group:"Discovery" label:"Asset types" description:"Public IDs of the asset types to import, such as Table, Column or BusinessTerm, with their subtypes. Every asset type when empty"`
	IncludeColumns  bool     `json:"include_columns" group:"Discovery" description:"Add Column assets to their tables as columns, with the data type and description Collibra records" default:"true"`
	IncludeGlossary bool     `json:"include_glossary" group:"Discovery" description:"Import Business Term assets as glossary terms under their domain and community, related to each other and linked to the assets they describe" default:"true"`
	IncludeLineage  bool     `json:"include_lineage" group:"Discovery" description:"Draw lineage from the relations whose role is one of the lineage roles, with column lineage when both ends are columns" default:"true"`

	ConnectionTechnologies map[string]string `json:"connection_technologies,omitempty" group:"Advanced" label:"Connection technologies" description:"Technology of each system or Edge connection, keyed by the first part of an asset's full name, such as snowflake_prod in snowflake_prod>ANALYTICS>RAW>ORDERS, with a value such as snowflake or postgresql"`
	ConnectionZones        map[string]string `json:"connection_zones,omitempty" group:"Advanced" label:"Connection zones" description:"Zone of each system or Edge connection, keyed like connection technologies, so its assets land on the assets that system's own pipeline made"`
	TechnologyAttribute    string            `json:"technology_attribute" group:"Advanced" label:"Technology attribute" description:"Name of the attribute that gives the technology of a database or system when connection technologies has no entry for it" default:"Technology"`

	LineageRoles       []string `json:"lineage_roles,omitempty" group:"Advanced" label:"Lineage roles" description:"Roles of the relation types that mean data flows from the source asset to the target. A relation type whose co-role is one of them flows the other way" default:"[\"is source for\",\"is source of\",\"feeds\"]"`
	TermLinkRoles      []string `json:"term_link_roles,omitempty" group:"Advanced" label:"Term link roles" description:"Roles or co-roles of the relation types that link a business term to an asset it describes" default:"[\"represents\",\"is represented by\"]"`
	RelatedTermRoles   []string `json:"related_term_roles,omitempty" group:"Advanced" label:"Related term roles" description:"Roles or co-roles of the relation types between two business terms that make them related terms" default:"[\"is synonym of\",\"relates to\",\"is related to\"]"`
	SynonymRoles       []string `json:"synonym_roles,omitempty" group:"Advanced" label:"Synonym roles" description:"Roles or co-roles of the relation types between two business terms that also make each a synonym of the other" default:"[\"is synonym of\"]"`
	AttachOnly         bool     `json:"attach_only" group:"Advanced" label:"Only add to existing assets" description:"Only add to assets another pipeline already catalogs for databases, schemas, tables and views of systems Marmot has a plugin for, instead of creating them. Communities, domains and other assets are still created" default:"true"`
	TimeoutSeconds     int      `json:"timeout_seconds" group:"Advanced" description:"Timeout for each request, in seconds" default:"60" validate:"min=1"`
	InsecureSkipVerify bool     `json:"insecure_skip_verify" group:"Advanced" description:"Skip verifying the Collibra server's TLS certificate" default:"false"`
}

// Example configuration for the plugin
var _ = `
url: "https://acme.collibra.com"
username: "marmot"
password: "${COLLIBRA_PASSWORD}"
communities:
  - "Finance"
connection_technologies:
  snowflake_prod: "snowflake"
connection_zones:
  snowflake_prod: "prod"
`

// Source is the Collibra plugin.
type Source struct{}

// parseConfig decodes a raw config, fills in defaults and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)

	config.URL = strings.TrimSuffix(strings.TrimSpace(config.URL), "/")
	config.URL = strings.TrimSuffix(config.URL, "/rest/2.0")
	if config.TimeoutSeconds == 0 {
		config.TimeoutSeconds = 60
	}
	if strings.TrimSpace(config.TechnologyAttribute) == "" {
		config.TechnologyAttribute = "Technology"
	}
	// attach_only defaults to true (ApplyDefaults sets it too); a bool left out of the config must not read as false.
	if _, ok := rawConfig["attach_only"]; !ok {
		config.AttachOnly = true
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.Token == "" {
		if config.Username == "" || config.Password == "" {
			return nil, fieldError("password", "set username and password, or a token")
		}
	} else if config.Username != "" || config.Password != "" {
		return nil, fieldError("token", "set username and password, or a token, not both")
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

// Discover reads the communities, domains and assets in scope, with their attributes, tags, responsibilities and relations. Any failed request fails the run, so a partial read never withdraws what Collibra holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := newCollector(config, newClient(ctx, config))
	if err := c.run(ctx); err != nil {
		return nil, err
	}
	log.Info().Int("assets", len(c.out)).Int("lineage", len(c.lineage.edges)).Int("glossary_terms", len(c.terms)).Msg("Collibra discovery completed")
	return &pluginsdk.DiscoveryResult{Assets: c.out, Lineage: c.lineage.list(), GlossaryTerms: c.terms, NotRead: c.notRead}, nil
}
