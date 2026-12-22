// Package lightdash catalogues a Lightdash organisation through its REST API: projects with their warehouse and dbt settings, spaces, explores with their dimensions and metrics, saved charts and dashboards, with lineage from dbt models and warehouse tables through explores and charts to dashboards. It also offers tools to run a saved chart, read content validation results, send a scheduled delivery now, move a chart or dashboard between spaces and refresh a project's dbt project, and triggers that report failed scheduled deliveries and new validation errors.
package lightdash

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider      = "Lightdash"
	orgType       = "Organization"
	projectType   = "Project"
	spaceType     = "Space"
	exploreType   = "Explore"
	chartType     = "Chart"
	dashboardType = "Dashboard"

	tokenPersonal       = "personal_access_token"
	tokenServiceAccount = "service_account"

	previewProject = "PREVIEW"
)

// Config for the Lightdash plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	BaseURL   string `json:"base_url" label:"Lightdash URL" description:"Your Lightdash instance, such as https://app.lightdash.cloud or your self-hosted address. Plain http is accepted only on localhost or a loopback address." validate:"required"`
	APIToken  string `json:"api_token" label:"API token" description:"A personal access token, created under Settings > Personal access tokens, or a service account token." validate:"required" sensitive:"true"`
	TokenType string `json:"token_type,omitempty" group:"Authentication" label:"Token type" description:"Whether the API token is a personal access token or a service account token." default:"personal_access_token" validate:"omitempty,oneof=personal_access_token service_account"`

	Projects               []string `json:"projects,omitempty" group:"Discovery" label:"Projects" description:"Only catalog these projects, by name or UUID. Leave empty for every project the token can see."`
	IncludePreviewProjects bool     `json:"include_preview_projects" group:"Discovery" label:"Preview projects" description:"Also catalog preview projects, which Lightdash creates for development branches." default:"false"`
	IncludeSpaces          bool     `json:"include_spaces" group:"Discovery" label:"Spaces" description:"Catalog spaces, the folders charts and dashboards are saved in." default:"true"`
	IncludeCharts          bool     `json:"include_charts" group:"Discovery" label:"Charts" description:"Catalog saved charts. This costs one request per chart." default:"true"`
	IncludeDashboards      bool     `json:"include_dashboards" group:"Discovery" label:"Dashboards" description:"Catalog dashboards. This costs one request per dashboard." default:"true"`
	IncludeFields          bool     `json:"include_fields" group:"Discovery" label:"Fields" description:"Record each explore's dimensions and metrics as its columns." default:"true"`
	DiscoverLineage        bool     `json:"discover_lineage" group:"Discovery" label:"Lineage" description:"Link dbt models, warehouse tables, explores, charts and dashboards." default:"true"`

	DBTZone       string `json:"dbt_zone,omitempty" group:"Advanced" label:"dbt zone" description:"Zone set on the dbt plugin that catalogs the same dbt project, so explores link to its models."`
	WarehouseZone string `json:"warehouse_zone,omitempty" group:"Advanced" label:"Warehouse zone" description:"Zone set on the plugin that catalogs the warehouse. Without it, warehouses reached by host carry the host as a hint."`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" label:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// ToolsConfig lists the write tools a runner allows, on top of what the token may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	AllowedWrites []string `json:"allowed_writes,omitempty" label:"Allowed write tools" description:"Write tools that may run, by name: send_scheduled_delivery, move_chart, move_dashboard or refresh_dbt_project. Empty allows none; reads need no entry here."`
}

// Example configuration for the plugin
var _ = `
base_url: "https://app.lightdash.cloud"
api_token: "${LIGHTDASH_API_TOKEN}"
projects:
  - "Analytics"
dbt_zone: "prod-dbt"
warehouse_zone: "prod-snowflake"
tags:
  - "lightdash"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "lightdash",
		MarmotVersion: ">=0.13.0",
		Name:          "Lightdash",
		Description:   "Discover projects, spaces, explores, charts and dashboards from Lightdash, with lineage from dbt models and warehouse tables to dashboards",
		Icon:          "lightdash",
		Category:      "dashboard",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(OrganizationFields{}, orgType, "Lightdash organization metadata fields"),
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "Lightdash project metadata fields. Warehouse and dbt credentials are never read"),
			pluginsdk.AssetSchemaOf(SpaceFields{}, spaceType, "Lightdash space metadata fields"),
			pluginsdk.AssetSchemaOf(ExploreFields{}, exploreType, "Lightdash explore metadata fields"),
			pluginsdk.AssetSchemaOf(ChartFields{}, chartType, "Lightdash saved chart metadata fields"),
			pluginsdk.AssetSchemaOf(DashboardFields{}, dashboardType, "Lightdash dashboard metadata fields"),
		},
	}
}

// Source implements the Lightdash plugin.
type Source struct {
	// httpClient replaces the SDK's HTTP client. Only tests set it, to trust a fake's certificate.
	httpClient *http.Client
}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// loadConfig decodes, defaults and checks a raw config without calling Lightdash. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// ApplyDefaults sets each default only when its key is absent from rawConfig, so a bool that defaults to true can still be turned off.
	pluginsdk.ApplyDefaults(config, rawConfig)
	if config.TokenType == "" {
		config.TokenType = tokenPersonal
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	base, err := parseBaseURL(config.BaseURL)
	if err != nil {
		return nil, err
	}
	config.BaseURL = base
	for _, name := range config.Tools.AllowedWrites {
		if !slices.Contains(writeTools, name) {
			return nil, fmt.Errorf("tools.allowed_writes: %q is not one of %s", name, strings.Join(writeTools, ", "))
		}
	}
	return config, nil
}

// parseBaseURL accepts an https address, or http on this machine only, with no credentials, query or fragment, so the token is never sent in the clear across a network.
func parseBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	bad := errors.New("base_url must be an https address such as https://app.lightdash.cloud")
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", bad
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return "", bad
		}
	default:
		return "", bad
	}
	path := strings.TrimRight(u.Path, "/")
	// People paste the API root; the plugin adds it itself.
	path = strings.TrimSuffix(path, "/api/v1")
	return u.Scheme + "://" + strings.ToLower(u.Host) + path, nil
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// authorization is the header value Lightdash expects for the token type.
func (c *Config) authorization() string {
	if c.TokenType == tokenServiceAccount {
		return "Bearer " + c.APIToken
	}
	return "ApiKey " + c.APIToken
}

func (s *Source) client(ctx context.Context, config *Config) *client {
	h := s.httpClient
	if h == nil {
		h = pluginsdk.HTTPClient(ctx)
	} else {
		copied := *h
		h = &copied
	}
	return newClient(h, config.BaseURL, config.authorization())
}

// Validate validates the plugin configuration without calling Lightdash.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type discovery struct {
	config *Config
	c      *client
	result *pluginsdk.DiscoveryResult
	edges  map[string]bool
	assets map[string]bool
}

// Discover catalogues the organisation's projects and their content.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	d := &discovery{
		config: config,
		c:      s.client(ctx, config),
		result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		edges:  map[string]bool{},
		assets: map[string]bool{},
	}

	org, err := d.c.getOrganization(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the Lightdash organization: %w", err)
	}
	orgMRN := d.config.AssetMRN(orgType, provider, org.OrganizationUUID)
	d.addAsset(orgMRN, orgType, orDefault(org.Name, org.OrganizationUUID), nil, map[string]any{"organization_uuid": org.OrganizationUUID}, nil, nil)

	projects, err := d.c.listProjects(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Lightdash projects: %w", err)
	}
	for _, want := range config.Projects {
		if !slices.ContainsFunc(projects, func(p orgProject) bool { return matches(want, p.ProjectUUID, p.Name) }) {
			log.Warn().Str("project", want).Msg("Configured project is not in Lightdash, or the token cannot see it")
		}
	}
	sort.Slice(projects, func(i, j int) bool { return projects[i].ProjectUUID < projects[j].ProjectUUID })
	for _, p := range projects {
		if p.Type == previewProject && !config.IncludePreviewProjects {
			continue
		}
		if len(config.Projects) > 0 && !slices.ContainsFunc(config.Projects, func(want string) bool { return matches(want, p.ProjectUUID, p.Name) }) {
			continue
		}
		if err := d.discoverProject(ctx, orgMRN, p); err != nil {
			return nil, err
		}
	}

	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Lightdash discovery completed")
	return d.result, nil
}

func (d *discovery) projectLink(projectUUID, path string) []pluginsdk.AssetExternalLink {
	return []pluginsdk.AssetExternalLink{{Name: "Open in Lightdash", URL: d.config.BaseURL + "/projects/" + url.PathEscape(projectUUID) + path}}
}

func (d *discovery) discoverProject(ctx context.Context, orgMRN string, listed orgProject) error {
	p, err := d.c.getProject(ctx, listed.ProjectUUID)
	if err != nil {
		return fmt.Errorf("reading Lightdash project %s: %w", listed.Name, err)
	}
	wc := p.WarehouseConnection
	warehouseType := orDefault(strings.ToLower(wc.Type), strings.ToLower(listed.WarehouseType))
	m := map[string]any{"project_uuid": p.ProjectUUID}
	setString(m, "project_type", orDefault(p.Type, listed.Type))
	setString(m, "created_by", listed.CreatedByUserName)
	setString(m, "upstream_project_uuid", p.UpstreamProjectUUID)
	setString(m, "warehouse_type", warehouseType)
	setString(m, "warehouse_host", wc.hostName())
	setString(m, "warehouse_port", wc.portString())
	setString(m, "warehouse_database", wc.databaseName())
	setString(m, "warehouse_schema", wc.schemaName())
	setString(m, "warehouse_account", wc.Account)
	dc := p.DBTConnection
	setString(m, "dbt_connection_type", dc.Type)
	setString(m, "dbt_repository", stripCredentials(dc.Repository))
	setString(m, "dbt_branch", dc.Branch)
	setString(m, "dbt_project_sub_path", dc.ProjectSubPath)
	setString(m, "dbt_host_domain", dc.HostDomain)
	setString(m, "dbt_target", dc.Target)
	setString(m, "dbt_environment_id", dc.EnvironmentID)
	setString(m, "dbt_version", p.DBTVersion)
	projectMRN := d.config.AssetMRN(projectType, provider, p.ProjectUUID)
	d.addAsset(projectMRN, projectType, orDefault(p.Name, listed.Name), nil, m, nil, d.projectLink(p.ProjectUUID, "/home"))
	d.link(orgMRN, projectMRN, "CONTAINS")

	explores, err := d.discoverExplores(ctx, p, warehouseType, projectMRN)
	if err != nil {
		return err
	}
	if d.config.IncludeSpaces {
		if err := d.discoverSpaces(ctx, p.ProjectUUID, projectMRN); err != nil {
			return err
		}
	}
	charts := map[string]string{}
	if d.config.IncludeCharts {
		list, err := d.c.listCharts(ctx, p.ProjectUUID)
		if err != nil {
			return fmt.Errorf("listing charts of Lightdash project %s: %w", p.Name, err)
		}
		sort.Slice(list, func(i, j int) bool { return list[i].UUID < list[j].UUID })
		for _, cs := range list {
			// SQL runner charts have no explore and are read through another API.
			if cs.Source == "sql" {
				continue
			}
			ch, err := d.c.getChart(ctx, p.ProjectUUID, cs.UUID)
			if err != nil {
				return fmt.Errorf("reading Lightdash chart %s: %w", cs.Name, err)
			}
			charts[ch.UUID] = d.addChart(ch, cs.ChartKind, explores)
		}
	}
	if d.config.IncludeDashboards {
		if err := d.discoverDashboards(ctx, p.ProjectUUID, explores, charts); err != nil {
			return err
		}
	}
	return nil
}

// discoverExplores records each explore and returns their MRNs by name.
func (d *discovery) discoverExplores(ctx context.Context, p *project, warehouseType, projectMRN string) (map[string]string, error) {
	list, err := d.c.listExplores(ctx, p.ProjectUUID)
	if err != nil {
		return nil, fmt.Errorf("listing explores of Lightdash project %s: %w", p.Name, err)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	out := map[string]string{}
	for _, sum := range list {
		em := d.config.AssetMRN(exploreType, provider, p.ProjectUUID, sum.Name)
		out[sum.Name] = em
		links := d.projectLink(p.ProjectUUID, "/tables/"+url.PathEscape(sum.Name))
		if len(sum.Errors) > 0 {
			// An explore that fails to compile has no tables or fields to read; it is recorded with its errors.
			m := map[string]any{"explore_name": sum.Name, "project_uuid": p.ProjectUUID}
			setString(m, "explore_type", sum.Type)
			var errs []string
			for _, e := range sum.Errors {
				errs = append(errs, e.Message)
			}
			m["errors"] = errs
			d.addAsset(em, exploreType, orDefault(sum.Label, sum.Name), nil, m, nil, links)
			d.link(projectMRN, em, "CONTAINS")
			continue
		}
		ex, err := d.c.getExplore(ctx, p.ProjectUUID, sum.Name)
		if err != nil {
			return nil, fmt.Errorf("reading explore %s of Lightdash project %s: %w", sum.Name, p.Name, err)
		}
		d.addExplore(p, warehouseType, em, ex, links)
		d.link(projectMRN, em, "CONTAINS")
	}
	return out, nil
}

// fieldColumn is a dimension or metric recorded as a column, named by the field ID charts and query results use. Lightdash does not say whether a field can be null, so no nullability is sent.
type fieldColumn struct {
	Name        string `json:"column_name"`
	DataType    string `json:"data_type"`
	Description string `json:"description,omitempty"`
	PrimaryKey  bool   `json:"is_primary_key,omitempty"`
	FieldKind   string `json:"field_kind"`
	Label       string `json:"label,omitempty"`
	Table       string `json:"table"`
	Hidden      bool   `json:"hidden,omitempty"`
}

// fieldID is Lightdash's ID for a field: its table and name joined by an underscore, with dots in the name doubled to underscores.
func fieldID(table, name string) string {
	return table + "_" + strings.ReplaceAll(name, ".", "__")
}

// exploreTables is the explore's base table followed by its joined tables, each once.
func exploreTables(ex *explore) []string {
	names := []string{ex.BaseTable}
	for _, j := range ex.JoinedTables {
		if !slices.Contains(names, j.Table) {
			names = append(names, j.Table)
		}
	}
	return names
}

func (d *discovery) addExplore(p *project, warehouseType, em string, ex *explore, links []pluginsdk.AssetExternalLink) {
	base := ex.Tables[ex.BaseTable]
	m := map[string]any{"explore_name": ex.Name, "project_uuid": p.ProjectUUID}
	setString(m, "explore_type", ex.Type)
	setString(m, "base_table", ex.BaseTable)
	var joined []string
	for _, j := range ex.JoinedTables {
		joined = append(joined, j.Table)
	}
	if len(joined) > 0 {
		sort.Strings(joined)
		m["joined_tables"] = slices.Compact(joined)
	}
	setString(m, "database", base.Database)
	setString(m, "schema", base.Schema)
	setString(m, "sql_table", base.SQLTable)
	setString(m, "dbt_model", base.DBTModelUniqueID)
	setString(m, "target_database", ex.TargetDatabase)
	setString(m, "group_label", ex.GroupLabel)
	setString(m, "yml_path", ex.YMLPath)
	setString(m, "sql_path", ex.SQLPath)

	var cols []fieldColumn
	if d.config.IncludeFields {
		for _, name := range exploreTables(ex) {
			t, ok := ex.Tables[name]
			if !ok {
				continue
			}
			for _, key := range sortedKeys(t.Dimensions) {
				f := t.Dimensions[key]
				// Time-interval dimensions such as created_day are derived from their base dimension, which is recorded instead.
				if f.TimeIntervalBaseDimensionName != "" {
					continue
				}
				cols = append(cols, toColumn(name, f, "dimension", slices.Contains(t.PrimaryKey, f.Name)))
			}
			for _, key := range sortedKeys(t.Metrics) {
				cols = append(cols, toColumn(name, t.Metrics[key], "metric", false))
			}
		}
	}
	d.addAsset(em, exploreType, orDefault(ex.Label, ex.Name), strPtr(base.Description), m, cols, links)

	if !d.config.DiscoverLineage {
		return
	}
	warehouse := orDefault(warehouseType, ex.TargetDatabase)
	bigQuery := strings.EqualFold(warehouse, "bigquery")
	for _, name := range exploreTables(ex) {
		t, ok := ex.Tables[name]
		if !ok {
			continue
		}
		r, ok := tableRelation(t, bigQuery)
		if !ok {
			log.Debug().Str("explore", ex.Name).Str("table", name).Msg("The table's relation cannot be read; it gets no upstream lineage")
			continue
		}
		if strings.HasPrefix(t.DBTModelUniqueID, "model.") {
			d.link(dbtModelMRN(r, strings.TrimSpace(d.config.DBTZone)), em, "FEEDS")
		}
		if wt, ok := warehouseTableFor(warehouse, p.WarehouseConnection, r); ok {
			d.link(tableMRN(wt, strings.TrimSpace(d.config.WarehouseZone)), em, "FEEDS")
		} else {
			log.Debug().Str("explore", ex.Name).Str("warehouse", warehouse).Msg("The table cannot be named in Marmot; it gets no warehouse lineage")
		}
	}
}

func toColumn(table string, f field, kind string, primaryKey bool) fieldColumn {
	return fieldColumn{
		Name:        fieldID(orDefault(f.Table, table), f.Name),
		DataType:    orDefault(f.Type, "unknown"),
		Description: f.Description,
		PrimaryKey:  primaryKey,
		FieldKind:   kind,
		Label:       f.Label,
		Table:       orDefault(f.Table, table),
		Hidden:      f.Hidden,
	}
}

func (d *discovery) spaceMRN(uuid string) string {
	return d.config.AssetMRN(spaceType, provider, uuid)
}

func (d *discovery) discoverSpaces(ctx context.Context, projectUUID, projectMRN string) error {
	spaces, err := d.c.listSpaces(ctx, projectUUID)
	if err != nil {
		return fmt.Errorf("listing spaces of Lightdash project %s: %w", projectUUID, err)
	}
	sort.Slice(spaces, func(i, j int) bool { return spaces[i].UUID < spaces[j].UUID })
	for _, s := range spaces {
		m := map[string]any{"space_uuid": s.UUID, "project_uuid": projectUUID}
		setString(m, "parent_space_uuid", s.ParentSpaceUUID)
		setString(m, "path", s.Path)
		d.addAsset(d.spaceMRN(s.UUID), spaceType, orDefault(s.Name, s.UUID), nil, m, nil, d.projectLink(projectUUID, "/spaces/"+url.PathEscape(s.UUID)))
	}
	for _, s := range spaces {
		if s.ParentSpaceUUID == "" {
			d.link(projectMRN, d.spaceMRN(s.UUID), "CONTAINS")
		} else {
			d.link(d.spaceMRN(s.ParentSpaceUUID), d.spaceMRN(s.UUID), "CONTAINS")
		}
	}
	return nil
}

// addChart records a saved chart, its space and the explore that feeds it, and returns its MRN.
func (d *discovery) addChart(ch *savedChart, kind string, explores map[string]string) string {
	cm := d.config.AssetMRN(chartType, provider, ch.UUID)
	m := map[string]any{"chart_uuid": ch.UUID, "project_uuid": ch.ProjectUUID}
	setString(m, "space_uuid", ch.SpaceUUID)
	setString(m, "dashboard_uuid", ch.DashboardUUID)
	setString(m, "slug", ch.Slug)
	exploreName := orDefault(ch.MetricQuery.ExploreName, ch.TableName)
	setString(m, "explore", exploreName)
	if len(ch.MetricQuery.Dimensions) > 0 {
		m["dimensions"] = append([]string{}, ch.MetricQuery.Dimensions...)
	}
	if len(ch.MetricQuery.Metrics) > 0 {
		m["metrics"] = append([]string{}, ch.MetricQuery.Metrics...)
	}
	setString(m, "chart_kind", kind)
	setString(m, "chart_type", ch.ChartConfig.Type)
	setString(m, "created_at", ch.CreatedAt)
	setString(m, "updated_at", ch.UpdatedAt)
	setString(m, "updated_by", ch.UpdatedByUser.displayName())
	d.addAsset(cm, chartType, orDefault(ch.Name, ch.UUID), strPtr(ch.Description), m, nil, d.projectLink(ch.ProjectUUID, "/saved/"+url.PathEscape(ch.UUID)))
	// A chart saved inside a dashboard belongs to that dashboard, not to its space.
	if ch.DashboardUUID == "" {
		d.link(d.spaceMRN(ch.SpaceUUID), cm, "CONTAINS")
	}
	d.link(explores[exploreName], cm, "FEEDS")
	return cm
}

func (d *discovery) discoverDashboards(ctx context.Context, projectUUID string, explores, charts map[string]string) error {
	list, err := d.c.listDashboards(ctx, projectUUID)
	if err != nil {
		return fmt.Errorf("listing dashboards of Lightdash project %s: %w", projectUUID, err)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].UUID < list[j].UUID })
	for _, sum := range list {
		db, err := d.c.getDashboard(ctx, projectUUID, sum.UUID)
		if err != nil {
			return fmt.Errorf("reading Lightdash dashboard %s: %w", sum.Name, err)
		}
		dm := d.config.AssetMRN(dashboardType, provider, db.UUID)
		var chartUUIDs []string
		for _, t := range db.Tiles {
			if t.Type == "saved_chart" && t.Properties.SavedChartUUID != "" && !slices.Contains(chartUUIDs, t.Properties.SavedChartUUID) {
				chartUUIDs = append(chartUUIDs, t.Properties.SavedChartUUID)
			}
		}
		m := map[string]any{"dashboard_uuid": db.UUID, "project_uuid": projectUUID, "tile_count": len(chartUUIDs)}
		setString(m, "space_uuid", db.SpaceUUID)
		setString(m, "slug", db.Slug)
		setString(m, "created_at", db.CreatedAt)
		setString(m, "updated_at", db.UpdatedAt)
		setString(m, "updated_by", db.UpdatedByUser.displayName())
		if db.Owner != nil {
			setString(m, "owner", orDefault(db.Owner.Email, db.Owner.displayName()))
		}
		d.addAsset(dm, dashboardType, orDefault(db.Name, db.UUID), strPtr(db.Description), m, nil, d.projectLink(projectUUID, "/dashboards/"+url.PathEscape(db.UUID)))
		d.link(d.spaceMRN(db.SpaceUUID), dm, "CONTAINS")

		for _, uuid := range chartUUIDs {
			cm, ok := charts[uuid]
			if !ok && d.config.IncludeCharts {
				// Charts saved inside a dashboard may be missing from the project's chart list; read them from the tile.
				ch, err := d.c.getChart(ctx, projectUUID, uuid)
				if err != nil {
					if isNotFound(err) {
						continue
					}
					return fmt.Errorf("reading chart %s on Lightdash dashboard %s: %w", uuid, db.Name, err)
				}
				cm = d.addChart(ch, "", explores)
				charts[uuid] = cm
			}
			d.link(cm, dm, "FEEDS")
		}
	}
	return nil
}

func (d *discovery) addAsset(mrnValue, assetType, name string, description *string, metadata map[string]any, columns []fieldColumn, links []pluginsdk.AssetExternalLink) {
	if d.assets[mrnValue] {
		return
	}
	d.assets[mrnValue] = true
	asset := pluginsdk.Asset{
		MRN:           &mrnValue,
		Name:          &name,
		Description:   description,
		Type:          assetType,
		Providers:     []string{provider},
		Metadata:      metadata,
		Tags:          d.config.Tags,
		ExternalLinks: links,
	}
	if len(columns) > 0 {
		if err := pluginsdk.SetColumns(&asset, columns); err != nil {
			// Only strings and bools go in.
			panic(fmt.Sprintf("encoding columns: %v", err))
		}
	}
	d.result.Assets = append(d.result.Assets, asset)
}

// link records an edge once. An edge between two of the plugin's own assets is sent only when both are in the run, so content outside the run never becomes a dangling edge; an edge from a dbt model or warehouse table always goes.
func (d *discovery) link(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	if !d.assets[target] {
		return
	}
	if !d.assets[source] && edgeType != "FEEDS" {
		return
	}
	if !d.config.DiscoverLineage && edgeType == "FEEDS" {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if d.edges[key] {
		return
	}
	d.edges[key] = true
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// stripCredentials drops any user and password from a Git URL.
func stripCredentials(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User == nil || u.Scheme == "" {
		return raw
	}
	u.User = nil
	return u.String()
}

// matches reports whether a configured name is an object's UUID or, ignoring case, its name.
func matches(want, id, name string) bool {
	want = strings.TrimSpace(want)
	return strings.EqualFold(want, id) || strings.EqualFold(want, name)
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func strPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// jsonOutput encodes a read tool's answer.
func jsonOutput(v any) (json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encoding output: %w", err)
	}
	return data, nil
}
