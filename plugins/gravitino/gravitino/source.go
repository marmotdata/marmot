// Package gravitino imports the metalakes, catalogs, schemas, tables, views, filesets, topics and models of an Apache Gravitino server into Marmot.
//
// Gravitino federates other systems, so a table it lists under a jdbc-postgresql catalog is a PostgreSQL table. The plugin names such objects the way the technology's own Marmot plugin does (see mrn.go) and declares Federates, so both runs land on one asset with the native plugin's description, schema and metadata on top and Gravitino's tags, owners, policies, domains and glossary terms added.
package gravitino

import (
	"context"
	"fmt"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	authSimple = "simple"
	authOAuth2 = "oauth2"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "gravitino",
		MarmotVersion: ">=0.13.0",
		Name:          "Apache Gravitino",
		Description:   "Import metalakes, catalogs, schemas, tables, filesets, topics, models and glossary terms from Apache Gravitino, merged onto the assets of the systems it federates",
		Icon:          "gravitino",
		Category:      "catalog",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Glossary"},
		Federates:     true,
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(GravitinoFields{}, "Gravitino",
				"Where in Gravitino an asset came from. It is set on every asset this plugin sends."),
			pluginsdk.AssetSchemaOf(CurationFields{}, "Curation",
				"The owner, policies and domains Gravitino records on an object."),
			pluginsdk.AssetSchemaOf(CatalogFields{}, "Catalog",
				"A Gravitino catalog, which reads one external system."),
			pluginsdk.AssetSchemaOf(FilesetFields{}, "Fileset",
				"A Gravitino fileset, a named set of files in object storage or HDFS."),
			pluginsdk.AssetSchemaOf(ModelFields{}, "Model",
				"A machine learning model registered in a Gravitino model catalog."),
		},
	}
}

// Config for the Gravitino plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	Host string `json:"host" description:"Address of the Gravitino server, for example http://gravitino:8090" validate:"required,url"`

	AuthType     string `json:"auth_type" group:"Authentication" label:"Authentication" description:"How the server authenticates clients: simple sends a user name, oauth2 gets a token with the OAuth client credentials flow" default:"simple" validate:"omitempty,oneof=simple oauth2"`
	Username     string `json:"username,omitempty" group:"Authentication" description:"User name sent with simple authentication. Leave empty to read as the anonymous user" show_when:"auth_type:simple"`
	TokenURL     string `json:"token_url,omitempty" group:"Authentication" label:"Token URL" description:"Token endpoint of the OAuth server Gravitino trusts" show_when:"auth_type:oauth2" validate:"omitempty,url"`
	ClientID     string `json:"client_id,omitempty" group:"Authentication" label:"Client ID" description:"OAuth client ID" show_when:"auth_type:oauth2"`
	ClientSecret string `json:"client_secret,omitempty" group:"Authentication" description:"OAuth client secret" sensitive:"true" show_when:"auth_type:oauth2"`
	Scope        string `json:"scope,omitempty" group:"Authentication" description:"Scope to request with the token, usually the audience Gravitino expects" show_when:"auth_type:oauth2"`

	Metalakes       []string          `json:"metalakes,omitempty" group:"Discovery" description:"Metalakes to import. All metalakes the user can see when empty"`
	Catalogs        []string          `json:"catalogs,omitempty" group:"Discovery" description:"Catalogs to import, by name. All catalogs when empty"`
	ExcludeCatalogs []string          `json:"exclude_catalogs,omitempty" group:"Discovery" description:"Catalogs to skip, by name"`
	CatalogZones    map[string]string `json:"catalog_zones,omitempty" group:"Discovery" description:"Zone of the system each catalog reads, keyed by catalog name or metalake.catalog, so its objects land on the assets that system's own pipeline made. A catalog left out passes on the host it connects to instead"`

	IncludeColumns  bool `json:"include_columns" group:"Discovery" description:"Import the columns of tables and views" default:"true"`
	IncludeViews    bool `json:"include_views" group:"Discovery" description:"Import views from catalogs that support them" default:"true"`
	IncludeTags     bool `json:"include_tags" group:"Discovery" description:"Copy the tags assigned to each object in Gravitino onto its asset. A tag with a value becomes name:value" default:"true"`
	IncludeOwners   bool `json:"include_owners" group:"Discovery" description:"Record the name of each object's owner. Gravitino serves owners only with authorization enabled" default:"true"`
	IncludePolicies bool `json:"include_policies" group:"Discovery" description:"Record the policies applied to each object through its tags" default:"true"`
	IncludeGlossary bool `json:"include_glossary" group:"Discovery" description:"Import each metalake's glossary terms, with their broader and related terms, linked to the objects they are bound to" default:"true"`
	IncludeDomains  bool `json:"include_domains" group:"Discovery" description:"Record the published domains each object belongs to directly" default:"true"`

	TimeoutSeconds     int  `json:"timeout_seconds" group:"Advanced" description:"Timeout for each request to Gravitino, in seconds" default:"60" validate:"min=1"`
	InsecureSkipVerify bool `json:"insecure_skip_verify" group:"Advanced" description:"Skip verifying the server's TLS certificate" default:"false"`
}

// Example configuration for the plugin
var _ = `
host: "http://gravitino:8090"
username: "marmot"
metalakes:
  - "production"
catalog_zones:
  warehouse: "prod"
`

// Source is the Gravitino plugin.
type Source struct {
	config *Config
}

// Validate checks the configuration and fills in defaults.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)

	config.Host = strings.TrimSuffix(strings.TrimSpace(config.Host), "/")
	if config.AuthType == "" {
		config.AuthType = authSimple
	}
	if config.TimeoutSeconds == 0 {
		config.TimeoutSeconds = 60
	}

	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.AuthType == authOAuth2 && (config.TokenURL == "" || config.ClientID == "" || config.ClientSecret == "") {
		return nil, fmt.Errorf("oauth2 authentication needs token_url, client_id and client_secret")
	}

	s.config = config
	return rawConfig, nil
}

// Discover reads every metalake in scope and returns its catalogs, schemas and their objects.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host starts a fresh plugin process per call, so Discover cannot rely on an earlier Validate.
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, err
	}

	c := newCollector(s.config, newClient(ctx, s.config))
	if err := c.run(ctx); err != nil {
		return nil, err
	}
	return &pluginsdk.DiscoveryResult{Assets: c.assets, Lineage: c.lineage, GlossaryTerms: c.terms}, nil
}

// wantCatalog reports whether a catalog is in scope.
func (cfg *Config) wantCatalog(name string) bool {
	if len(cfg.Catalogs) > 0 && !slices.Contains(cfg.Catalogs, name) {
		return false
	}
	return !slices.Contains(cfg.ExcludeCatalogs, name)
}
