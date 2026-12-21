// Package onetrust imports OneTrust's record of processing into Marmot: processing activities, the systems in its data inventory, vendors and legal entities, the data elements and categories each holds as glossary terms and tags, and the column classifications OneTrust Data Discovery has approved, added to the tables that databases' own plugins catalogue. Data subject requests, consent records, individual people's records and email addresses are never read.
package onetrust

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	processingActivityType = "Processing Activity"
	systemType             = "System"
	vendorType             = "Vendor"
	legalEntityType        = "Legal Entity"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "onetrust",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "OneTrust",
		Description:   "Import processing activities, data inventory assets, vendors, data elements and Data Discovery classifications from OneTrust, with classifications added to the tables they describe",
		Icon:          "onetrust",
		Category:      "governance",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Glossary"},
		Federates:     true,
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(RecordFields{}, "OneTrust record", "Where in OneTrust's data inventory a processing activity, asset, vendor or legal entity came from."),
			pluginsdk.AssetSchemaOf(ProcessingActivityFields{}, processingActivityType, "A processing activity in the record of processing."),
			pluginsdk.AssetSchemaOf(SystemFields{}, systemType, "A system, application or database in OneTrust's data inventory."),
			pluginsdk.AssetSchemaOf(VendorFields{}, vendorType, "A vendor in OneTrust's data inventory."),
			pluginsdk.AssetSchemaOf(LegalEntityFields{}, legalEntityType, "A legal entity in OneTrust's data inventory."),
			pluginsdk.AssetSchemaOf(ClassificationFields{}, "Classified table", "Data Discovery classifications added to a table another plugin catalogs."),
		},
	}
}

// Config for the OneTrust plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Hostname     string `json:"hostname" label:"OneTrust host" description:"Host name of the OneTrust tenant, such as app.onetrust.com, app-eu.onetrust.com or acme.my.onetrust.com." validate:"required"`
	ClientID     string `json:"client_id" label:"Client ID" description:"Client ID of an OAuth 2.0 client credential made in OneTrust's global settings." validate:"required,max=200"`
	ClientSecret string `json:"client_secret" label:"Client secret" description:"Secret of the OAuth 2.0 client credential." sensitive:"true" validate:"required"`

	IncludeProcessingActivities bool              `json:"include_processing_activities" group:"Discovery" label:"Processing activities" description:"Catalog processing activities with their purpose, legal basis, retention and the data they process." default:"true"`
	IncludeAssets               bool              `json:"include_assets" group:"Discovery" label:"Inventory assets" description:"Catalog the systems, applications and databases in the data inventory." default:"true"`
	IncludeVendors              bool              `json:"include_vendors" group:"Discovery" label:"Vendors" description:"Catalog vendors, linked to the processing activities and assets that share data with them." default:"true"`
	IncludeLegalEntities        bool              `json:"include_legal_entities" group:"Discovery" label:"Legal entities" description:"Catalog legal entities, linked to the processing activities they take part in." default:"true"`
	IncludePersonalData         bool              `json:"include_personal_data" group:"Discovery" label:"Data elements" description:"Import the data elements linked to processing activities and assets as glossary terms under their data categories, and tag each record with its data categories." default:"true"`
	IncludeClassifications      bool              `json:"include_classifications" group:"Discovery" label:"Data Discovery classifications" description:"Add the column classifications OneTrust Data Discovery has approved to the tables they describe, as tags. Needs Data Catalog read access." default:"false"`
	AssetMappings               map[string]string `json:"asset_mappings,omitempty" group:"Discovery" label:"Asset mappings" description:"MRN of the asset another plugin catalogs for an inventory asset, keyed by the inventory asset's name, such as mrn://asset/database/postgresql/shop."`

	AttachOnly  bool              `json:"attach_only" group:"Advanced" label:"Only add to existing assets" description:"Only add classifications and inventory details to assets another pipeline already catalogs, instead of creating them. OneTrust's own records are always created." default:"true"`
	SystemZones map[string]string `json:"system_zones,omitempty" group:"Advanced" label:"System zones" description:"Zone of the native pipeline for each Data Discovery data source, keyed by its name, or for a whole technology, keyed by postgresql, snowflake or another, so classifications land on the assets that pipeline made."`

	PurposeField    string `json:"purpose_field,omitempty" group:"Advanced" label:"Purpose attribute" description:"Field name of the processing activity attribute that holds its purpose, when it is not named Purpose."`
	LegalBasisField string `json:"legal_basis_field,omitempty" group:"Advanced" label:"Legal basis attribute" description:"Field name of the processing activity attribute that holds its legal basis, when it is not named Legal Basis."`
	RetentionField  string `json:"retention_field,omitempty" group:"Advanced" label:"Retention attribute" description:"Field name of the processing activity attribute that holds its retention period, when it is not named Retention."`

	APIBase string `json:"api_base,omitempty" group:"Advanced" label:"API base URL" description:"Base URL that replaces https:// followed by the host, for testing against a local server."`
}

// Example configuration for the plugin
var _ = `
hostname: "app-eu.onetrust.com"
client_id: "3d8efc3b94ed49628482eb2ab5e3bc8a"
client_secret: "${ONETRUST_CLIENT_SECRET}"
include_classifications: true
asset_mappings:
  "Customer Database": "mrn://asset/database/postgresql/shop"
system_zones:
  postgresql: "prod"
`

// Source is the OneTrust plugin.
type Source struct {
	// noSleep skips retry waits in tests.
	noSleep bool
	// now replaces the clock in tests.
	now func() time.Time
}

var _ pluginsdk.Source = (*Source)(nil)

var (
	hostPattern  = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+onetrust\.com$`)
	fieldPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,99}$`)
)

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// loadConfig decodes a raw config, applies the defaults its tags document and checks it.
func loadConfig(raw pluginsdk.RawConfig) (*Config, error) {
	cfg, err := pluginsdk.UnmarshalConfig[Config](raw)
	if err != nil {
		return nil, fmt.Errorf("unmarshalling config: %w", err)
	}
	// The bools that default to true are set from their tags when absent, which a bool's zero value cannot say.
	pluginsdk.ApplyDefaults(cfg, raw)
	cfg.Hostname = strings.ToLower(strings.TrimSpace(cfg.Hostname))
	cfg.ClientID = strings.TrimSpace(cfg.ClientID)
	cfg.APIBase = strings.TrimRight(strings.TrimSpace(cfg.APIBase), "/")
	cfg.PurposeField = strings.TrimSpace(cfg.PurposeField)
	cfg.LegalBasisField = strings.TrimSpace(cfg.LegalBasisField)
	cfg.RetentionField = strings.TrimSpace(cfg.RetentionField)
	if err := pluginsdk.ValidateStruct(cfg); err != nil {
		return nil, err
	}
	if !hostPattern.MatchString(cfg.Hostname) {
		return nil, fieldError("hostname", "must be the host name of a OneTrust tenant ending in onetrust.com, without https://")
	}
	if cfg.APIBase != "" {
		u, err := url.Parse(cfg.APIBase)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
			return nil, fieldError("api_base", "must be an http or https URL")
		}
	}
	for name, value := range cfg.AssetMappings {
		if strings.TrimSpace(name) == "" {
			return nil, fieldError("asset_mappings", "every mapping needs an inventory asset name")
		}
		if _, err := mappedNative(value); err != nil {
			return nil, fieldError("asset_mappings", fmt.Sprintf("%s: %v", name, err))
		}
	}
	for field, v := range map[string]string{"purpose_field": cfg.PurposeField, "legal_basis_field": cfg.LegalBasisField, "retention_field": cfg.RetentionField} {
		if v != "" && !fieldPattern.MatchString(v) {
			return nil, fieldError(field, "must be a OneTrust attribute field name, such as customField1001")
		}
	}
	return cfg, nil
}

// Validate checks a raw config without calling OneTrust.
func (s *Source) Validate(raw pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(raw); err != nil {
		return nil, err
	}
	return raw, nil
}

func (s *Source) client(ctx context.Context, cfg *Config) (*client, error) {
	base := cfg.APIBase
	if base == "" {
		base = "https://" + cfg.Hostname
	}
	c, err := newClient(ctx, base, cfg.ClientID, cfg.ClientSecret)
	if err != nil {
		return nil, err
	}
	if s.noSleep {
		c.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	}
	if s.now != nil {
		c.now = s.now
	}
	return c, nil
}

// Discover reads the inventory in scope. Any request OneTrust refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, raw pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	cfg, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Minute)
	defer cancel()
	c, err := s.client(ctx, cfg)
	if err != nil {
		return nil, err
	}
	d := newDiscovery(cfg, c)
	if err := d.run(ctx); err != nil {
		return nil, err
	}
	res := d.result()
	log.Info().Int("assets", len(res.Assets)).Int("lineage", len(res.Lineage)).Int("glossary_terms", len(res.GlossaryTerms)).Msg("OneTrust discovery completed")
	return res, nil
}
