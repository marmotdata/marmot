// Package datahub imports the contents of a DataHub catalog into Marmot.
//
// DataHub is itself a catalog, so everything in it describes something that lives somewhere else. The plugin reads DataHub's GraphQL API and files every entity under the provider and MRN the technology's own Marmot plugin would use (mrn.go), so an import merges with native runs rather than duplicating them. It only reads: it sends no mutation to DataHub.
package datahub

import (
	"context"
	"fmt"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "datahub",
		MarmotVersion: ">=0.13.0",
		Name:          "DataHub",
		Description:   "Import datasets, containers, dashboards, pipelines, models, glossary and lineage from a DataHub catalog",
		Icon:          "datahub",
		Category:      "catalog",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Glossary"},
		// DataHub describes systems other plugins own, so a native run's description, schema and metadata win over the import.
		Federates:  true,
		ConfigSpec: pluginsdk.GenerateConfigSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(DataHubFields{}, "DataHub",
				"Where in DataHub an asset came from. It is set on every asset this plugin creates."),
			pluginsdk.AssetSchemaOf(CurationFields{}, "Curation",
				"The curated context DataHub holds that travels with the asset: owners, domain and glossary terms."),
			pluginsdk.AssetSchemaOf(DatasetFields{}, "Dataset",
				"Metadata on datasets such as tables, views, topics and files."),
			pluginsdk.AssetSchemaOf(PipelineFields{}, "Pipeline",
				"Metadata on data flows and data jobs."),
			pluginsdk.AssetSchemaOf(DashboardFields{}, "Dashboard",
				"Metadata on dashboards, charts and ML models."),
		},
	}
}

// Config for the DataHub plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`

	// Connection
	URL                string `json:"url" label:"URL" description:"DataHub GraphQL address, for example https://datahub.company.com/api/v2/graphql through the frontend. For GMS give its address, such as http://datahub-gms:8080, and the plugin adds /api/graphql" validate:"required,url"`
	Token              string `json:"token" description:"DataHub personal access token, from Settings > Access Tokens, that can read the entities to import" sensitive:"true" validate:"required"`
	UIURL              string `json:"ui_url,omitempty" group:"Advanced" label:"UI URL" description:"DataHub web address for links back to DataHub, when it differs from the GraphQL address" validate:"omitempty,url"`
	TimeoutSeconds     int    `json:"timeout_seconds" group:"Advanced" description:"Per-request timeout in seconds" default:"60" validate:"min=1"`
	InsecureSkipVerify bool   `json:"insecure_skip_verify" group:"Authentication" description:"Skip TLS certificate verification" default:"false"`

	// Scope
	Platforms  []string `json:"platforms,omitempty" group:"Discovery" description:"Only import entities of these DataHub platforms, for example snowflake or looker (all if empty)"`
	Domains    []string `json:"domains,omitempty" group:"Discovery" description:"Only import entities in these DataHub domains, by name or URN (all if empty)"`
	Containers []string `json:"containers,omitempty" group:"Discovery" description:"Only import entities inside these DataHub containers, such as databases, schemas or folders, by name or URN (all if empty)"`

	// What to import
	IncludeDatasets    bool `json:"include_datasets" group:"Discovery" description:"Import datasets such as tables, views, topics and files" default:"true"`
	IncludeContainers  bool `json:"include_containers" group:"Discovery" description:"Import containers such as databases, schemas, projects and folders" default:"true"`
	IncludeDashboards  bool `json:"include_dashboards" group:"Discovery" description:"Import dashboards and charts" default:"true"`
	IncludePipelines   bool `json:"include_pipelines" group:"Discovery" description:"Import data flows and their data jobs" default:"true"`
	IncludeMLModels    bool `json:"include_mlmodels" group:"Discovery" label:"Include ML models" description:"Import machine learning models" default:"true"`
	IncludeLineage     bool `json:"include_lineage" group:"Discovery" description:"Import lineage between imported assets, with column lineage" default:"true"`
	IncludeGlossary    bool `json:"include_glossary" group:"Discovery" description:"Import the business glossary as Marmot glossary terms, and assign them to the assets they are curated onto. The glossary is imported in full, whatever the platform, domain and container filters" default:"true"`
	IncludeObjectPaths bool `json:"include_object_paths" group:"Discovery" description:"Import S3 and GCS datasets below the bucket as assets of their own. Marmot's object storage plugins catalog only the bucket" default:"false"`

	// How to import
	EnvZones            map[string]string `json:"env_zones,omitempty" group:"Advanced" description:"Zone for each DataHub environment, such as PROD: prod-eu. Environments not listed use the zone setting"`
	TagsFromDataHub     bool              `json:"tags_from_datahub" group:"Discovery" label:"Tags from DataHub" description:"Copy DataHub tags onto assets" default:"true"`
	GlossaryTermsAsTags bool              `json:"glossary_terms_as_tags" group:"Discovery" description:"Also copy assigned glossary terms onto assets as tags" default:"false"`
	LinkToDataHub       bool              `json:"link_to_datahub" group:"Advanced" label:"Link to DataHub" description:"Add a link back to the entity in DataHub on every asset" default:"true"`
	SourcePriority      int               `json:"source_priority" group:"Advanced" description:"Priority of DataHub against other sources of the same asset. Lower wins" default:"2" validate:"min=1"`
	PageSize            int               `json:"page_size" group:"Advanced" description:"Entities per GraphQL request" default:"200" validate:"min=1,max=1000"`
}

// Example configuration for the plugin
var _ = `
url: "https://datahub.company.com/api/v2/graphql"
token: "eyJhbGciOiJIUzI1NiJ9..."
platforms:
  - snowflake
  - looker
env_zones:
  PROD: prod
tags:
  - "datahub"
`

// Source is the DataHub plugin.
type Source struct {
	config *Config
}

// Validate checks the config and fills in defaults.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	s.config = config
	return rawConfig, nil
}

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	return config, nil
}

func (c *Config) newClient() *client {
	return newClient(c.URL, c.Token, time.Duration(c.TimeoutSeconds)*time.Second, c.InsecureSkipVerify)
}

// Discover reads the DataHub catalog.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	// The host spawns a fresh plugin process per call, so Discover cannot rely on an earlier Validate.
	if _, err := s.Validate(rawConfig); err != nil {
		return nil, err
	}

	cl := s.config.newClient()
	c := newCollector(s.config)
	if err := c.collect(ctx, cl); err != nil {
		return nil, err
	}
	c.linkStructure()
	if s.config.IncludeLineage {
		if err := c.buildLineage(ctx, cl); err != nil {
			return nil, err
		}
	}
	c.report()

	return &pluginsdk.DiscoveryResult{
		Assets:        c.assets,
		Lineage:       c.lineage,
		GlossaryTerms: c.terms,
	}, nil
}

// collect runs each enabled reader in turn. The glossary comes first because assets name the terms assigned to them, and dashboards before charts because a Looker chart is named by its dashboard.
func (c *collector) collect(ctx context.Context, cl *client) error {
	if c.config.IncludeGlossary {
		if err := c.discoverGlossary(ctx, cl); err != nil {
			return err
		}
	}
	if err := c.resolveDomains(ctx, cl); err != nil {
		return err
	}

	if c.config.IncludeContainers {
		if err := c.discoverContainers(ctx, cl); err != nil {
			return err
		}
	}
	if c.config.IncludeDatasets {
		if err := c.discoverDatasets(ctx, cl); err != nil {
			return err
		}
	}
	if c.config.IncludeDashboards {
		if err := c.discoverDashboards(ctx, cl); err != nil {
			return err
		}
		if err := c.discoverCharts(ctx, cl); err != nil {
			return err
		}
	}
	if c.config.IncludePipelines {
		if err := c.discoverDataFlows(ctx, cl); err != nil {
			return err
		}
		if err := c.discoverDataJobs(ctx, cl); err != nil {
			return err
		}
	}
	if c.config.IncludeMLModels {
		if err := c.discoverMLModels(ctx, cl); err != nil {
			return err
		}
	}
	return nil
}

// resolveDomains turns the domains filter into URNs, which is what DataHub filters on, and records every domain's name. A name that matches no domain fails the run rather than importing nothing.
func (c *collector) resolveDomains(ctx context.Context, cl *client) error {
	if len(c.config.Domains) == 0 {
		return nil
	}
	domains, err := scrollAll[domain](ctx, cl, opDomains, domainQuery, "DOMAIN", nil, c.config.PageSize, nil)
	if err != nil {
		return fmt.Errorf("listing domains: %w", err)
	}
	byName := map[string]string{}
	for _, d := range domains {
		if d.Properties != nil && d.Properties.Name != "" {
			byName[strings.ToLower(d.Properties.Name)] = d.URN
		}
	}
	for _, want := range c.config.Domains {
		if strings.HasPrefix(want, "urn:li:domain:") {
			c.domainURNs = append(c.domainURNs, want)
			continue
		}
		urn, ok := byName[strings.ToLower(strings.TrimSpace(want))]
		if !ok {
			return fmt.Errorf("domain %q is not in DataHub", want)
		}
		c.domainURNs = append(c.domainURNs, urn)
	}
	return nil
}

// filters are the facet filters the run's scope sends to DataHub. The container scope is applied here instead, as it covers everything below a container and not just its direct children.
func (c *collector) filters() []facetFilter {
	var filters []facetFilter
	if len(c.config.Platforms) > 0 {
		values := make([]string, 0, len(c.config.Platforms))
		for _, p := range c.config.Platforms {
			values = append(values, "urn:li:dataPlatform:"+platformOf(strings.TrimSpace(p)))
		}
		filters = append(filters, facetFilter{Field: "platform", Values: values})
	}
	if len(c.domainURNs) > 0 {
		filters = append(filters, facetFilter{Field: "domains", Values: c.domainURNs})
	}
	return filters
}

// report logs what the run produced per provider, so a large import is auditable without reading the catalog.
func (c *collector) report() {
	byProvider := map[string]int{}
	for _, a := range c.assets {
		if len(a.Providers) > 0 {
			byProvider[a.Providers[0]]++
		}
	}
	for provider, n := range byProvider {
		log.Info().Str("provider", provider).Int("assets", n).Msg("Imported from DataHub")
	}
	for _, m := range c.merged {
		log.Warn().Str("mrn", m[0]).Str("urn", m[1]).Msg("DataHub entity shares an MRN with another and was merged into it. Map its environment to its own zone in env_zones to keep them apart")
	}
}
