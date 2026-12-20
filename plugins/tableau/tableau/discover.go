package tableau

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Asset types the plugin emits.
const (
	typeWorkbook   = "Workbook"
	typeSheet      = "Chart"
	typeDashboard  = "Dashboard"
	typeDataSource = "Data Source"
)

// personalSpace is the project level of content in a user's personal space, which belongs to no project.
const personalSpace = "Personal Space"

// discovery holds what one run read and builds the assets and edges from it.
type discovery struct {
	config *Config

	projects       map[string]project
	datasourceProj map[string]string
	schedules      map[string][]string
	published      []gqlPublishedDatasource
	workbookList   []gqlWorkbook
	assets         []pluginsdk.Asset
	lineage        []pluginsdk.LineageEdge
	edges          map[string]*pluginsdk.LineageEdge
	edgeOrder      []string
	mrnsByID       map[string][]string
	takenMRNs      map[string]bool
}

func newDiscovery(cfg *Config) *discovery {
	return &discovery{
		config:         cfg,
		projects:       map[string]project{},
		datasourceProj: map[string]string{},
		schedules:      map[string][]string{},
		edges:          map[string]*pluginsdk.LineageEdge{},
		mrnsByID:       map[string][]string{},
		takenMRNs:      map[string]bool{},
	}
}

// read fetches everything the run needs. Any failed read fails the run (R-PLUGIN-8): a project path, schedule or field list left out would empty what the catalog holds.
func (d *discovery) read(ctx context.Context, c *client) error {
	projects, err := c.projects(ctx, d.config.PageSize)
	if err != nil {
		return fmt.Errorf("listing projects: %w", err)
	}
	for _, p := range projects {
		d.projects[p.ID] = p
	}

	datasources, err := c.datasources(ctx, d.config.PageSize)
	if err != nil {
		return fmt.Errorf("listing data sources: %w", err)
	}
	for _, ds := range datasources {
		d.datasourceProj[ds.ID] = ds.Project.ID
	}

	tasks, err := c.extractRefreshTasks(ctx)
	if err != nil {
		return fmt.Errorf("listing extract refresh tasks: %w", err)
	}
	for _, t := range tasks {
		label := strings.TrimSpace(t.Type + " " + t.Schedule.Frequency)
		if label == "" {
			continue
		}
		for _, ref := range []*reference{t.Workbook, t.Datasource} {
			if ref != nil && ref.ID != "" && !slices.Contains(d.schedules[ref.ID], label) {
				d.schedules[ref.ID] = append(d.schedules[ref.ID], label)
			}
		}
	}
	for id := range d.schedules {
		sort.Strings(d.schedules[id])
	}

	if d.published, err = c.publishedDatasources(ctx, d.config.PageSize); err != nil {
		return fmt.Errorf("reading published data sources: %w", err)
	}
	if d.workbookList, err = c.workbooks(ctx, d.config.PageSize); err != nil {
		return fmt.Errorf("reading workbooks: %w", err)
	}
	return nil
}

// projectPath returns the levels of a project from the top-level one down. A project the REST API did not list falls back to the name the Metadata API gives, and content outside any project to the personal space.
func (d *discovery) projectPath(projectID, projectName string) []string {
	var path []string
	seen := map[string]bool{}
	for id := projectID; id != "" && !seen[id]; {
		seen[id] = true
		p, ok := d.projects[id]
		if !ok {
			break
		}
		path = append([]string{p.Name}, path...)
		id = p.ParentProjectID
	}
	if len(path) > 0 {
		return path
	}
	if projectName != "" {
		return []string{projectName}
	}
	return []string{personalSpace}
}

func (d *discovery) build() {
	for _, ds := range d.published {
		d.addPublished(ds)
	}
	for _, wb := range d.workbookList {
		d.addWorkbook(wb)
	}
	if d.config.DiscoverLineage {
		for _, ds := range d.published {
			for _, up := range ds.UpstreamDatasources {
				for _, source := range d.mrnsByID[up.ID] {
					d.link(source, d.mrnsByID[ds.ID][0], "FEEDS", nil)
				}
			}
		}
	}
	for _, key := range d.edgeOrder {
		e := d.edges[key]
		sort.Slice(e.ColumnLineage, func(i, j int) bool {
			return e.ColumnLineage[i].ToColumn+"\x00"+strings.Join(e.ColumnLineage[i].FromColumns, ",") <
				e.ColumnLineage[j].ToColumn+"\x00"+strings.Join(e.ColumnLineage[j].FromColumns, ",")
		})
		d.lineage = append(d.lineage, *e)
	}
}

// link records an edge once; column lineage for the same pair is merged into it.
func (d *discovery) link(source, target, edgeType string, columns []pluginsdk.ColumnEdge) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + ">" + target + ">" + edgeType
	e, ok := d.edges[key]
	if !ok {
		e = &pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType}
		d.edges[key] = e
		d.edgeOrder = append(d.edgeOrder, key)
	}
	for _, c := range columns {
		if !slices.ContainsFunc(e.ColumnLineage, func(x pluginsdk.ColumnEdge) bool {
			return x.ToColumn == c.ToColumn && slices.Equal(x.FromColumns, c.FromColumns)
		}) {
			e.ColumnLineage = append(e.ColumnLineage, c)
		}
	}
}

func (d *discovery) siteURL(kind, id string) string {
	if id == "" {
		return ""
	}
	base := d.config.ServerURL + "/#/"
	if d.config.Site != "" {
		base += "site/" + d.config.Site + "/"
	}
	return base + kind + "/" + id
}

// uniqueMRN returns the MRN for path, adding the Metadata API id to the last level when another asset of this run already has it, so two objects never merge into one asset.
func (d *discovery) uniqueMRN(assetType string, path []string, id string) string {
	m := d.config.AssetMRN(assetType, provider, path...)
	if d.takenMRNs[m] {
		path = slices.Clone(path)
		path[len(path)-1] += " (" + id + ")"
		m = d.config.AssetMRN(assetType, provider, path...)
	}
	d.takenMRNs[m] = true
	return m
}

func (d *discovery) newAsset(assetType, name, mrnValue, description string, metadata map[string]any, tableauTags []string, link string) pluginsdk.Asset {
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Schema:    map[string]string{},
		Tags:      append(pluginsdk.InterpolateTags(d.config.Tags, metadata), tableauTags...),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if desc := strings.TrimSpace(description); desc != "" {
		asset.Description = &desc
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Open in Tableau", URL: link}}
	}
	return asset
}

func tagNames(tags []gqlTag) []string {
	var names []string
	for _, t := range tags {
		if t.Name != "" && !slices.Contains(names, t.Name) {
			names = append(names, t.Name)
		}
	}
	sort.Strings(names)
	return names
}

func putIf(metadata map[string]any, key string, value any) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return
		}
	case []string:
		if len(v) == 0 {
			return
		}
	case nil:
		return
	}
	metadata[key] = value
}

func putOwner(metadata map[string]any, owner *gqlUser) {
	if owner == nil {
		return
	}
	putIf(metadata, "owner", owner.Username)
	putIf(metadata, "owner_name", owner.Name)
}

func (d *discovery) addPublished(ds gqlPublishedDatasource) {
	projectID := d.datasourceProj[ds.LUID]
	project := d.projectPath(projectID, ds.ProjectName)
	path := append(slices.Clone(project), ds.Name)
	m := d.uniqueMRN(typeDataSource, path, ds.ID)
	d.mrnsByID[ds.ID] = []string{m}

	metadata := map[string]any{
		"kind":         "published",
		"luid":         ds.LUID,
		"project":      project[len(project)-1],
		"project_path": strings.Join(project, "/"),
		"has_extracts": ds.HasExtracts,
		"certified":    ds.IsCertified,
	}
	putOwner(metadata, ds.Owner)
	link := d.siteURL("datasources", ds.VizportalURLID)
	putIf(metadata, "url", link)
	putIf(metadata, "created_at", ds.CreatedAt)
	putIf(metadata, "updated_at", ds.UpdatedAt)
	tags := tagNames(ds.Tags)
	putIf(metadata, "tableau_tags", tags)
	putIf(metadata, "extract_refresh_schedules", d.schedules[ds.LUID])

	asset := d.newAsset(typeDataSource, ds.Name, m, ds.Description, metadata, tags, link)
	d.finishDataSource(&asset, ds.Fields, ds.UpstreamTables)
	d.assets = append(d.assets, asset)
}

// finishDataSource sets a data source's columns, upstream table metadata and custom SQL, and records the edges from the tables it reads.
func (d *discovery) finishDataSource(asset *pluginsdk.Asset, fields []gqlField, upstream []gqlTable) {
	target := *asset.MRN

	cols := fieldColumns(fields)
	if len(cols) > 0 {
		// The columns are plain strings and numbers, so encoding cannot fail.
		_ = pluginsdk.SetColumns(asset, cols)
	}

	tables := map[string]gqlTable{}
	var order []string
	add := func(t gqlTable) {
		if _, ok := tables[t.ID]; !ok {
			tables[t.ID] = t
			order = append(order, t.ID)
		}
	}
	for _, t := range upstream {
		add(t)
	}

	columnEdges := map[string][]pluginsdk.ColumnEdge{}
	customSQL := map[string]string{}
	for _, f := range fields {
		if f.TypeName != "ColumnField" || f.Name == "" {
			continue
		}
		for _, col := range f.Columns {
			if col.Table == nil || col.Name == "" {
				continue
			}
			switch col.Table.TypeName {
			case "DatabaseTable":
				columnEdges[col.Table.ID] = append(columnEdges[col.Table.ID], pluginsdk.ColumnEdge{FromColumns: []string{col.Name}, ToColumn: f.Name})
			case "CustomSQLTable":
				if q := strings.TrimSpace(col.Table.Query); q != "" {
					customSQL[col.Table.ID] = q
				}
				for _, t := range col.Table.Tables {
					add(t)
				}
			}
		}
	}

	var names, connTypes []string
	for _, id := range order {
		t := tables[id]
		name := firstOf(t.FullName, t.Name)
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
		ct := t.ConnectionType
		if ct == "" && t.Database != nil {
			ct = t.Database.ConnectionType
		}
		if ct != "" && !slices.Contains(connTypes, ct) {
			connTypes = append(connTypes, ct)
		}
		if !d.config.DiscoverLineage {
			continue
		}
		var cols []pluginsdk.ColumnEdge
		if d.config.ColumnLineage {
			cols = columnEdges[id]
		}
		d.link(tableMRN(t), target, "FEEDS", cols)
	}
	sort.Strings(names)
	sort.Strings(connTypes)
	putIf(asset.Metadata, "upstream_tables", names)
	putIf(asset.Metadata, "connection_types", connTypes)

	if len(customSQL) > 0 {
		ids := make([]string, 0, len(customSQL))
		for id := range customSQL {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return customSQL[ids[i]] < customSQL[ids[j]] })
		queries := make([]string, 0, len(ids))
		for _, id := range ids {
			queries = append(queries, customSQL[id])
		}
		sql := strings.Join(queries, ";\n\n")
		language := "SQL"
		asset.Query = &sql
		asset.QueryLanguage = &language
	}
}

// column is a data source field in the shape Marmot renders, with its role and a calculated field's formula.
type column struct {
	pluginsdk.Column
	Role       string `json:"role,omitempty"`
	Expression string `json:"expression,omitempty"`
}

// fieldColumns lists a data source's column and calculated fields, sorted by name. Other field kinds, such as groups, bins and sets, are derived from these and left out.
func fieldColumns(fields []gqlField) []column {
	var cols []column
	seen := map[string]bool{}
	for _, f := range fields {
		if (f.TypeName != "ColumnField" && f.TypeName != "CalculatedField") || f.Name == "" || seen[f.Name] {
			continue
		}
		seen[f.Name] = true
		cols = append(cols, column{
			Column: pluginsdk.Column{
				Name:     f.Name,
				DataType: strings.ToLower(f.DataType),
				// Tableau does not say whether a field may be null.
				Nullable:    true,
				Description: strings.TrimSpace(f.Description),
			},
			Role:       strings.ToLower(f.Role),
			Expression: strings.TrimSpace(f.Formula),
		})
	}
	sort.Slice(cols, func(i, j int) bool { return cols[i].Name < cols[j].Name })
	return cols
}

func (d *discovery) addWorkbook(wb gqlWorkbook) {
	project := d.projectPath(wb.ProjectLUID, wb.ProjectName)
	wbPath := append(slices.Clone(project), wb.Name)
	wbMRN := d.uniqueMRN(typeWorkbook, wbPath, wb.ID)
	projectName := project[len(project)-1]

	metadata := map[string]any{
		"luid":            wb.LUID,
		"project":         projectName,
		"project_path":    strings.Join(project, "/"),
		"sheet_count":     len(wb.Sheets),
		"dashboard_count": len(wb.Dashboards),
	}
	putOwner(metadata, wb.Owner)
	link := d.siteURL("workbooks", wb.VizportalURLID)
	putIf(metadata, "url", link)
	putIf(metadata, "created_at", wb.CreatedAt)
	putIf(metadata, "updated_at", wb.UpdatedAt)
	tags := tagNames(wb.Tags)
	putIf(metadata, "tableau_tags", tags)
	putIf(metadata, "extract_refresh_schedules", d.schedules[wb.LUID])
	d.assets = append(d.assets, d.newAsset(typeWorkbook, wb.Name, wbMRN, wb.Description, metadata, tags, link))

	// Embedded data sources. One that only connects to a published data source is the workbook's handle on it, not a source of its own: it is not catalogued, and what reads it is linked to the published data source.
	var embedded []string
	for _, ds := range wb.EmbeddedDatasources {
		if len(ds.UpstreamDatasources) > 0 {
			for _, up := range ds.UpstreamDatasources {
				d.mrnsByID[ds.ID] = append(d.mrnsByID[ds.ID], d.mrnsByID[up.ID]...)
			}
			continue
		}
		path := append(slices.Clone(wbPath), ds.Name)
		m := d.uniqueMRN(typeDataSource, path, ds.ID)
		d.mrnsByID[ds.ID] = []string{m}
		embedded = append(embedded, m)

		md := map[string]any{
			"kind":         "embedded",
			"project":      projectName,
			"project_path": strings.Join(project, "/"),
			"workbook":     wb.Name,
			"has_extracts": ds.HasExtracts,
		}
		putIf(md, "created_at", ds.CreatedAt)
		putIf(md, "updated_at", ds.UpdatedAt)
		asset := d.newAsset(typeDataSource, ds.Name, m, "", md, nil, "")
		d.finishDataSource(&asset, ds.Fields, ds.UpstreamTables)
		d.assets = append(d.assets, asset)
	}

	sheetMRNs := map[string]string{}
	for _, sh := range wb.Sheets {
		m := d.uniqueMRN(typeSheet, append(slices.Clone(wbPath), sh.Name), sh.ID)
		sheetMRNs[sh.ID] = m
		md := map[string]any{
			"luid":     sh.LUID,
			"workbook": wb.Name,
			"project":  projectName,
		}
		putIf(md, "path", sh.Path)
		viewLink := d.siteURL("views", sh.Path)
		putIf(md, "url", viewLink)
		putIf(md, "created_at", sh.CreatedAt)
		putIf(md, "updated_at", sh.UpdatedAt)
		d.assets = append(d.assets, d.newAsset(typeSheet, sh.Name, m, "", md, nil, viewLink))
	}

	dashboardMRNs := make([]string, 0, len(wb.Dashboards))
	for _, db := range wb.Dashboards {
		m := d.uniqueMRN(typeDashboard, append(slices.Clone(wbPath), db.Name), db.ID)
		dashboardMRNs = append(dashboardMRNs, m)
		md := map[string]any{
			"luid":        db.LUID,
			"workbook":    wb.Name,
			"project":     projectName,
			"sheet_count": len(db.Sheets),
		}
		putIf(md, "path", db.Path)
		viewLink := d.siteURL("views", db.Path)
		putIf(md, "url", viewLink)
		putIf(md, "created_at", db.CreatedAt)
		putIf(md, "updated_at", db.UpdatedAt)
		d.assets = append(d.assets, d.newAsset(typeDashboard, db.Name, m, "", md, nil, viewLink))
	}

	if !d.config.DiscoverLineage {
		return
	}
	for _, up := range wb.UpstreamDatasources {
		for _, source := range d.mrnsByID[up.ID] {
			d.link(source, wbMRN, "FEEDS", nil)
		}
	}
	for _, m := range embedded {
		d.link(m, wbMRN, "FEEDS", nil)
	}
	for _, sh := range wb.Sheets {
		d.link(wbMRN, sheetMRNs[sh.ID], "CONTAINS", nil)
		for _, ref := range append(slices.Clone(sh.UpstreamDatasources), sh.ParentEmbeddedDatasources...) {
			for _, source := range d.mrnsByID[ref.ID] {
				d.link(source, sheetMRNs[sh.ID], "FEEDS", nil)
			}
		}
	}
	for i, db := range wb.Dashboards {
		d.link(wbMRN, dashboardMRNs[i], "CONTAINS", nil)
		for _, ref := range db.Sheets {
			if m, ok := sheetMRNs[ref.ID]; ok {
				d.link(dashboardMRNs[i], m, "CONTAINS", nil)
			} else {
				log.Debug().Str("dashboard", db.Name).Str("sheet", ref.ID).Msg("Dashboard sheet is not a worksheet of the workbook")
			}
		}
	}
}
