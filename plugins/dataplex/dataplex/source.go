// Package dataplex imports the entries, aspects, business glossaries and lineage of Google Cloud Dataplex Universal Catalog into Marmot.
//
// Most Dataplex entries describe Google Cloud resources that Marmot's own plugins catalogue, such as BigQuery tables and Cloud Storage buckets. The plugin names such entries the way the native plugin does (see mrn.go) and declares Federates, so both land on one asset, with the native plugin's own fields on top and Dataplex's descriptions, owners, aspects and glossary links added.
package dataplex

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "dataplex",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Google Cloud Dataplex",
		Description:   "Import entries, aspects, business glossaries and lineage from Google Cloud Dataplex Universal Catalog, merged onto the assets of the Google Cloud resources they describe",
		Icon:          "dataplex",
		Category:      "catalog",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Glossary"},
		Federates:     true,
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		SignIn:        []pluginsdk.SignInMethod{pluginsdk.GCPIdentitySignIn()},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(DataplexFields{}, "Dataplex",
				"Where in Dataplex an asset came from. It is set on every entry, entry group and process this plugin sends."),
			pluginsdk.AssetSchemaOf(CurationFields{}, "Curation",
				"The people the contacts aspect of an entry names."),
		},
	}
}

// Config for the Dataplex plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.GCPConfig  `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	ProjectIDs []string `json:"project_ids" label:"Project IDs" description:"Google Cloud projects whose Dataplex catalog to read" validate:"required,min=1"`
	Locations  []string `json:"locations" description:"Locations to read entry groups, glossaries and lineage from, such as us, europe-west2 or global. An entry lives in the location of the resource it describes" validate:"required,min=1"`

	EntryGroups      []string `json:"entry_groups,omitempty" group:"Discovery" label:"Entry groups" description:"IDs of the entry groups to read, such as @bigquery or a custom group. Every entry group in each location when empty"`
	IncludeGlossary  bool     `json:"include_glossary" group:"Discovery" description:"Import business glossaries, their categories and terms, linked to the assets their terms are attached to" default:"true"`
	Glossaries       []string `json:"glossaries,omitempty" group:"Discovery" description:"IDs of the glossaries to import. Every glossary in each location when empty"`
	IncludeLineage   bool     `json:"include_lineage" group:"Discovery" description:"Draw lineage from the Data Lineage API into every imported entry, with column lineage where it is recorded" default:"true"`
	IncludeProcesses bool     `json:"include_processes" group:"Discovery" description:"Catalog each lineage process as an asset between what it reads and writes. Turned off, lineage runs straight from source to target" default:"true"`

	AttachOnly  bool              `json:"attach_only" group:"Advanced" label:"Only add to existing assets" description:"Only add to assets another pipeline already catalogs for entries of systems Marmot has a plugin for, such as BigQuery tables, instead of creating them. Custom entries, entry groups and processes are still created" default:"true"`
	SystemZones map[string]string `json:"system_zones,omitempty" group:"Advanced" label:"System zones" description:"Zone of the native pipeline for each Google Cloud project, keyed by project ID, or for a whole system, keyed by bigquery, gcs, pubsub or another system name, so entries land on the assets that pipeline made"`

	Endpoint    string `json:"endpoint,omitempty" group:"Advanced" description:"Base URL that replaces the Dataplex and Data Lineage API hosts, for testing against a local server"`
	DisableAuth bool   `json:"disable_auth,omitempty" group:"Advanced" description:"Send no Google credentials, for testing against a local server"`
}

// Example configuration for the plugin
var _ = `
project_ids:
  - "company-data"
locations:
  - "us"
  - "europe-west2"
credentials:
  credentials_file: "/etc/marmot/dataplex-service-account.json"
system_zones:
  company-data: "prod"
`

// Source is the Dataplex plugin.
type Source struct {
	// connect replaces the Google clients in tests.
	connect func(ctx context.Context, cfg *Config) (api, error)
}

var _ pluginsdk.Source = (*Source)(nil)

var (
	// projectPattern is a Google Cloud project ID, with the domain prefix older projects carry.
	projectPattern = regexp.MustCompile(`^[a-z0-9.:-]{1,100}$`)
	// idPattern is a location, entry group or glossary ID.
	idPattern = regexp.MustCompile(`^@?[A-Za-z0-9_-]{1,100}$`)
)

func parseConfig(raw pluginsdk.RawConfig) (*Config, error) {
	cfg, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	pluginsdk.ApplyDefaults(cfg, raw)
	cfg.ProjectIDs = trimAll(cfg.ProjectIDs)
	cfg.Locations = trimAll(cfg.Locations)
	cfg.EntryGroups = trimAll(cfg.EntryGroups)
	cfg.Glossaries = trimAll(cfg.Glossaries)
	cfg.Endpoint = strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if err := pluginsdk.ValidateStruct(cfg); err != nil {
		return nil, err
	}
	for _, p := range cfg.ProjectIDs {
		if !projectPattern.MatchString(p) {
			return nil, fieldError("project_ids", fmt.Sprintf("%q is not a Google Cloud project ID", p))
		}
	}
	for field, ids := range map[string][]string{"locations": cfg.Locations, "entry_groups": cfg.EntryGroups, "glossaries": cfg.Glossaries} {
		for _, id := range ids {
			if !idPattern.MatchString(id) {
				return nil, fieldError(field, fmt.Sprintf("%q is not a Dataplex ID", id))
			}
		}
	}
	if cfg.DisableAuth && (cfg.Credentials.CredentialsJSON != "" || cfg.Credentials.CredentialsFile != "" || cfg.Credentials.WorkloadIdentityProvider != "") {
		return nil, fieldError("disable_auth", "disable_auth cannot be combined with credentials")
	}
	return cfg, nil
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
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	// Derives the token audience into raw when a provider is set, so the host knows to mint; refuses a provider next to a key.
	if err := cfg.GCPConfig.Federate(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// Discover reads the entries, glossaries and lineage in scope. Any failed request fails the run, so a partial read never withdraws what Dataplex holds.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	if _, err := s.Validate(raw); err != nil {
		return nil, err
	}
	cfg, err := parseConfig(raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	connect := s.connect
	if connect == nil {
		connect = func(ctx context.Context, cfg *Config) (api, error) { return newGoogleAPI(ctx, cfg) }
	}
	cl, err := connect(ctx, cfg)
	if err != nil {
		return nil, err
	}
	defer cl.close()

	c := newCollector(cfg, cl)
	if err := c.run(ctx); err != nil {
		return nil, err
	}
	log.Info().Int("assets", len(c.assets)).Int("lineage", len(c.lineage)).Int("glossary_terms", len(c.terms)).Msg("Dataplex discovery completed")
	return &pluginsdk.DiscoveryResult{Assets: c.assets, Lineage: c.lineage, GlossaryTerms: c.terms}, nil
}
