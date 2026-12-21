// Package ga4 catalogues Google Analytics 4 through the Analytics Admin API: accounts, properties with their custom dimensions and metrics as schema, data streams, key events and audiences. Each property's BigQuery link becomes lineage to the export dataset. Reports, users and user access are never read.
package ga4

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"golang.org/x/oauth2"
)

const (
	provider = "Google Analytics"

	accountType    = "Account"
	propertyType   = "Property"
	dataStreamType = "Data Stream"
	eventTypeType  = "Event Type"
	cohortType     = "Cohort"

	containsEdge = "CONTAINS"
	producesEdge = "PRODUCES"
)

var numericID = regexp.MustCompile(`^[0-9]{1,20}$`)

// Config for the Google Analytics plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`
	pluginsdk.GCPConfig  `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	AccountIDs  []string `json:"account_ids,omitempty" group:"Discovery" label:"Account IDs" description:"Numeric IDs of the Google Analytics accounts to catalog. Leave empty to catalog every account the credentials can read."`
	PropertyIDs []string `json:"property_ids,omitempty" group:"Discovery" label:"Property IDs" description:"Numeric IDs of the properties to catalog. Leave empty to catalog every property in the chosen accounts."`

	IncludeAudiences     bool `json:"include_audiences" group:"Discovery" label:"Audiences" description:"Catalog each property's audiences. Their members are never read." default:"true"`
	IncludeBigQueryLinks bool `json:"include_bigquery_links" group:"Discovery" label:"BigQuery links" description:"Read each property's BigQuery export link and draw lineage to the dataset it exports to." default:"true"`
	IncludeProductLinks  bool `json:"include_product_links" group:"Discovery" label:"Firebase and Google Ads links" description:"Record the Firebase project and Google Ads accounts each property is linked to." default:"true"`

	BigQueryProjects map[string]string `json:"bigquery_projects,omitempty" group:"Lineage" label:"BigQuery project IDs" description:"Google Cloud project ID of each project a BigQuery link exports to, as project number to project ID. Google Analytics names a linked project by its number, so a link to a project not listed here draws no lineage."`
	BigQueryZone     string            `json:"bigquery_zone,omitempty" group:"Lineage" label:"BigQuery zone" description:"Zone of the BigQuery pipeline that catalogs the export datasets. Leave empty when that pipeline has no zone."`
}

// Example configuration for the plugin
var _ = `
credentials:
  credentials_file: "/etc/marmot/ga4-service-account.json"
account_ids:
  - "123456"
bigquery_projects:
  "987654321012": "analytics-exports"
tags:
  - "analytics"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "ga4",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Google Analytics",
		Description:   "Discover Google Analytics 4 accounts, properties, data streams, custom definitions, key events and audiences, with lineage to the BigQuery export dataset",
		Icon:          "googleanalytics",
		Category:      "saas",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		SignIn:        []pluginsdk.SignInMethod{pluginsdk.GCPIdentitySignIn()},
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(AccountFields{}, accountType, "Google Analytics account metadata fields"),
			pluginsdk.AssetSchemaOf(PropertyFields{}, propertyType, "Google Analytics property metadata fields. Custom dimensions and metrics are the property's schema"),
			pluginsdk.AssetSchemaOf(DataStreamFields{}, dataStreamType, "Google Analytics data stream metadata fields"),
			pluginsdk.AssetSchemaOf(KeyEventFields{}, eventTypeType, "Google Analytics key event metadata fields"),
			pluginsdk.AssetSchemaOf(AudienceFields{}, cohortType, "Google Analytics audience metadata fields. Members and filter values are never read"),
		},
	}
}

// Source implements the Google Analytics plugin.
type Source struct {
	// endpoint replaces https://analyticsadmin.googleapis.com/. Only tests set it, to reach a fake.
	endpoint string
	// tokens replaces the configured credentials. Only tests set it.
	tokens oauth2.TokenSource
}

var _ pluginsdk.Source = (*Source)(nil)

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// loadConfig decodes a raw config, applies the defaults its tags document and checks it.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns them on.
	for key, field := range map[string]*bool{
		"include_audiences":      &config.IncludeAudiences,
		"include_bigquery_links": &config.IncludeBigQueryLinks,
		"include_product_links":  &config.IncludeProductLinks,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.AccountIDs, err = normaliseIDs(config.AccountIDs, "accounts/", "account_ids"); err != nil {
		return nil, err
	}
	if config.PropertyIDs, err = normaliseIDs(config.PropertyIDs, "properties/", "property_ids"); err != nil {
		return nil, err
	}
	projects := make(map[string]string, len(config.BigQueryProjects))
	for number, id := range config.BigQueryProjects {
		number = strings.TrimPrefix(strings.TrimSpace(number), "projects/")
		if !numericID.MatchString(number) {
			return nil, fieldError("bigquery_projects", fmt.Sprintf("%q is not a project number", number))
		}
		if id = strings.TrimSpace(id); id == "" {
			return nil, fieldError("bigquery_projects", fmt.Sprintf("project %s has no project ID", number))
		}
		projects[number] = id
	}
	config.BigQueryProjects = projects
	config.BigQueryZone = strings.TrimSpace(config.BigQueryZone)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := config.GCPConfig.Federate(rawConfig); err != nil {
		return nil, err
	}
	return config, nil
}

// normaliseIDs trims each ID, accepts it with or without its resource prefix, and refuses anything that is not numeric.
func normaliseIDs(ids []string, prefix, field string) ([]string, error) {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimPrefix(strings.TrimSpace(id), prefix)
		if id == "" {
			continue
		}
		if !numericID.MatchString(id) {
			return nil, fieldError(field, fmt.Sprintf("%q is not a numeric ID", id))
		}
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out, nil
}

// Validate validates the plugin configuration without calling Google.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Discover catalogues the configured accounts and properties. Any failed read fails the run, so a denied read never empties what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	api, err := s.connect(ctx, config)
	if err != nil {
		return nil, err
	}
	d := &discovery{
		config: config,
		api:    api,
		result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		edges:  map[string]bool{},
	}
	if err := d.run(ctx); err != nil {
		return nil, err
	}
	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Google Analytics discovery completed")
	return d.result, nil
}
