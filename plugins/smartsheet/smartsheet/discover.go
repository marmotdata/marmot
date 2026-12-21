package smartsheet

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// maxOptions caps the options kept on a drop-down or symbol column.
	maxOptions = 50
	// maxColumns caps the columns kept as a sheet's schema; Smartsheet allows 400.
	maxColumns = 400
	// maxFolderDepth bounds how deep folders are followed.
	maxFolderDepth = 32
	// pageItems is how many items a token-paginated listing returns on one page.
	pageItems = "1000"
	// maxPages bounds one listing, so an answer that never ends cannot loop for ever.
	maxPages = 1000
)

// Column types and system column types the plugin treats specially, as the API names them.
const (
	colContact      = "CONTACT_LIST"
	colMultiContact = "MULTI_CONTACT_LIST"
	colPicklist     = "PICKLIST"
	colMultiPick    = "MULTI_PICKLIST"
	colCheckbox     = "CHECKBOX"
	colPredecessor  = "PREDECESSOR"
	sysCreatedBy    = "CREATED_BY"
	sysModifiedBy   = "MODIFIED_BY"
)

// The structs below decode only what discovery keeps. Owner emails, cell data, widget contents and every other field Smartsheet sends are dropped as the answer is decoded, so they never reach an asset.

type workspace struct {
	ID          id     `json:"id"`
	Name        string `json:"name"`
	AccessLevel string `json:"accessLevel"`
	Permalink   string `json:"permalink"`
}

// child is one entry of a workspace's or folder's children.
type child struct {
	ID           id        `json:"id"`
	Name         string    `json:"name"`
	Permalink    string    `json:"permalink"`
	CreatedAt    timestamp `json:"createdAt"`
	AccessLevel  string    `json:"accessLevel"`
	ResourceType string    `json:"resourceType"`
}

// place is where an item sits: its workspace and, when it is in one, its folder.
type place struct {
	ws     *workspace
	folder *item
}

// item is a folder, sheet, report or dashboard found under a workspace.
type item struct {
	child
	place
	columns    []column
	sources    []string
	scopeWS    []string
	refSheets  []string
	refReports []string
	widgets    int
}

type column struct {
	ID               id       `json:"id"`
	Index            int      `json:"index"`
	Title            string   `json:"title"`
	Type             string   `json:"type"`
	Primary          bool     `json:"primary"`
	SystemColumnType string   `json:"systemColumnType"`
	Formula          string   `json:"formula"`
	Options          []string `json:"options"`
	Hidden           bool     `json:"hidden"`
	Locked           bool     `json:"locked"`
	LockedForUser    bool     `json:"lockedForUser"`
	Description      string   `json:"description"`
}

// contact reports whether a column holds people: a contact column, or a created-by or modified-by system column.
func (c *column) contact() bool {
	return c.Type == colContact || c.Type == colMultiContact || c.SystemColumnType == sysCreatedBy || c.SystemColumnType == sysModifiedBy
}

func listWorkspaces(ctx context.Context, c *client) ([]workspace, error) {
	var all []workspace
	err := paginate(ctx, c, "/workspaces", url.Values{"maxItems": {pageItems}}, "listing Smartsheet workspaces", func(page []workspace) error {
		for _, w := range page {
			if !w.ID.valid() {
				return fmt.Errorf("smartsheet listed a workspace with ID %q, which is not a workspace ID", w.ID)
			}
		}
		all = append(all, page...)
		return nil
	})
	return all, err
}

// paginate reads every page of a token-paginated listing, handing each page's data to fn.
func paginate[T any](ctx context.Context, c *client, path string, query url.Values, what string, fn func([]T) error) error {
	q := url.Values{}
	for k, v := range query {
		q[k] = v
	}
	for range maxPages {
		var out struct {
			Data    []T    `json:"data"`
			LastKey string `json:"lastKey"`
		}
		if err := c.get(ctx, path, q, &out); err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if err := fn(out.Data); err != nil {
			return err
		}
		if out.LastKey == "" || out.LastKey == q.Get("lastKey") {
			return nil
		}
		q.Set("lastKey", out.LastKey)
	}
	return fmt.Errorf("%s: more than %d pages", what, maxPages)
}

// childTypes are the kinds of child a listing asks for.
func childTypes(config *Config) string {
	types := []string{"folders", "sheets"}
	if config.IncludeReports {
		types = append(types, "reports")
	}
	if config.IncludeDashboards {
		types = append(types, "sights")
	}
	return strings.Join(types, ",")
}

func listChildren(ctx context.Context, c *client, config *Config, path, what string) ([]child, error) {
	var all []child
	q := url.Values{"childrenResourceTypes": {childTypes(config)}, "maxItems": {pageItems}}
	err := paginate(ctx, c, path+"/children", q, "listing the children of Smartsheet "+what, func(page []child) error {
		for _, ch := range page {
			if !ch.ID.valid() {
				return fmt.Errorf("smartsheet listed a child of %s with ID %q, which is not an ID", what, ch.ID)
			}
		}
		all = append(all, page...)
		return nil
	})
	return all, err
}

func listColumns(ctx context.Context, c *client, sheetID string) ([]column, error) {
	var out struct {
		Data []column `json:"data"`
	}
	// level=2 makes multi-contact and multi-picklist columns show their real types instead of TEXT_NUMBER.
	if err := c.get(ctx, "/sheets/"+sheetID+"/columns", url.Values{"includeAll": {"true"}, "level": {"2"}}, &out); err != nil {
		return nil, fmt.Errorf("reading the columns of Smartsheet sheet %s: %w", sheetID, err)
	}
	return out.Data, nil
}

func crossSheetSources(ctx context.Context, c *client, sheetID string) ([]string, error) {
	var out struct {
		Data []struct {
			SourceSheetID id `json:"sourceSheetId"`
		} `json:"data"`
	}
	if err := c.get(ctx, "/sheets/"+sheetID+"/crosssheetreferences", url.Values{"includeAll": {"true"}}, &out); err != nil {
		return nil, fmt.Errorf("reading the cross-sheet references of Smartsheet sheet %s: %w", sheetID, err)
	}
	var ids []string
	for _, r := range out.Data {
		if s := string(r.SourceSheetID); r.SourceSheetID.valid() && s != sheetID && !slices.Contains(ids, s) {
			ids = append(ids, s)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// reportScope reads the sheets and workspaces a report reads rows from. It never loads the report, which would read its rows.
func reportScope(ctx context.Context, c *client, reportID string) (sheets, workspaces []string, err error) {
	type scope struct {
		AssetType string `json:"assetType"`
		AssetID   id     `json:"assetId"`
	}
	err = paginate(ctx, c, "/reports/"+reportID+"/scope", nil, "reading the scope of Smartsheet report "+reportID, func(page []scope) error {
		for _, s := range page {
			if !s.AssetID.valid() {
				continue
			}
			switch s.AssetType {
			case "sheet":
				if !slices.Contains(sheets, string(s.AssetID)) {
					sheets = append(sheets, string(s.AssetID))
				}
			case "workspace":
				if !slices.Contains(workspaces, string(s.AssetID)) {
					workspaces = append(workspaces, string(s.AssetID))
				}
			}
		}
		return nil
	})
	slices.Sort(sheets)
	slices.Sort(workspaces)
	return sheets, workspaces, err
}

type widgetLink struct {
	SheetID  id `json:"sheetId"`
	ReportID id `json:"reportId"`
}

// dashboardRefs reads the sheets and reports a dashboard's widgets show or link to. Only IDs are decoded: cell values, chart series and rich text in the widgets are dropped.
func dashboardRefs(ctx context.Context, c *client, sightID string) (sheets, reports []string, widgets int, err error) {
	var out struct {
		Widgets []struct {
			Contents struct {
				SheetID      id          `json:"sheetId"`
				ReportID     id          `json:"reportId"`
				Hyperlink    *widgetLink `json:"hyperlink"`
				ShortcutData []struct {
					Hyperlink *widgetLink `json:"hyperlink"`
				} `json:"shortcutData"`
			} `json:"contents"`
		} `json:"widgets"`
	}
	if err := c.get(ctx, "/sights/"+sightID, nil, &out); err != nil {
		return nil, nil, 0, fmt.Errorf("reading Smartsheet dashboard %s: %w", sightID, err)
	}
	add := func(list *[]string, v id) {
		if v.valid() && !slices.Contains(*list, string(v)) {
			*list = append(*list, string(v))
		}
	}
	for _, w := range out.Widgets {
		add(&sheets, w.Contents.SheetID)
		add(&reports, w.Contents.ReportID)
		links := []*widgetLink{w.Contents.Hyperlink}
		for _, s := range w.Contents.ShortcutData {
			links = append(links, s.Hyperlink)
		}
		for _, l := range links {
			if l != nil {
				add(&sheets, l.SheetID)
				add(&reports, l.ReportID)
			}
		}
	}
	slices.Sort(sheets)
	slices.Sort(reports)
	return sheets, reports, len(out.Widgets), nil
}

// Discover catalogues every workspace in scope and what is in it. Any read that fails fails the run, so a denied read never wipes metadata or reads as a removal. No call it makes reads a row, a cell, an attachment or a discussion.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-smartsheet")
	if err != nil {
		return nil, err
	}
	workspaces, err := listWorkspaces(ctx, c)
	if err != nil {
		return nil, err
	}
	if len(config.Workspaces) > 0 {
		workspaces = slices.DeleteFunc(workspaces, func(w workspace) bool { return !slices.Contains(config.Workspaces, string(w.ID)) })
		for _, want := range config.Workspaces {
			if !slices.ContainsFunc(workspaces, func(w workspace) bool { return string(w.ID) == want }) {
				return nil, fmt.Errorf("workspace %s is not one the Smartsheet token can reach; share it with the token's user or remove it from workspaces", want)
			}
		}
	}

	var items []*item
	seenFolders := map[string]bool{}
	var walk func(p place, path, what string, depth int) error
	walk = func(p place, path, what string, depth int) error {
		if depth > maxFolderDepth {
			return fmt.Errorf("smartsheet %s is nested more than %d folders deep", what, maxFolderDepth)
		}
		children, err := listChildren(ctx, c, config, path, what)
		if err != nil {
			return err
		}
		for _, ch := range children {
			it := &item{child: ch, place: p}
			switch ch.ResourceType {
			case "folder":
				if seenFolders[string(ch.ID)] {
					continue
				}
				seenFolders[string(ch.ID)] = true
				items = append(items, it)
				if err := walk(place{ws: p.ws, folder: it}, "/folders/"+string(ch.ID), "folder "+string(ch.ID), depth+1); err != nil {
					return err
				}
			case "sheet", "report", "sight":
				items = append(items, it)
			}
		}
		return nil
	}
	for i := range workspaces {
		w := &workspaces[i]
		if err := walk(place{ws: w}, "/workspaces/"+string(w.ID), "workspace "+string(w.ID), 0); err != nil {
			return nil, err
		}
	}

	for _, it := range items {
		sid := string(it.ID)
		switch it.ResourceType {
		case "sheet":
			if it.columns, err = listColumns(ctx, c, sid); err != nil {
				return nil, err
			}
			if it.sources, err = crossSheetSources(ctx, c, sid); err != nil {
				return nil, err
			}
		case "report":
			if !config.IncludeReports {
				continue
			}
			if it.sources, it.scopeWS, err = reportScope(ctx, c, sid); err != nil {
				return nil, err
			}
		case "sight":
			if !config.IncludeDashboards {
				continue
			}
			if it.refSheets, it.refReports, it.widgets, err = dashboardRefs(ctx, c, sid); err != nil {
				return nil, err
			}
		}
	}

	b := newBuilder(config, workspaces, items)
	if err := b.build(); err != nil {
		return nil, err
	}
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Smartsheet discovery completed")
	return b.result, nil
}

// builder turns what was read into assets and edges.
type builder struct {
	config     *Config
	workspaces []workspace
	items      []*item
	// known holds the MRN of every asset this run catalogues, so edges are drawn only between them.
	known  map[string]bool
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	edges  map[string]bool
}

func newBuilder(config *Config, workspaces []workspace, items []*item) *builder {
	b := &builder{
		config: config, workspaces: workspaces, items: items, known: map[string]bool{},
		result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}, edges: map[string]bool{},
	}
	for _, w := range workspaces {
		b.known[b.mrn(workspaceType, string(w.ID))] = true
	}
	for _, it := range items {
		if t := assetTypeOf(it.ResourceType); t != "" && b.included(it) {
			b.known[b.mrn(t, string(it.ID))] = true
		}
	}
	return b
}

func (b *builder) included(it *item) bool {
	switch it.ResourceType {
	case "report":
		return b.config.IncludeReports
	case "sight":
		return b.config.IncludeDashboards
	}
	return true
}

func assetTypeOf(resourceType string) string {
	switch resourceType {
	case "folder":
		return folderType
	case "sheet":
		return sheetType
	case "report":
		return reportType
	case "sight":
		return dashboardType
	}
	return ""
}

func (b *builder) mrn(assetType, objectID string) string {
	return b.config.AssetMRN(assetType, provider, objectID)
}

func (b *builder) build() error {
	for i := range b.workspaces {
		w := &b.workspaces[i]
		wid := string(w.ID)
		md := map[string]any{"workspace_id": wid}
		setIf(md, "access_level", capText(oneLine(w.AccessLevel), 32))
		link := safeLink(w.Permalink)
		setIf(md, "url", link)
		b.add(workspaceType, named(w.Name, wid), b.mrn(workspaceType, wid), link, md)
	}
	for _, it := range b.items {
		if !b.included(it) {
			continue
		}
		if err := b.item(it); err != nil {
			return err
		}
	}
	return nil
}

func (b *builder) item(it *item) error {
	oid := string(it.ID)
	assetType := assetTypeOf(it.ResourceType)
	mrn := b.mrn(assetType, oid)
	link := safeLink(it.Permalink)
	md := map[string]any{}
	switch it.ResourceType {
	case "folder":
		md["folder_id"] = oid
		if it.folder != nil {
			md["parent_folder_id"] = string(it.folder.ID)
		}
	case "sheet":
		md["sheet_id"] = oid
	case "report":
		md["report_id"] = oid
	case "sight":
		md["dashboard_id"] = oid
	}
	md["workspace_id"] = string(it.ws.ID)
	setIf(md, "workspace", oneLine(it.ws.Name))
	if it.ResourceType != "folder" {
		if it.folder != nil {
			md["folder_id"] = string(it.folder.ID)
			setIf(md, "folder", oneLine(it.folder.Name))
		}
		setIf(md, "access_level", capText(oneLine(it.AccessLevel), 32))
		setIf(md, "created_at", it.CreatedAt.rfc3339())
	}
	setIf(md, "url", link)

	var cols []sheetColumn
	switch it.ResourceType {
	case "sheet":
		var truncated bool
		cols, truncated = columns(it.columns)
		md["column_count"] = len(it.columns)
		if truncated {
			md["columns_truncated"] = true
		}
		if len(it.sources) > 0 {
			md["source_sheets"] = it.sources
		}
	case "report":
		if len(it.sources) > 0 {
			md["source_sheets"] = it.sources
		}
		if len(it.scopeWS) > 0 {
			md["source_workspaces"] = it.scopeWS
		}
	case "sight":
		md["widget_count"] = it.widgets
		if len(it.refSheets) > 0 {
			md["referenced_sheets"] = it.refSheets
		}
		if len(it.refReports) > 0 {
			md["referenced_reports"] = it.refReports
		}
	}

	if !b.add(assetType, named(it.Name, oid), mrn, link, md) {
		return nil
	}
	if len(cols) > 0 {
		if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], cols); err != nil {
			return fmt.Errorf("attaching the columns of Smartsheet sheet %s: %w", oid, err)
		}
	}
	if it.folder != nil {
		b.edge(b.mrn(folderType, string(it.folder.ID)), mrn, containsEdge)
	} else {
		b.edge(b.mrn(workspaceType, string(it.ws.ID)), mrn, containsEdge)
	}
	switch it.ResourceType {
	case "sheet", "report":
		// Lineage runs from the sheet read to the sheet or report reading it.
		for _, src := range it.sources {
			b.edge(b.mrn(sheetType, src), mrn, dependsOnEdge)
		}
	case "sight":
		for _, ref := range it.refSheets {
			b.edge(mrn, b.mrn(sheetType, ref), referencesEdge)
		}
		for _, ref := range it.refReports {
			b.edge(mrn, b.mrn(reportType, ref), referencesEdge)
		}
	}
	return nil
}

// sheetColumn is a sheet column as a schema column: the canonical column plus what Smartsheet says about it. A formula's text is never kept, since it can hold names, addresses and other cell data; only whether there is one.
type sheetColumn struct {
	pluginsdk.Column
	ColumnID         string   `json:"column_id"`
	Primary          bool     `json:"primary,omitempty"`
	SystemColumnType string   `json:"system_column_type,omitempty"`
	HasFormula       bool     `json:"has_formula,omitempty"`
	Options          []string `json:"options,omitempty"`
	OptionsTruncated bool     `json:"options_truncated,omitempty"`
	Hidden           bool     `json:"hidden,omitempty"`
	Locked           bool     `json:"locked,omitempty"`
}

// columns turns a sheet's columns into schema columns, in sheet order.
func columns(in []column) ([]sheetColumn, bool) {
	ordered := slices.Clone(in)
	slices.SortStableFunc(ordered, func(a, b column) int { return a.Index - b.Index })
	names := map[string]int{}
	for _, c := range ordered {
		if n := oneLine(c.Title); n != "" {
			names[n]++
		}
	}
	var out []sheetColumn
	truncated := false
	for i := range ordered {
		c := &ordered[i]
		name := capText(oneLine(c.Title), 255)
		if name == "" || !c.ID.valid() {
			continue
		}
		if len(out) == maxColumns {
			truncated = true
			break
		}
		// Two columns with the same title keep their IDs, so schema column names stay unique.
		if names[oneLine(c.Title)] > 1 {
			name += " (" + string(c.ID) + ")"
		}
		col := sheetColumn{
			Column: pluginsdk.Column{
				Name: name, DataType: capText(oneLine(c.Type), 64), Nullable: !c.Primary,
				Description: capText(oneLine(c.Description), 512), PII: c.contact(),
			},
			ColumnID:         string(c.ID),
			Primary:          c.Primary,
			SystemColumnType: capText(oneLine(c.SystemColumnType), 64),
			HasFormula:       strings.TrimSpace(c.Formula) != "",
			Hidden:           c.Hidden,
			Locked:           c.Locked,
		}
		if c.Type == colPicklist || c.Type == colMultiPick {
			for _, o := range c.Options {
				t := capText(oneLine(o), 255)
				if t == "" || slices.Contains(col.Options, t) {
					continue
				}
				if len(col.Options) == maxOptions {
					col.OptionsTruncated = true
					break
				}
				col.Options = append(col.Options, t)
			}
		}
		out = append(out, col)
	}
	return out, truncated
}

// safeLink keeps a Smartsheet permalink only when it is an https URL on a Smartsheet host.
func safeLink(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Scheme != "https" || u.User != nil {
		return ""
	}
	h := strings.ToLower(u.Hostname())
	for _, domain := range []string{"smartsheet.com", "smartsheet.eu", "smartsheet.au"} {
		if h == domain || strings.HasSuffix(h, "."+domain) {
			return u.String()
		}
	}
	return ""
}

func setIf(md map[string]any, key, value string) {
	if value != "" {
		md[key] = value
	}
}

func named(name, objectID string) string {
	if n := capText(oneLine(name), 255); n != "" {
		return n
	}
	return objectID
}

func (b *builder) add(assetType, name, mrn, link string, metadata map[string]any) bool {
	if b.seen[mrn] {
		return false
	}
	b.seen[mrn] = true
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Smartsheet", Icon: "smartsheet", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

// edge adds a lineage edge once, and only when both ends are catalogued by this run.
func (b *builder) edge(source, target, edgeType string) {
	if source == target || !b.known[source] || !b.known[target] {
		return
	}
	key := source + "\x00" + target + "\x00" + edgeType
	if b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}
