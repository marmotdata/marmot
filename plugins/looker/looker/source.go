// Package looker catalogues a Looker instance through its API 4.0: folders, LookML projects, models, explores and views with their dimensions and measures, database connections, Looks, dashboards and their tiles, with lineage from warehouse tables through views and explores to Looks, tiles and dashboards. It also offers tools to run a saved Look, read content usage, validate a LookML project, send a schedule now and move a Look or dashboard between folders, and a trigger that reports failing schedules.
package looker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider       = "Looker"
	folderType     = "Folder"
	projectType    = "LookML Project"
	modelType      = "LookML Model"
	exploreType    = "Explore"
	viewType       = "LookML View"
	lookType       = "Look"
	dashboardType  = "Dashboard"
	tileType       = "Chart"
	connectionType = "Connection"
)

// Config for the Looker plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	BaseURL      string `json:"base_url" label:"Looker URL" description:"Your Looker instance over https, such as https://analytics.looker.com. Include the API port if your instance uses one, such as :19999." validate:"required"`
	ClientID     string `json:"client_id" label:"Client ID" description:"The client ID of a Looker API key, created under Admin > Users > Edit keys." validate:"required" sensitive:"true"`
	ClientSecret string `json:"client_secret" label:"Client secret" description:"The client secret shown with that API key." validate:"required" sensitive:"true"`

	Folders                []string `json:"folders,omitempty" group:"Discovery" label:"Folders" description:"Only catalog Looks and dashboards in these folders and the folders inside them, by name or ID. Leave empty for every shared folder."`
	Models                 []string `json:"models,omitempty" group:"Discovery" label:"Models" description:"Only catalog these LookML models and their explores and views. Leave empty for every model."`
	IncludeLooks           bool     `json:"include_looks" group:"Discovery" label:"Looks" description:"Catalog saved Looks. This costs one request per Look." default:"true"`
	IncludeDashboards      bool     `json:"include_dashboards" group:"Discovery" label:"Dashboards" description:"Catalog dashboards and their tiles. This costs one request per dashboard." default:"true"`
	IncludeFields          bool     `json:"include_fields" group:"Discovery" label:"Fields" description:"Record each explore's and view's dimensions and measures as its columns." default:"true"`
	IncludeConnections     bool     `json:"include_connections" group:"Discovery" label:"Connections" description:"Catalog Looker's database connections, without their credentials." default:"true"`
	IncludeOwners          bool     `json:"include_owners" group:"Discovery" label:"Owners" description:"Record the email address of each Look's, dashboard's and folder's owner. This costs one request per owner." default:"true"`
	IncludePersonalFolders bool     `json:"include_personal_folders" group:"Discovery" label:"Personal folders" description:"Also catalog folders and content in users' personal folders." default:"false"`
	DiscoverLineage        bool     `json:"discover_lineage" group:"Discovery" label:"Lineage" description:"Link warehouse tables, views, explores, Looks, tiles and dashboards." default:"true"`

	ConnectionMap map[string]string `json:"connection_map,omitempty" group:"Advanced" label:"Connection zones" description:"Marmot zone of each connection's warehouse, as Looker connection name to zone. Without it, warehouses reached by host carry the host as a hint."`
}

// Example configuration for the plugin
var _ = `
base_url: "https://analytics.looker.com"
client_id: "${LOOKER_CLIENT_ID}"
client_secret: "${LOOKER_CLIENT_SECRET}"
folders:
  - "Finance"
connection_map:
  snowflake_prod: "prod"
tags:
  - "looker"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "looker",
		MarmotVersion: ">=0.17.0",
		Name:          "Looker",
		Description:   "Discover folders, LookML models, explores, views, Looks and dashboards from Looker, with lineage from warehouse tables to dashboards",
		Icon:          "looker",
		Category:      "dashboard",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Unread Parts"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "Looker folder metadata fields"),
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "LookML project metadata fields"),
			pluginsdk.AssetSchemaOf(ModelFields{}, modelType, "LookML model metadata fields"),
			pluginsdk.AssetSchemaOf(ExploreFields{}, exploreType, "Looker explore metadata fields"),
			pluginsdk.AssetSchemaOf(ViewFields{}, viewType, "LookML view metadata fields"),
			pluginsdk.AssetSchemaOf(LookFields{}, lookType, "Looker Look metadata fields"),
			pluginsdk.AssetSchemaOf(DashboardFields{}, dashboardType, "Looker dashboard metadata fields"),
			pluginsdk.AssetSchemaOf(TileFields{}, tileType, "Looker dashboard tile metadata fields"),
			pluginsdk.AssetSchemaOf(ConnectionFields{}, connectionType, "Looker connection metadata fields. Credentials are never read"),
		},
	}
}

// Source implements the Looker plugin.
type Source struct {
	// httpClient replaces the SDK's HTTP client. Only tests set it, to trust a fake's certificate.
	httpClient *http.Client
}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// loadConfig decodes, defaults and checks a raw config without calling Looker. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// ApplyDefaults sets each default only when its key is absent from rawConfig, so a bool that defaults to true can still be turned off.
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	base, err := parseBaseURL(config.BaseURL)
	if err != nil {
		return nil, err
	}
	config.BaseURL = base
	return config, nil
}

// parseBaseURL accepts only an https instance address with no credentials, query or fragment: the client secret and access token are sent there.
func parseBaseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("base_url must be an https address such as https://analytics.looker.com")
	}
	path := strings.TrimRight(u.Path, "/")
	// People paste the API root; the plugin adds it itself.
	path = strings.TrimSuffix(path, apiPath)
	return "https://" + strings.ToLower(u.Host) + path, nil
}

func (s *Source) client(ctx context.Context, config *Config) *client {
	h := s.httpClient
	if h == nil {
		h = pluginsdk.HTTPClient(ctx)
	} else {
		copied := *h
		h = &copied
	}
	return newClient(h, config.BaseURL, config.ClientID, config.ClientSecret)
}

// Validate validates the plugin configuration without calling Looker.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// viewInfo gathers what the explores in a run say about one view.
type viewInfo struct {
	project, name string
	sqlTable      string
	connection    string
	dialect       string
	columns       map[string]fieldColumn
	explores      []string
}

type discovery struct {
	config      *Config
	c           *client
	result      *pluginsdk.DiscoveryResult
	edges       map[string]bool
	assets      map[string]bool
	connections map[string]dbConnection
	users       map[string]*user
	folders     map[string]folder
	inScope     map[string]bool
	explores    map[string]string
	looks       map[string]string
	// left names the personal folders left out with the Looks and dashboards in them, and personal holds those dashboards.
	left     []leftOut
	personal []dashboard
}

// Discover catalogues the instance's LookML, connections, folders, Looks and dashboards.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	d := &discovery{
		config:      config,
		c:           s.client(ctx, config),
		result:      &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		edges:       map[string]bool{},
		assets:      map[string]bool{},
		connections: map[string]dbConnection{},
		users:       map[string]*user{},
		folders:     map[string]folder{},
		inScope:     map[string]bool{},
		explores:    map[string]string{},
		looks:       map[string]string{},
	}

	if config.IncludeConnections || config.DiscoverLineage {
		if err := d.discoverConnections(ctx); err != nil {
			return nil, err
		}
	}
	if err := d.discoverLookML(ctx); err != nil {
		return nil, err
	}
	if config.IncludeLooks || config.IncludeDashboards {
		if err := d.discoverFolders(ctx); err != nil {
			return nil, err
		}
	}
	if config.IncludeLooks {
		if err := d.discoverLooks(ctx); err != nil {
			return nil, err
		}
	}
	if config.IncludeDashboards {
		if err := d.discoverDashboards(ctx); err != nil {
			return nil, err
		}
	}

	if err := d.leaveTiles(ctx); err != nil {
		return nil, err
	}
	letGo(ctx, d.result, d.left)

	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Looker discovery completed")
	return d.result, nil
}

func (d *discovery) discoverConnections(ctx context.Context) error {
	conns, err := d.c.listConnections(ctx)
	if err != nil {
		return fmt.Errorf("listing Looker connections: %w", err)
	}
	sort.Slice(conns, func(i, j int) bool { return conns[i].Name < conns[j].Name })
	for _, conn := range conns {
		d.connections[conn.Name] = conn
		if !d.config.IncludeConnections {
			continue
		}
		m := map[string]any{"connection_name": conn.Name}
		setString(m, "dialect", conn.dialectName())
		setString(m, "host", conn.Host)
		setString(m, "port", conn.Port)
		setString(m, "database", conn.Database)
		setString(m, "schema", conn.Schema)
		d.addAsset(d.config.AssetMRN(connectionType, provider, conn.Name), connectionType, conn.Name, nil, m, nil, nil)
	}
	return nil
}

func (d *discovery) discoverLookML(ctx context.Context) error {
	projects, err := d.c.listProjects(ctx)
	if err != nil {
		return fmt.Errorf("listing LookML projects: %w", err)
	}
	models, err := d.c.listModels(ctx)
	if err != nil {
		return fmt.Errorf("listing LookML models: %w", err)
	}
	for _, want := range d.config.Models {
		if !slices.ContainsFunc(models, func(m lookmlModel) bool { return strings.EqualFold(strings.TrimSpace(want), m.Name) }) {
			log.Warn().Str("model", want).Msg("Configured model is not in Looker, or the API key cannot see it")
			d.result.NotRead = append(d.result.NotRead, pluginsdk.NotRead{Under: d.config.AssetMRN(modelType, provider, strings.TrimSpace(want)), Type: modelType, Reason: "Some models the pipeline names are not in Looker, or the API key cannot see them. If one is gone, take it out of the pipeline."})
		}
	}
	var picked []lookmlModel
	usedProjects := map[string]bool{}
	for _, m := range models {
		if len(d.config.Models) > 0 && !slices.ContainsFunc(d.config.Models, func(want string) bool { return strings.EqualFold(strings.TrimSpace(want), m.Name) }) {
			continue
		}
		picked = append(picked, m)
		usedProjects[m.ProjectName] = true
	}
	sort.Slice(picked, func(i, j int) bool { return picked[i].Name < picked[j].Name })

	projectMRNs := map[string]string{}
	sort.Slice(projects, func(i, j int) bool { return projects[i].ID < projects[j].ID })
	for _, p := range projects {
		// A model filter narrows projects to the ones its models belong to.
		if len(d.config.Models) > 0 && !usedProjects[p.ID] {
			continue
		}
		m := map[string]any{
			"project_id":          p.ID,
			"uses_git":            p.UsesGit,
			"validation_required": p.ValidationRequired,
		}
		setString(m, "git_remote_url", stripCredentials(p.GitRemoteURL))
		setString(m, "git_production_branch", p.GitProductionBranch)
		setString(m, "pull_request_mode", p.PullRequestMode)
		pm := d.config.AssetMRN(projectType, provider, p.ID)
		projectMRNs[p.ID] = pm
		d.addAsset(pm, projectType, orDefault(p.Name, p.ID), nil, m, nil, nil)
	}

	views := map[string]*viewInfo{}
	var viewOrder []string
	for _, model := range picked {
		modelMRN := d.config.AssetMRN(modelType, provider, model.Name)
		m := map[string]any{"model_name": model.Name}
		setString(m, "project_name", model.ProjectName)
		if !model.UnlimitedDBConnections && len(model.AllowedDBConnectionNames) > 0 {
			allowed := append([]string{}, model.AllowedDBConnectionNames...)
			sort.Strings(allowed)
			m["allowed_connections"] = allowed
		}
		d.addAsset(modelMRN, modelType, orDefault(model.Label, model.Name), nil, m, nil, nil)
		d.link(projectMRNs[model.ProjectName], modelMRN, "CONTAINS")

		navs := append([]navExplore{}, model.Explores...)
		sort.Slice(navs, func(i, j int) bool { return navs[i].Name < navs[j].Name })
		for _, nav := range navs {
			ex, err := d.c.getExplore(ctx, model.Name, nav.Name)
			if err != nil {
				return fmt.Errorf("reading explore %s of LookML model %s: %w", nav.Name, model.Name, err)
			}
			exploreMRN := d.addExplore(model, ex)
			d.link(modelMRN, exploreMRN, "CONTAINS")
			d.collectViews(model, ex, exploreMRN, views, &viewOrder)
		}
	}

	for _, key := range viewOrder {
		v := views[key]
		vm := d.config.AssetMRN(viewType, provider, v.project, v.name)
		m := map[string]any{"view_name": v.name}
		setString(m, "project_name", v.project)
		setString(m, "sql_table_name", v.sqlTable)
		setString(m, "connection", v.connection)
		var cols []fieldColumn
		if d.config.IncludeFields {
			for _, name := range sortedKeys(v.columns) {
				cols = append(cols, v.columns[name])
			}
		}
		d.addAsset(vm, viewType, v.name, nil, m, cols, nil)
		d.link(projectMRNs[v.project], vm, "CONTAINS")
		for _, em := range v.explores {
			d.link(vm, em, "FEEDS")
		}
		if d.config.DiscoverLineage && v.sqlTable != "" {
			conn := d.connections[v.connection]
			if wt, ok := warehouseTableFor(orDefault(conn.dialectName(), v.dialect), conn, v.sqlTable); ok {
				d.link(tableMRN(wt, strings.TrimSpace(d.config.ConnectionMap[v.connection])), vm, "FEEDS")
			} else {
				log.Debug().Str("view", v.name).Str("dialect", v.dialect).Msg("The view's table cannot be named in Marmot; it gets no warehouse lineage")
			}
		}
	}
	return nil
}

// fieldColumn is a dimension or measure recorded as a column. Looker does not say whether a field can be null, so no nullability is sent.
type fieldColumn struct {
	Name        string `json:"column_name"`
	DataType    string `json:"data_type"`
	Description string `json:"description,omitempty"`
	PrimaryKey  bool   `json:"is_primary_key,omitempty"`
	FieldKind   string `json:"field_kind"`
	Label       string `json:"label,omitempty"`
	View        string `json:"view,omitempty"`
	Hidden      bool   `json:"hidden,omitempty"`
}

func toColumn(f exploreField, kind string) fieldColumn {
	return fieldColumn{
		Name:        f.Name,
		DataType:    orDefault(f.Type, "unknown"),
		Description: f.Description,
		PrimaryKey:  f.PrimaryKey,
		FieldKind:   kind,
		Label:       f.LabelShort,
		View:        f.viewName(),
		Hidden:      f.Hidden,
	}
}

func (d *discovery) addExplore(model lookmlModel, ex *explore) string {
	name := orDefault(ex.Name, ex.ID)
	exploreMRN := d.config.AssetMRN(exploreType, provider, model.Name, name)
	d.explores[model.Name+"|"+name] = exploreMRN

	conn := d.connections[ex.ConnectionName]
	m := map[string]any{
		"model_name":   model.Name,
		"explore_name": name,
		"hidden":       ex.Hidden,
	}
	setString(m, "project_name", orDefault(ex.ProjectName, model.ProjectName))
	setString(m, "base_view", ex.ViewName)
	setString(m, "sql_table_name", ex.SQLTableName)
	setString(m, "connection", ex.ConnectionName)
	setString(m, "dialect", orDefault(conn.dialectName(), ex.DialectName))
	setString(m, "group_label", ex.GroupLabel)
	setString(m, "source_file", ex.SourceFile)
	var joined []string
	for _, j := range ex.Joins {
		joined = append(joined, j.viewName())
	}
	if len(joined) > 0 {
		sort.Strings(joined)
		m["joined_views"] = slices.Compact(joined)
	}

	var cols []fieldColumn
	if d.config.IncludeFields {
		for _, f := range ex.Fields.Dimensions {
			cols = append(cols, toColumn(f, "dimension"))
		}
		for _, f := range ex.Fields.Measures {
			cols = append(cols, toColumn(f, "measure"))
		}
	}
	links := []pluginsdk.AssetExternalLink{{Name: "Open in Looker", URL: d.config.BaseURL + "/explore/" + url.PathEscape(model.Name) + "/" + url.PathEscape(name)}}
	d.addAsset(exploreMRN, exploreType, orDefault(ex.Label, name), strPtr(ex.Description), m, cols, links)
	return exploreMRN
}

// collectViews records the explore's base view and joined views, with the table each reads and the fields each contributes.
func (d *discovery) collectViews(model lookmlModel, ex *explore, exploreMRN string, views map[string]*viewInfo, order *[]string) {
	project := orDefault(ex.ProjectName, model.ProjectName)
	get := func(name string) *viewInfo {
		key := project + "|" + name
		v, ok := views[key]
		if !ok {
			v = &viewInfo{project: project, name: name, columns: map[string]fieldColumn{}}
			views[key] = v
			*order = append(*order, key)
		}
		if !slices.Contains(v.explores, exploreMRN) {
			v.explores = append(v.explores, exploreMRN)
		}
		if v.connection == "" {
			v.connection = ex.ConnectionName
			v.dialect = ex.DialectName
		}
		return v
	}
	if ex.ViewName != "" {
		v := get(ex.ViewName)
		if v.sqlTable == "" {
			v.sqlTable = ex.SQLTableName
		}
	}
	for _, j := range ex.Joins {
		v := get(j.viewName())
		if v.sqlTable == "" {
			v.sqlTable = j.SQLTableName
		}
	}
	for kind, fields := range map[string][]exploreField{"dimension": ex.Fields.Dimensions, "measure": ex.Fields.Measures} {
		for _, f := range fields {
			if f.viewName() == "" {
				continue
			}
			v := get(f.viewName())
			col := toColumn(f, kind)
			// A field joined under another name is still the view's own field.
			col.Name = f.viewName() + "." + strings.TrimPrefix(f.Name, f.View+".")
			col.View = ""
			if _, seen := v.columns[col.Name]; !seen {
				v.columns[col.Name] = col
			}
		}
	}
}

func (d *discovery) discoverFolders(ctx context.Context) error {
	folders, err := d.c.listFolders(ctx)
	if err != nil {
		return fmt.Errorf("listing Looker folders: %w", err)
	}
	if len(folders) == 0 {
		// Looker always has its Shared folder, so the key may see none.
		d.result.NotRead = append(d.result.NotRead, pluginsdk.NotRead{Type: folderType, Reason: "Looker showed no folder at all. The API key may lack the right to see them."})
	}
	for _, f := range folders {
		d.folders[f.ID] = f
	}
	for _, want := range d.config.Folders {
		if !slices.ContainsFunc(folders, func(f folder) bool { return matches(want, f.ID, f.Name) }) {
			log.Warn().Str("folder", want).Msg("Configured folder is not in Looker, or the API key cannot see it")
			d.result.NotRead = append(d.result.NotRead, pluginsdk.NotRead{Type: folderType, Reason: "Some folders the pipeline names are not in Looker, or the API key cannot see them. If one is gone, take it out of the pipeline."})
		}
	}
	sort.Slice(folders, func(i, j int) bool { return folders[i].ID < folders[j].ID })
	for _, f := range folders {
		if d.folderInScope(f.ID) {
			d.inScope[f.ID] = true
		}
	}
	for _, f := range folders {
		if !d.inScope[f.ID] {
			continue
		}
		m := map[string]any{"folder_id": f.ID, "is_personal": f.IsPersonal || f.IsPersonalDescendant}
		setString(m, "parent_id", f.ParentID)
		setString(m, "created_at", f.CreatedAt)
		if err := d.setOwner(ctx, m, f.CreatorID); err != nil {
			return fmt.Errorf("reading the creator of Looker folder %s: %w", f.Name, err)
		}
		fm := d.folderMRN(f.ID)
		links := []pluginsdk.AssetExternalLink{{Name: "Open in Looker", URL: d.config.BaseURL + "/folders/" + url.PathEscape(f.ID)}}
		d.addAsset(fm, folderType, f.Name, nil, m, nil, links)
	}
	for _, f := range folders {
		if d.leavesOutPersonal(f) {
			d.left = append(d.left, leftOut{d.folderMRN(f.ID), folderType})
		}
	}
	for _, f := range folders {
		if d.inScope[f.ID] && d.inScope[f.ParentID] {
			d.link(d.folderMRN(f.ParentID), d.folderMRN(f.ID), "CONTAINS")
		}
	}
	return nil
}

func (d *discovery) leavesOutPersonal(f folder) bool {
	return !d.config.IncludePersonalFolders && (f.IsPersonal || f.IsPersonalDescendant || f.IsUsersRoot)
}

// inPersonal reports whether content is in a folder that is left out as personal.
func (d *discovery) inPersonal(folderID string) bool {
	f, ok := d.folders[folderID]
	return ok && d.leavesOutPersonal(f)
}

// isTile reports whether an element shows data, not text.
func (e *dashboardElement) isTile() bool {
	return e.query() != nil || e.LookID != "" || e.MergeResultID != ""
}

// maxPersonalRead bounds the personal dashboards one run reads for their tiles, those in folders the config names first.
const maxPersonalRead = 200

// leaveTiles names the tiles of the dashboards left out. A tile feeds its dashboard and is in nothing, so it doesn't go with the folder, and the list of dashboards has no tiles.
func (d *discovery) leaveTiles(ctx context.Context) error {
	// Once a run sends something, tiles go by not being sent. A name in the config that Looker doesn't have is no reason to read every personal dashboard.
	if len(d.result.Assets) > 0 || !pluginsdk.AcceptsNotRead(ctx) {
		return nil
	}
	sort.SliceStable(d.personal, func(i, j int) bool {
		return d.inNamedFolder(d.personal[i].folderID()) && !d.inNamedFolder(d.personal[j].folderID())
	})
	if n := len(d.personal); n > maxPersonalRead {
		log.Warn().Int("dashboards", n).Int("read", maxPersonalRead).Msg("Did not read every dashboard in a personal folder, so the tiles of the others stay if Marmot has them")
		d.personal = d.personal[:maxPersonalRead]
	}
	for _, listed := range d.personal {
		id := listed.ID
		db, err := d.c.getDashboard(ctx, id)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			log.Warn().Err(err).Msg("Failed to read a dashboard in a personal folder, so its tiles stay if Marmot has them")
			continue
		}
		for _, e := range db.DashboardElements {
			if !e.isTile() {
				continue
			}
			d.left = append(d.left, leftOut{d.config.AssetMRN(tileType, provider, id, e.ID), tileType})
		}
	}
	return nil
}

// folderInScope reports whether content in a folder is catalogued: personal and embed folders only on request, and with a folders setting only the named folders and those inside them.
func (d *discovery) folderInScope(id string) bool {
	f, ok := d.folders[id]
	if !ok {
		return false
	}
	if f.IsEmbed || f.IsEmbedSharedRoot || f.IsEmbedUsersRoot {
		return false
	}
	if d.leavesOutPersonal(f) {
		return false
	}
	return len(d.config.Folders) == 0 || d.inNamedFolder(id)
}

// inNamedFolder reports whether a folder is one the config names or inside one.
func (d *discovery) inNamedFolder(id string) bool {
	f := d.folders[id]
	seen := map[string]bool{}
	for cur, ok := f, true; ok && !seen[cur.ID]; cur, ok = d.folders[cur.ParentID] {
		seen[cur.ID] = true
		if slices.ContainsFunc(d.config.Folders, func(want string) bool { return matches(want, cur.ID, cur.Name) }) {
			return true
		}
	}
	return false
}

func (d *discovery) folderMRN(id string) string {
	return d.config.AssetMRN(folderType, provider, id)
}

func (d *discovery) discoverLooks(ctx context.Context) error {
	looks, err := d.c.listLooks(ctx)
	if err != nil {
		return fmt.Errorf("listing Looker Looks: %w", err)
	}
	sort.Slice(looks, func(i, j int) bool { return looks[i].ID < looks[j].ID })
	for _, listed := range looks {
		if d.inPersonal(listed.FolderID) {
			d.left = append(d.left, leftOut{d.config.AssetMRN(lookType, provider, listed.ID), lookType})
		}
		if listed.Deleted || !d.inScope[listed.FolderID] {
			continue
		}
		lk, err := d.c.getLook(ctx, listed.ID)
		if err != nil {
			return fmt.Errorf("reading Looker Look %s: %w", listed.ID, err)
		}
		if lk.Deleted || !d.inScope[lk.FolderID] {
			continue
		}
		lm := d.config.AssetMRN(lookType, provider, lk.ID)
		d.looks[lk.ID] = lm
		m := map[string]any{"look_id": lk.ID, "folder_id": lk.FolderID, "public": lk.Public}
		setString(m, "created_at", lk.CreatedAt)
		setQuery(m, lk.Query)
		if err := d.setOwner(ctx, m, lk.UserID); err != nil {
			return fmt.Errorf("reading the owner of Looker Look %s: %w", lk.ID, err)
		}
		links := []pluginsdk.AssetExternalLink{{Name: "Open in Looker", URL: d.config.BaseURL + "/looks/" + url.PathEscape(lk.ID)}}
		d.addAsset(lm, lookType, orDefault(lk.Title, "Look "+lk.ID), strPtr(lk.Description), m, nil, links)
		d.link(d.folderMRN(lk.FolderID), lm, "CONTAINS")
		d.link(d.exploreOf(lk.Query), lm, "FEEDS")
	}
	return nil
}

func (d *discovery) discoverDashboards(ctx context.Context) error {
	dashboards, err := d.c.listDashboards(ctx)
	if err != nil {
		return fmt.Errorf("listing Looker dashboards: %w", err)
	}
	sort.Slice(dashboards, func(i, j int) bool { return dashboards[i].ID < dashboards[j].ID })
	for _, listed := range dashboards {
		if !strings.Contains(listed.ID, "::") && d.inPersonal(listed.folderID()) {
			d.left = append(d.left, leftOut{d.config.AssetMRN(dashboardType, provider, listed.ID), dashboardType})
			d.personal = append(d.personal, listed)
		}
		// LookML dashboards have model::name IDs and live in the project's files, not in a folder.
		if strings.Contains(listed.ID, "::") || listed.Deleted || !d.inScope[listed.folderID()] {
			continue
		}
		db, err := d.c.getDashboard(ctx, listed.ID)
		if err != nil {
			return fmt.Errorf("reading Looker dashboard %s: %w", listed.ID, err)
		}
		if db.Deleted || !d.inScope[db.folderID()] {
			continue
		}
		dm := d.config.AssetMRN(dashboardType, provider, db.ID)
		elements := append([]dashboardElement{}, db.DashboardElements...)
		sort.Slice(elements, func(i, j int) bool { return elements[i].ID < elements[j].ID })
		var tiles []dashboardElement
		for _, e := range elements {
			if e.isTile() {
				tiles = append(tiles, e)
			}
		}
		m := map[string]any{"dashboard_id": db.ID, "folder_id": db.folderID(), "hidden": db.Hidden, "tile_count": len(tiles)}
		setString(m, "created_at", db.CreatedAt)
		if err := d.setOwner(ctx, m, db.UserID); err != nil {
			return fmt.Errorf("reading the owner of Looker dashboard %s: %w", db.ID, err)
		}
		links := []pluginsdk.AssetExternalLink{{Name: "Open in Looker", URL: d.config.BaseURL + "/dashboards/" + url.PathEscape(db.ID)}}
		d.addAsset(dm, dashboardType, orDefault(db.Title, "Dashboard "+db.ID), strPtr(db.Description), m, nil, links)
		d.link(d.folderMRN(db.folderID()), dm, "CONTAINS")

		for _, e := range tiles {
			tm := d.config.AssetMRN(tileType, provider, db.ID, e.ID)
			tmeta := map[string]any{"element_id": e.ID, "dashboard_id": db.ID}
			setString(tmeta, "element_type", e.Type)
			setString(tmeta, "look_id", e.LookID)
			q := e.query()
			setQuery(tmeta, q)
			name := e.Title
			if name == "" {
				name = e.TitleText
			}
			if name == "" && e.Look != nil {
				name = e.Look.Title
			}
			if name == "" {
				name = "Tile " + e.ID
			}
			d.addAsset(tm, tileType, name, nil, tmeta, nil, nil)
			if lm, ok := d.looks[e.LookID]; ok {
				d.link(lm, tm, "FEEDS")
			} else {
				d.link(d.exploreOf(q), tm, "FEEDS")
			}
			d.link(tm, dm, "FEEDS")
		}
	}
	return nil
}

// exploreOf is the MRN of the explore a query runs against, when that explore is in this run.
func (d *discovery) exploreOf(q *query) string {
	if q == nil {
		return ""
	}
	return d.explores[q.Model+"|"+q.View]
}

func setQuery(m map[string]any, q *query) {
	if q == nil {
		return
	}
	setString(m, "model", q.Model)
	setString(m, "explore", q.View)
	if len(q.Fields) > 0 {
		m["fields"] = append([]string{}, q.Fields...)
	}
}

// setOwner records a user's email address, or display name without one. A user Looker no longer has leaves no owner.
func (d *discovery) setOwner(ctx context.Context, m map[string]any, userID string) error {
	if !d.config.IncludeOwners || userID == "" {
		return nil
	}
	u, ok := d.users[userID]
	if !ok {
		var err error
		u, err = d.c.getUser(ctx, userID)
		if err != nil {
			if !isNotFound(err) {
				return err
			}
			u = nil
		}
		d.users[userID] = u
	}
	if u != nil {
		setString(m, "owner", orDefault(u.Email, u.DisplayName))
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

// link records an edge once. An edge between two of the plugin's own assets is sent only when both are in the run, so content outside the folders or models in scope never becomes a dangling edge; an edge from a warehouse table always goes.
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

// matches reports whether a configured name is an object's ID or, ignoring case, its name.
func matches(want, id, name string) bool {
	want = strings.TrimSpace(want)
	return want == id || strings.EqualFold(want, name)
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
