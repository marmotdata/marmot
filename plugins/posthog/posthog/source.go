// Package posthog catalogues PostHog projects: event definitions with the properties seen on them, the project's event and person property schemas, saved insights, dashboards, cohorts, feature flags, data warehouse tables and saved views, and batch exports. Lineage runs from each event to the insights that read it and on to their dashboards, from source databases and S3 buckets into warehouse tables, between warehouse tables and the views built on them, and from batch exports to the tables and buckets they write. Persons, sessions, recordings and event payloads are never read. Tools read an insight's cached result, document and verify events and switch allowed feature flags; triggers report new events and failed batch exports.
package posthog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "PostHog"

	projectType        = "Project"
	eventType          = "Event"
	eventPropsType     = "Event Properties"
	personPropsType    = "Person Properties"
	insightType        = "Insight"
	dashboardType      = "Dashboard"
	cohortType         = "Cohort"
	featureFlagType    = "Feature Flag"
	warehouseTableType = "Table"
	savedViewType      = "View"
	batchExportType    = "Batch Export"

	defaultPageSize = 100
	maxPageSize     = 1000
)

// Config for the PostHog plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Host string `json:"host,omitempty" label:"PostHog host" description:"us or eu for PostHog Cloud, or the address of a self-hosted PostHog such as https://posthog.example.com." default:"us"`
	// APIKey is asked for only without a connection: connected, Marmot sets it to an OAuth access token from the PostHog connection before every run.
	APIKey string `json:"api_key,omitempty" label:"Personal API key" description:"A PostHog personal API key with the read scopes listed in the plugin's documentation." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to PostHog" stores. It is not a credential: Marmot trades it for an access token and sets APIKey.
	Connection string `json:"connection,omitempty" label:"PostHog connection" description:"Set by Marmot when the pipeline is connected to PostHog." hidden:"true" sensitive:"true"`

	Projects []string `json:"projects,omitempty" group:"Discovery" label:"Projects" description:"Only catalog these projects, by ID or name. Leave empty for every project the key can see."`

	IncludeEvents          bool `json:"include_events" group:"Discovery" label:"Events" description:"Catalog event definitions." default:"true"`
	IncludeEventProperties bool `json:"include_event_properties" group:"Discovery" label:"Properties of each event" description:"Give each event the properties seen on it as its schema. This costs one request per event." default:"true" show_when:"include_events:true"`
	IncludePropertySchemas bool `json:"include_property_schemas" group:"Discovery" label:"Property schemas" description:"Catalog each project's event properties and person properties as two schemas." default:"true"`
	IncludeInsights        bool `json:"include_insights" group:"Discovery" label:"Insights" description:"Catalog saved insights, with lineage from the events they read." default:"true"`
	IncludeDashboards      bool `json:"include_dashboards" group:"Discovery" label:"Dashboards" description:"Catalog dashboards, with lineage from the insights on them." default:"true"`
	IncludeCohorts         bool `json:"include_cohorts" group:"Discovery" label:"Cohorts" description:"Catalog cohorts by name and kind. Their members are never read." default:"true"`
	IncludeFeatureFlags    bool `json:"include_feature_flags" group:"Discovery" label:"Feature flags" description:"Catalog feature flags with a rollout summary that leaves out the values they target." default:"true"`
	IncludeWarehouse       bool `json:"include_warehouse" group:"Discovery" label:"Data warehouse" description:"Catalog data warehouse tables and saved views, with lineage from the systems they are synced from." default:"true"`
	IncludeBatchExports    bool `json:"include_batch_exports" group:"Discovery" label:"Batch exports" description:"Catalog batch exports, with lineage to the tables and buckets they write." default:"true"`

	PageSize int `json:"page_size,omitempty" group:"Advanced" label:"Page size" description:"Items asked for per page when listing." default:"100" validate:"omitempty,min=1,max=1000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what tools may change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
host: "us"
api_key: "${POSTHOG_API_KEY}"
projects:
  - "Web app"
tags:
  - "posthog"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "posthog",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "PostHog",
		Description:   "Discover events, properties, insights, dashboards, cohorts, feature flags and warehouse tables from PostHog, with lineage from events to dashboards",
		Icon:          "posthog",
		Category:      "saas",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "PostHog project metadata fields"),
			pluginsdk.AssetSchemaOf(EventFields{}, eventType, "PostHog event definition metadata fields"),
			pluginsdk.AssetSchemaOf(PropertySchemaFields{}, eventPropsType, "PostHog event property schema metadata fields"),
			pluginsdk.AssetSchemaOf(PropertySchemaFields{}, personPropsType, "PostHog person property schema metadata fields"),
			pluginsdk.AssetSchemaOf(InsightFields{}, insightType, "PostHog insight metadata fields"),
			pluginsdk.AssetSchemaOf(DashboardFields{}, dashboardType, "PostHog dashboard metadata fields"),
			pluginsdk.AssetSchemaOf(CohortFields{}, cohortType, "PostHog cohort metadata fields"),
			pluginsdk.AssetSchemaOf(FeatureFlagFields{}, featureFlagType, "PostHog feature flag metadata fields"),
			pluginsdk.AssetSchemaOf(WarehouseTableFields{}, warehouseTableType, "PostHog data warehouse table metadata fields"),
			pluginsdk.AssetSchemaOf(SavedViewFields{}, savedViewType, "PostHog data warehouse saved view metadata fields"),
			pluginsdk.AssetSchemaOf(BatchExportFields{}, batchExportType, "PostHog batch export metadata fields"),
		},
	}
}

// Source implements the PostHog plugin.
type Source struct{}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.Host == "" {
		config.Host = "us"
	}
	if _, err := parseHost(config.Host); err != nil {
		return nil, err
	}
	for key, field := range map[string]*bool{
		"include_events": &config.IncludeEvents, "include_event_properties": &config.IncludeEventProperties,
		"include_property_schemas": &config.IncludePropertySchemas, "include_insights": &config.IncludeInsights,
		"include_dashboards": &config.IncludeDashboards, "include_cohorts": &config.IncludeCohorts,
		"include_feature_flags": &config.IncludeFeatureFlags, "include_warehouse": &config.IncludeWarehouse,
		"include_batch_exports": &config.IncludeBatchExports,
	} {
		if _, set := rawConfig[key]; !set {
			*field = true
		}
	}
	if config.PageSize == 0 {
		config.PageSize = defaultPageSize
	}
	if config.PageSize < 1 || config.PageSize > maxPageSize {
		return nil, fmt.Errorf("page_size must be between 1 and %d", maxPageSize)
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to PostHog, which this Marmot cannot use; set a personal API key instead")

// credential returns the token to call PostHog with. A token alongside a connection is the access token Marmot set from it; a connection left in the config with no token means this Marmot could not exchange it.
func (c *Config) credential() (string, error) {
	switch {
	case c.APIKey != "":
		return c.APIKey, nil
	case c.Connection != "":
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no PostHog credentials: set api_key, or connect the pipeline to PostHog")
}

func (s *Source) client(ctx context.Context, config *Config) (*client, error) {
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	base, err := parseHost(config.Host)
	if err != nil {
		return nil, err
	}
	return newClient(pluginsdk.HTTPClient(ctx), base, token), nil
}

// Validate validates the plugin configuration without calling PostHog.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// projects lists every project the key can see, in every organization, sorted by ID, keeping those the filter names.
func projects(ctx context.Context, c *client, pageSize int, filter []string) ([]project, map[string]string, error) {
	orgs, err := c.listOrganizations(ctx, pageSize)
	if err != nil {
		return nil, nil, fmt.Errorf("listing PostHog organizations: %w", err)
	}
	orgNames := map[string]string{}
	var all []project
	for _, o := range orgs {
		orgNames[o.ID] = o.Name
		ps, err := c.listProjects(ctx, o.ID, pageSize)
		if err != nil {
			return nil, nil, fmt.Errorf("listing the projects of PostHog organization %s: %w", o.Name, err)
		}
		all = append(all, ps...)
	}
	for _, want := range filter {
		if !slices.ContainsFunc(all, func(p project) bool { return matchesProject(want, p) }) {
			log.Warn().Str("project", want).Msg("Configured project is not in PostHog, or the key cannot see it")
		}
	}
	var kept []project
	for _, p := range all {
		if len(filter) == 0 || slices.ContainsFunc(filter, func(want string) bool { return matchesProject(want, p) }) {
			kept = append(kept, p)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].ID < kept[j].ID })
	kept = slices.CompactFunc(kept, func(a, b project) bool { return a.ID == b.ID })
	return kept, orgNames, nil
}

func matchesProject(want string, p project) bool {
	want = strings.TrimSpace(want)
	return want == strconv.FormatInt(p.ID, 10) || strings.EqualFold(want, p.Name)
}

type discovery struct {
	config *Config
	c      *client
	result *pluginsdk.DiscoveryResult
	edges  map[string]bool
}

// Discover catalogues every selected project.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.client(ctx, config)
	if err != nil {
		return nil, err
	}
	ps, orgNames, err := projects(ctx, c, config.PageSize, config.Projects)
	if err != nil {
		return nil, err
	}
	d := &discovery{config: config, c: c, result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}}, edges: map[string]bool{}}
	for _, p := range ps {
		if err := d.discoverProject(ctx, p, orgNames[p.Organization]); err != nil {
			return nil, err
		}
	}
	log.Info().Int("projects", len(ps)).Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("PostHog discovery completed")
	return d.result, nil
}

func (d *discovery) assetMRN(assetType string, p project, id string) string {
	return d.config.AssetMRN(assetType, provider, strconv.FormatInt(p.ID, 10), id)
}

func (d *discovery) discoverProject(ctx context.Context, p project, orgName string) error {
	pid := strconv.FormatInt(p.ID, 10)
	projectMRN := d.config.AssetMRN(projectType, provider, pid)
	meta := map[string]any{"project_id": p.ID}
	setString(meta, "uuid", p.UUID)
	setString(meta, "organization", orgName)
	setString(meta, "timezone", p.Timezone)
	d.addAsset(projectMRN, projectType, p.Name, "", p.Tags, meta, nil)

	eventMRNs := map[string]string{}
	if d.config.IncludeEvents {
		if err := d.discoverEvents(ctx, p, projectMRN, eventMRNs); err != nil {
			return err
		}
	}
	if d.config.IncludePropertySchemas {
		for _, kind := range []struct{ kind, assetType, name string }{{"event", eventPropsType, "Event properties"}, {"person", personPropsType, "Person properties"}} {
			props, err := d.c.listPropertyDefinitions(ctx, p.ID, kind.kind, "", d.config.PageSize)
			if err != nil {
				return fmt.Errorf("listing %s properties of PostHog project %s: %w", kind.kind, p.Name, err)
			}
			m := d.config.AssetMRN(kind.assetType, provider, pid)
			d.addAsset(m, kind.assetType, kind.name, "", nil, map[string]any{"project_id": p.ID, "property_type": kind.kind}, propertyColumns(props))
			d.link(projectMRN, m, "CONTAINS")
		}
	}

	dashboardMRNs := map[int64]string{}
	if d.config.IncludeDashboards {
		dashboards, err := d.c.listDashboards(ctx, p.ID, d.config.PageSize)
		if err != nil {
			return fmt.Errorf("listing dashboards of PostHog project %s: %w", p.Name, err)
		}
		sort.Slice(dashboards, func(i, j int) bool { return dashboards[i].ID < dashboards[j].ID })
		for _, db := range dashboards {
			if db.Deleted {
				continue
			}
			m := d.assetMRN(dashboardType, p, strconv.FormatInt(db.ID, 10))
			dashboardMRNs[db.ID] = m
			meta := map[string]any{"dashboard_id": db.ID, "project_id": p.ID}
			setOwner(meta, db.CreatedBy)
			setString(meta, "created_at", db.CreatedAt)
			d.addAsset(m, dashboardType, orDefault(deref(db.Name), "Untitled dashboard"), db.Description, db.Tags, meta, nil)
			d.link(projectMRN, m, "CONTAINS")
		}
	}

	if d.config.IncludeInsights {
		insights, err := d.c.listInsights(ctx, p.ID, d.config.PageSize)
		if err != nil {
			return fmt.Errorf("listing insights of PostHog project %s: %w", p.Name, err)
		}
		sort.Slice(insights, func(i, j int) bool { return insights[i].ID < insights[j].ID })
		for _, in := range insights {
			if in.Deleted || in.ShortID == "" {
				continue
			}
			d.addInsight(p, projectMRN, in, eventMRNs, dashboardMRNs)
		}
	}

	if d.config.IncludeCohorts {
		cohorts, err := d.c.listCohorts(ctx, p.ID, d.config.PageSize)
		if err != nil {
			return fmt.Errorf("listing cohorts of PostHog project %s: %w", p.Name, err)
		}
		sort.Slice(cohorts, func(i, j int) bool { return cohorts[i].ID < cohorts[j].ID })
		for _, co := range cohorts {
			if co.Deleted {
				continue
			}
			m := d.assetMRN(cohortType, p, strconv.FormatInt(co.ID, 10))
			kind := "dynamic"
			if co.IsStatic {
				kind = "static"
			}
			meta := map[string]any{"cohort_id": co.ID, "project_id": p.ID, "cohort_kind": kind}
			setString(meta, "cohort_type", deref(co.CohortType))
			setOwner(meta, co.CreatedBy)
			setString(meta, "created_at", deref(co.CreatedAt))
			d.addAsset(m, cohortType, orDefault(deref(co.Name), "Untitled cohort"), co.Description, nil, meta, nil)
			d.link(projectMRN, m, "CONTAINS")
		}
	}

	if d.config.IncludeFeatureFlags {
		flags, err := d.c.listFeatureFlags(ctx, p.ID, d.config.PageSize)
		if err != nil {
			return fmt.Errorf("listing feature flags of PostHog project %s: %w", p.Name, err)
		}
		sort.Slice(flags, func(i, j int) bool { return flags[i].Key < flags[j].Key })
		for _, f := range flags {
			if f.Deleted || f.Key == "" {
				continue
			}
			m := d.assetMRN(featureFlagType, p, f.Key)
			meta := map[string]any{"flag_id": f.ID, "project_id": p.ID, "key": f.Key, "active": f.Active, "flag_type": flagType(f.Filters), "rollout_summary": rolloutSummary(f.Filters)}
			if variants := flagVariants(f.Filters); len(variants) > 0 {
				meta["variants"] = variants
			}
			setOwner(meta, f.CreatedBy)
			setString(meta, "created_at", f.CreatedAt)
			// PostHog keeps a flag's description in its name field.
			d.addAsset(m, featureFlagType, f.Key, f.Name, f.Tags, meta, nil)
			d.link(projectMRN, m, "CONTAINS")
		}
	}

	if d.config.IncludeWarehouse {
		if err := d.discoverWarehouse(ctx, p, projectMRN); err != nil {
			return err
		}
	}

	if d.config.IncludeBatchExports {
		exports, err := d.c.listBatchExports(ctx, p.ID, d.config.PageSize)
		if err != nil {
			return fmt.Errorf("listing batch exports of PostHog project %s: %w", p.Name, err)
		}
		sort.Slice(exports, func(i, j int) bool { return exports[i].ID < exports[j].ID })
		for _, be := range exports {
			m := d.assetMRN(batchExportType, p, be.ID)
			meta := map[string]any{"batch_export_id": be.ID, "project_id": p.ID, "paused": be.Paused}
			setString(meta, "model", be.Model)
			setString(meta, "interval", be.Interval)
			setString(meta, "destination_type", be.Destination.Type)
			setString(meta, "created_at", be.CreatedAt)
			d.addAsset(m, batchExportType, be.Name, "", nil, meta, nil)
			d.link(projectMRN, m, "CONTAINS")
			if dest, ok := exportDestination(be.Destination.Type, be.Destination.Config); ok {
				d.link(m, dest.MRN(), "PRODUCES")
			}
		}
	}
	return nil
}

func (d *discovery) discoverEvents(ctx context.Context, p project, projectMRN string, eventMRNs map[string]string) error {
	events, err := d.c.listEventDefinitions(ctx, p.ID, d.config.PageSize)
	if err != nil {
		return fmt.Errorf("listing event definitions of PostHog project %s: %w", p.Name, err)
	}
	sort.Slice(events, func(i, j int) bool {
		return events[i].Name < events[j].Name || (events[i].Name == events[j].Name && events[i].ID < events[j].ID)
	})
	for _, ev := range events {
		if ev.ID == "" || ev.Name == "" {
			continue
		}
		var columns []propertyColumn
		if d.config.IncludeEventProperties {
			props, err := d.c.listPropertyDefinitions(ctx, p.ID, "event", ev.Name, d.config.PageSize)
			if err != nil {
				return fmt.Errorf("listing the properties of event %q in PostHog project %s: %w", ev.Name, p.Name, err)
			}
			columns = propertyColumns(props)
		}
		// Event names are case-sensitive and may hold spaces, which an MRN folds, so the definition's ID names the asset.
		m := d.assetMRN(eventType, p, ev.ID)
		eventMRNs[ev.Name] = m
		meta := map[string]any{"definition_id": ev.ID, "project_id": p.ID, "event_name": ev.Name, "verified": ev.Verified, "hidden": ev.Hidden != nil && *ev.Hidden}
		if owner := ev.Owner.displayName(); owner != "" {
			meta["owner"] = owner
			meta["owners"] = []string{owner}
		}
		setString(meta, "created_at", deref(ev.CreatedAt))
		d.addAsset(m, eventType, ev.Name, deref(ev.Description), ev.Tags, meta, columns)
		d.link(projectMRN, m, "CONTAINS")
	}
	return nil
}

func (d *discovery) addInsight(p project, projectMRN string, in insight, eventMRNs map[string]string, dashboardMRNs map[int64]string) {
	m := d.assetMRN(insightType, p, strconv.FormatInt(in.ID, 10))
	events := queryEvents(in.Query)
	meta := map[string]any{"insight_id": in.ID, "short_id": in.ShortID, "project_id": p.ID}
	setString(meta, "query_kind", queryKind(in.Query))
	if len(events) > 0 {
		meta["events"] = events
	}
	setOwner(meta, in.CreatedBy)
	setString(meta, "created_at", deref(in.CreatedAt))
	name := orDefault(deref(in.Name), orDefault(deref(in.DerivedName), in.ShortID))
	d.addAsset(m, insightType, name, deref(in.Description), in.Tags, meta, nil)
	d.link(projectMRN, m, "CONTAINS")
	for _, e := range events {
		if em, ok := eventMRNs[e]; ok {
			d.link(em, m, "FEEDS")
		}
	}
	dashboards := map[int64]bool{}
	for _, t := range in.DashboardTiles {
		if t.Deleted == nil || !*t.Deleted {
			dashboards[t.DashboardID] = true
		}
	}
	if len(in.DashboardTiles) == 0 {
		for _, id := range in.Dashboards {
			dashboards[id] = true
		}
	}
	ids := make([]int64, 0, len(dashboards))
	for id := range dashboards {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		if dm, ok := dashboardMRNs[id]; ok {
			d.link(m, dm, "FEEDS")
		}
	}
}

func (d *discovery) discoverWarehouse(ctx context.Context, p project, projectMRN string) error {
	sources, err := d.c.listExternalDataSources(ctx, p.ID, d.config.PageSize)
	if err != nil {
		return fmt.Errorf("listing warehouse sources of PostHog project %s: %w", p.Name, err)
	}
	byID := map[string]externalDataSource{}
	for _, s := range sources {
		byID[s.ID] = s
	}
	tables, err := d.c.listWarehouseTables(ctx, p.ID, d.config.PageSize)
	if err != nil {
		return fmt.Errorf("listing warehouse tables of PostHog project %s: %w", p.Name, err)
	}
	sort.Slice(tables, func(i, j int) bool { return tables[i].Name < tables[j].Name })
	nodes := map[string]string{}
	for _, t := range tables {
		if (t.Deleted != nil && *t.Deleted) || t.Name == "" {
			continue
		}
		m := d.assetMRN(warehouseTableType, p, t.Name)
		nodes[t.ID] = m
		meta := map[string]any{"table_id": t.ID, "project_id": p.ID}
		setString(meta, "format", t.Format)
		var upstream *externalAsset
		if t.ExternalDataSource != nil {
			setString(meta, "source_type", t.ExternalDataSource.SourceType)
			setString(meta, "source_id", t.ExternalDataSource.ID)
			if t.ExternalSchema != nil {
				setString(meta, "source_table", t.ExternalSchema.Name)
				if src, ok := byID[t.ExternalDataSource.ID]; ok {
					if a, ok := sourceTable(t.ExternalDataSource.SourceType, src.JobInputs, t.ExternalSchema.Name); ok {
						upstream = &a
					}
				}
			}
		} else if a, ok := bucketFromURL(t.URLPattern); ok {
			upstream = &a
		}
		d.addAsset(m, warehouseTableType, t.Name, "", nil, meta, warehouseColumns(t.Columns))
		d.link(projectMRN, m, "CONTAINS")
		if upstream != nil {
			d.link(upstream.MRN(), m, "FEEDS")
		}
	}

	views, err := d.c.listSavedQueries(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("listing saved views of PostHog project %s: %w", p.Name, err)
	}
	sort.Slice(views, func(i, j int) bool { return views[i].Name < views[j].Name })
	var kept []savedQuery
	for _, v := range views {
		// Test views expire by themselves, so they are left out.
		if (v.Deleted != nil && *v.Deleted) || v.IsTest || v.Name == "" {
			continue
		}
		m := d.assetMRN(savedViewType, p, v.Name)
		nodes[v.ID] = m
		meta := map[string]any{"view_id": v.ID, "project_id": p.ID, "materialized": v.IsMaterialized != nil && *v.IsMaterialized}
		setString(meta, "sync_frequency", deref(v.SyncFrequency))
		setOwner(meta, v.CreatedBy)
		setString(meta, "created_at", v.CreatedAt)
		d.addAsset(m, savedViewType, v.Name, v.Description, v.Tags, meta, warehouseColumns(v.Columns))
		d.link(projectMRN, m, "CONTAINS")
		kept = append(kept, v)
	}
	for _, v := range kept {
		parents, err := d.c.savedQueryParents(ctx, p.ID, v.ID)
		if err != nil {
			return fmt.Errorf("reading what saved view %s in PostHog project %s reads: %w", v.Name, p.Name, err)
		}
		slices.Sort(parents)
		for _, id := range parents {
			if pm, ok := nodes[id]; ok {
				d.link(pm, nodes[v.ID], "FEEDS")
			}
		}
	}
	return nil
}

// propertyColumn is a property definition as a schema column. Example values are never read.
type propertyColumn struct {
	Name        string `json:"column_name"`
	DataType    string `json:"data_type"`
	Nullable    bool   `json:"is_nullable"`
	Description string `json:"description,omitempty"`
	Verified    bool   `json:"verified,omitempty"`
	Hidden      bool   `json:"hidden,omitempty"`
}

func propertyColumns(props []propertyDefinition) []propertyColumn {
	sort.Slice(props, func(i, j int) bool { return props[i].Name < props[j].Name })
	out := make([]propertyColumn, 0, len(props))
	for _, pd := range props {
		if pd.Name == "" || (len(out) > 0 && out[len(out)-1].Name == pd.Name) {
			continue
		}
		dataType := deref(pd.PropertyType)
		if dataType == "" {
			dataType = "unknown"
			if pd.IsNumerical {
				dataType = "Numeric"
			}
		}
		// Every property is optional: an event or person may be sent without it.
		out = append(out, propertyColumn{Name: pd.Name, DataType: dataType, Nullable: true, Description: deref(pd.Description), Verified: pd.Verified, Hidden: pd.Hidden != nil && *pd.Hidden})
	}
	return out
}

// warehouseColumns reads the name and HogQL type of each column PostHog lists on a table or view.
func warehouseColumns(raw []json.RawMessage) []pluginsdk.Column {
	var out []pluginsdk.Column
	for _, r := range raw {
		var col warehouseColumn
		if json.Unmarshal(r, &col) != nil || col.Name == "" {
			continue
		}
		out = append(out, pluginsdk.Column{Name: col.Name, DataType: orDefault(col.Type, "unknown"), Nullable: true})
	}
	return out
}

// flagType is multivariate for a flag that serves variants, boolean otherwise.
func flagType(f flagFilters) string {
	if f.Multivariate != nil && len(f.Multivariate.Variants) > 0 {
		return "multivariate"
	}
	return "boolean"
}

func flagVariants(f flagFilters) []string {
	if f.Multivariate == nil {
		return nil
	}
	var out []string
	for _, v := range f.Multivariate.Variants {
		out = append(out, v.Key)
	}
	return out
}

// rolloutSummary says who a flag is released to, one condition at a time, from rollout percentages and filter counts alone. The values a condition matches can name people, so they are never part of it.
func rolloutSummary(f flagFilters) string {
	unit := "users"
	if f.AggregationGroupTypeIndex != nil {
		unit = "groups"
	}
	if len(f.Groups) == 0 {
		return "no release conditions"
	}
	parts := make([]string, 0, len(f.Groups))
	for _, g := range f.Groups {
		pct := 100.0
		if g.RolloutPercentage != nil {
			pct = *g.RolloutPercentage
		}
		s := strconv.FormatFloat(pct, 'f', -1, 64) + "% of "
		switch n := len(g.Properties); n {
		case 0:
			s += "all " + unit
		case 1:
			s += unit + " matching 1 filter"
		default:
			s += fmt.Sprintf("%s matching %d filters", unit, n)
		}
		if g.Variant != nil && *g.Variant != "" {
			s += ", variant " + *g.Variant
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

func (d *discovery) addAsset(mrnValue, assetType, name, description string, sourceTags []string, metadata map[string]any, columns any) {
	asset := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      &name,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      mergeTags(d.config.Tags, sourceTags),
	}
	if description = strings.TrimSpace(description); description != "" {
		asset.Description = &description
	}
	switch cols := columns.(type) {
	case []propertyColumn:
		if len(cols) > 0 {
			mustSetColumns(&asset, cols)
		}
	case []pluginsdk.Column:
		if len(cols) > 0 {
			mustSetColumns(&asset, cols)
		}
	}
	d.result.Assets = append(d.result.Assets, asset)
}

func mustSetColumns[T any](asset *pluginsdk.Asset, cols []T) {
	if err := pluginsdk.SetColumns(asset, cols); err != nil {
		// Only strings and bools go in.
		panic(fmt.Sprintf("encoding columns: %v", err))
	}
}

// mergeTags is the pipeline's tags followed by PostHog's own, sorted, each once.
func mergeTags(configTags, sourceTags []string) []string {
	out := slices.Clone(configTags)
	extra := slices.Clone(sourceTags)
	slices.Sort(extra)
	for _, t := range extra {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// link records an edge once.
func (d *discovery) link(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if d.edges[key] {
		return
	}
	d.edges[key] = true
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

func setOwner(m map[string]any, u *userBasic) {
	if owner := u.displayName(); owner != "" {
		m["owner"] = owner
		m["owners"] = []string{owner}
	}
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}
