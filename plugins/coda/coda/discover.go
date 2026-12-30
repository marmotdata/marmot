package coda

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// maxDocBytes caps the text kept for one page.
	maxDocBytes = 128 << 10
	// maxOptions caps the select options kept on a column.
	maxOptions = 50
	// maxDescriptionBytes caps a page subtitle kept as its description.
	maxDescriptionBytes = 512
	// exportPoll is the first wait between polls of a page export; it doubles up to maxExportPoll.
	exportPoll    = time.Second
	maxExportPoll = 8 * time.Second
	// exportTimeout bounds the wait for one page export.
	exportTimeout = 2 * time.Minute
)

// Column format types, as Coda names them.
const (
	formatPerson = "person"
	formatEmail  = "email"
	formatLookup = "lookup"
	formatSelect = "select"
)

// The types below decode only what the plugin keeps. A doc's owner email beyond its domain, a page's authors and editors, formulas and every row value are never decoded.

type reference struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	BrowserLink string `json:"browserLink"`
}

type doc struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	BrowserLink string `json:"browserLink"`
	OwnerName   string `json:"ownerName"`
	// OwnerDomain is compared with the domains a doc is shared with, and never kept.
	OwnerDomain emailDomain `json:"owner"`
	CreatedAt   string      `json:"createdAt"`
	UpdatedAt   string      `json:"updatedAt"`
	Workspace   *reference  `json:"workspace"`
	Folder      *reference  `json:"folder"`
	WorkspaceID string      `json:"workspaceId"`
	FolderID    string      `json:"folderId"`
	DocSize     *struct {
		OverAPISizeLimit bool `json:"overApiSizeLimit"`
	} `json:"docSize"`
}

type page struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	Subtitle    string     `json:"subtitle"`
	BrowserLink string     `json:"browserLink"`
	ContentType string     `json:"contentType"`
	IsHidden    bool       `json:"isHidden"`
	Parent      *reference `json:"parent"`
	CreatedAt   string     `json:"createdAt"`
	UpdatedAt   string     `json:"updatedAt"`
}

type tableRef struct {
	ID          string     `json:"id"`
	Name        string     `json:"name"`
	TableType   string     `json:"tableType"`
	BrowserLink string     `json:"browserLink"`
	Href        string     `json:"href"`
	Parent      *reference `json:"parent"`
}

type table struct {
	tableRef
	ParentTable   *tableRef `json:"parentTable"`
	DisplayColumn *struct {
		ID string `json:"id"`
	} `json:"displayColumn"`
	RowCount  *int64 `json:"rowCount"`
	Layout    string `json:"layout"`
	Filter    any    `json:"filter"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

type column struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Display    bool   `json:"display"`
	Calculated bool   `json:"calculated"`
	Format     struct {
		Type    string    `json:"type"`
		IsArray bool      `json:"isArray"`
		Table   *tableRef `json:"table"`
		Options []struct {
			Name string `json:"name"`
		} `json:"options"`
	} `json:"format"`
}

// docTables is what discovery read of one doc's tables.
type docTables struct {
	tables  []table
	columns map[string][]column
}

func docPath(docID string) string { return "/docs/" + pathID(docID) }

func readDoc(ctx context.Context, c *client, id string) (*doc, error) {
	var d doc
	if err := c.get(ctx, docPath(id), nil, &d); err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("doc %s is not one the Coda token can reach; share it with the token's user or remove it from docs", id)
		}
		return nil, fmt.Errorf("reading Coda doc %s: %w", id, err)
	}
	return &d, nil
}

func listDocs(ctx context.Context, c *client, config *Config) ([]doc, error) {
	if len(config.Docs) > 0 {
		var out []doc
		for _, id := range config.Docs {
			d, err := readDoc(ctx, c, id)
			if err != nil {
				return nil, err
			}
			if len(config.Workspaces) > 0 && !slices.Contains(config.Workspaces, d.workspaceID()) {
				continue
			}
			out = append(out, *d)
		}
		return out, nil
	}
	scopes := []url.Values{{}}
	if len(config.Workspaces) > 0 {
		scopes = nil
		for _, w := range config.Workspaces {
			scopes = append(scopes, url.Values{"workspaceId": {w}})
		}
	}
	var out []doc
	seen := map[string]bool{}
	for _, q := range scopes {
		err := list(ctx, c, "/docs", q, func(items []doc) error {
			for _, d := range items {
				if !seen[d.ID] {
					seen[d.ID] = true
					out = append(out, d)
				}
			}
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("listing Coda docs: %w", err)
		}
	}
	return out, nil
}

func (d *doc) workspaceID() string {
	if d.Workspace != nil && d.Workspace.ID != "" {
		return d.Workspace.ID
	}
	return d.WorkspaceID
}

func (d *doc) folderID() string {
	if d.Folder != nil && d.Folder.ID != "" {
		return d.Folder.ID
	}
	return d.FolderID
}

func readPages(ctx context.Context, c *client, docID string) ([]page, error) {
	var out []page
	err := list(ctx, c, docPath(docID)+"/pages", nil, func(items []page) error {
		out = append(out, items...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing the pages of Coda doc %s: %w", docID, err)
	}
	return out, nil
}

func readTable(ctx context.Context, c *client, docID, tableID string) (*table, error) {
	var t table
	if err := c.get(ctx, docPath(docID)+"/tables/"+pathID(tableID), nil, &t); err != nil {
		return nil, fmt.Errorf("reading Coda table %s of doc %s: %w", tableID, docID, err)
	}
	return &t, nil
}

func readColumns(ctx context.Context, c *client, docID, tableID string) ([]column, error) {
	var out []column
	err := list(ctx, c, docPath(docID)+"/tables/"+pathID(tableID)+"/columns", nil, func(items []column) error {
		out = append(out, items...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing the columns of Coda table %s of doc %s: %w", tableID, docID, err)
	}
	return out, nil
}

// readTables reads every table and view of a doc, with the columns of each base table. Views share their table's columns, so theirs are not read.
func readTables(ctx context.Context, c *client, docID string, includeViews bool) (*docTables, error) {
	var refs []tableRef
	err := list(ctx, c, docPath(docID)+"/tables", nil, func(items []tableRef) error {
		refs = append(refs, items...)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing the tables of Coda doc %s: %w", docID, err)
	}
	dt := &docTables{columns: map[string][]column{}}
	for _, r := range refs {
		if !idPattern.MatchString(r.ID) {
			return nil, fmt.Errorf("Coda listed a table with ID %q in doc %s, which is not a Coda ID", r.ID, docID)
		}
		if r.TableType == "view" && !includeViews {
			continue
		}
		t, err := readTable(ctx, c, docID, r.ID)
		if err != nil {
			return nil, err
		}
		if t.TableType == "" {
			t.TableType = r.TableType
		}
		dt.tables = append(dt.tables, *t)
		if t.TableType != "view" {
			cols, err := readColumns(ctx, c, docID, r.ID)
			if err != nil {
				return nil, err
			}
			dt.columns[r.ID] = cols
		}
	}
	return dt, nil
}

// exportPage exports one page as Markdown: Coda starts the export, the plugin polls it until it is done, then downloads the result, keeping at most maxDocBytes.
func exportPage(ctx context.Context, c *client, docID, pageID string) (string, error) {
	base := docPath(docID) + "/pages/" + pathID(pageID) + "/export"
	var started struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := c.write(ctx, http.MethodPost, base, nil, map[string]string{"outputFormat": "markdown"}, &started); err != nil {
		if s := statusOf(err); s == http.StatusForbidden {
			return "", fmt.Errorf("exporting Coda page %s of doc %s: %w; a token limited to reading may not start exports, so give it write access to the doc or turn off include_content", pageID, docID, err)
		}
		return "", fmt.Errorf("exporting Coda page %s of doc %s: %w", pageID, docID, err)
	}
	if !idPattern.MatchString(started.ID) {
		return "", fmt.Errorf("exporting Coda page %s of doc %s: Coda returned no export ID", pageID, docID)
	}
	wait := exportPoll
	deadline := c.now().Add(exportTimeout)
	for {
		var st struct {
			Status       string `json:"status"`
			DownloadLink string `json:"downloadLink"`
			Error        string `json:"error"`
		}
		if err := c.get(ctx, base+"/"+pathID(started.ID), nil, &st); err != nil {
			return "", fmt.Errorf("checking the export of Coda page %s of doc %s: %w", pageID, docID, err)
		}
		switch st.Status {
		case "complete":
			if st.DownloadLink == "" {
				return "", fmt.Errorf("the export of Coda page %s of doc %s finished without a download link", pageID, docID)
			}
			raw, cut, err := c.download(ctx, st.DownloadLink, maxDocBytes)
			if err != nil {
				return "", fmt.Errorf("downloading the export of Coda page %s of doc %s: %w", pageID, docID, err)
			}
			text := string(raw)
			if cut {
				text = capText(text, maxDocBytes)
			}
			return text, nil
		case "failed":
			return "", fmt.Errorf("Coda could not export page %s of doc %s: %s", pageID, docID, capText(oneLine(st.Error), maxErrorMessage))
		}
		if c.now().After(deadline) {
			return "", fmt.Errorf("the export of Coda page %s of doc %s did not finish within %s", pageID, docID, exportTimeout)
		}
		if err := c.sleep(ctx, wait); err != nil {
			return "", err
		}
		wait = min(wait*2, maxExportPoll)
	}
}

var (
	mailtoLink = regexp.MustCompile(`\[([^\]]*)\]\(mailto:[^)]*\)`)
	emailAddr  = regexp.MustCompile(`(?i)(mailto:)?[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}`)
)

// cleanText turns an exported page into the documentation kept: control characters dropped, mailto links reduced to their text and every email address removed, so a person mentioned in a page is kept by name at most.
func cleanText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = stripControl(s)
	s = mailtoLink.ReplaceAllString(s, "$1")
	s = emailAddr.ReplaceAllString(s, "[email removed]")
	return strings.TrimSpace(s) + "\n"
}

// Discover catalogues every doc in scope with its pages, tables and views. Any read that fails fails the run, so a denied read never wipes metadata or reads as a removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-coda")
	if err != nil {
		return nil, err
	}
	docs, err := listDocs(ctx, c, config)
	if err != nil {
		return nil, err
	}
	b := newBuilder(config)
	var left []doc
	if !config.IncludeLimited {
		if docs, left, b.untold, err = leaveOut(ctx, c, docs); err != nil {
			return nil, err
		}
	}
	type read struct {
		doc    doc
		pages  []page
		texts  map[string]string
		tables *docTables
	}
	var reads []read
	for _, d := range docs {
		if !idPattern.MatchString(d.ID) {
			return nil, fmt.Errorf("Coda listed a doc with ID %q, which is not a Coda ID", d.ID)
		}
		pages, err := readPages(ctx, c, d.ID)
		if err != nil {
			return nil, err
		}
		texts := map[string]string{}
		if config.IncludeContent {
			for _, p := range pages {
				if p.ContentType != "canvas" || !idPattern.MatchString(p.ID) {
					continue
				}
				text, err := exportPage(ctx, c, d.ID, p.ID)
				if err != nil {
					return nil, err
				}
				texts[p.ID] = text
			}
		}
		tables, err := readTables(ctx, c, d.ID, config.IncludeViews)
		if err != nil {
			return nil, err
		}
		reads = append(reads, read{doc: d, pages: pages, texts: texts, tables: tables})
		for _, t := range tables.tables {
			b.known[tableKey(d.ID, t.ID)] = t.TableType
		}
	}
	for _, r := range reads {
		if err := b.doc(r.doc, r.pages, r.texts, r.tables); err != nil {
			return nil, err
		}
	}
	if len(left) > 0 {
		log.Info().Int("items", len(left)).Msg("Left out docs that only some people may see, with all that is in them")
	}
	if len(b.untold) > 0 {
		log.Warn().Int("docs", len(b.untold)).Msg("Coda does not tell this token whom some docs are shared with, so search and assistants leave the texts of their pages closed. The metadata of each page says what opens it")
	}
	b.letGo(ctx, left)
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Int("documentation", len(b.result.Documentation)).
		Msg("Coda discovery completed")
	return b.result, nil
}

func tableKey(docID, tableID string) string { return docID + "/" + tableID }

// builder turns what was read into assets, edges and documentation.
type builder struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	edges  map[string]bool
	// known maps doc ID/table ID to the table type of every table and view this run catalogues, so lookups resolve across docs.
	known map[string]string
	// untold holds the IDs of the docs Coda does not tell the sharing of.
	untold map[string]bool
}

func newBuilder(config *Config) *builder {
	return &builder{
		config: config,
		result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}, Documentation: []pluginsdk.Documentation{}},
		seen:   map[string]bool{},
		edges:  map[string]bool{},
		known:  map[string]string{},
	}
}

func (b *builder) mrn(assetType string, parts ...string) string {
	return b.config.AssetMRN(assetType, provider, parts...)
}

// tableMRN names a table or a view by its type.
func (b *builder) tableMRN(docID, tableID, tableType string) string {
	if tableType == "view" {
		return b.mrn(viewType, docID, tableID)
	}
	return b.mrn(tableType, docID, tableID)
}

func nameOr(name, id string) string {
	if n := oneLine(name); n != "" {
		return n
	}
	return id
}

func (b *builder) doc(d doc, pages []page, texts map[string]string, dt *docTables) error {
	docName := nameOr(d.Name, d.ID)
	docMRN := b.mrn(docType, d.ID)

	// The workspace and folder come from the doc's own references: Coda has no call that lists workspaces.
	parent := ""
	wsID, wsName := d.workspaceID(), ""
	if d.Workspace != nil {
		wsName = oneLine(d.Workspace.Name)
	}
	if idPattern.MatchString(wsID) {
		parent = b.mrn(workspaceType, wsID)
		md := map[string]any{"workspace_id": wsID}
		link := ""
		if d.Workspace != nil {
			link = d.Workspace.BrowserLink
		}
		setIf(md, "url", link)
		b.add(workspaceType, nameOr(wsName, wsID), parent, "", link, md)
	}
	fID, fName := d.folderID(), ""
	if d.Folder != nil {
		fName = oneLine(d.Folder.Name)
	}
	if idPattern.MatchString(fID) {
		folderMRN := b.mrn(folderType, fID)
		md := map[string]any{"folder_id": fID}
		setIf(md, "workspace_id", wsID)
		setIf(md, "workspace", wsName)
		link := ""
		if d.Folder != nil {
			link = d.Folder.BrowserLink
		}
		setIf(md, "url", link)
		b.add(folderType, nameOr(fName, fID), folderMRN, "", link, md)
		b.edge(parent, folderMRN, containsEdge)
		parent = folderMRN
	}

	md := map[string]any{"doc_id": d.ID}
	setIf(md, "owner", oneLine(d.OwnerName))
	setIf(md, "workspace", wsName)
	setIf(md, "workspace_id", wsID)
	setIf(md, "folder", fName)
	setIf(md, "folder_id", fID)
	setIf(md, "url", d.BrowserLink)
	setIf(md, "created_at", timestamp(d.CreatedAt))
	setIf(md, "updated_at", timestamp(d.UpdatedAt))
	if d.DocSize != nil && d.DocSize.OverAPISizeLimit {
		md["over_api_size_limit"] = true
	}
	if !b.add(docType, docName, docMRN, "", d.BrowserLink, md) {
		return nil
	}
	b.edge(parent, docMRN, containsEdge)

	pageIDs := map[string]bool{}
	for _, p := range pages {
		pageIDs[p.ID] = true
	}
	for _, p := range pages {
		if !idPattern.MatchString(p.ID) {
			return fmt.Errorf("Coda listed a page with ID %q in doc %s, which is not a Coda ID", p.ID, d.ID)
		}
		pmrn := b.mrn(pageType, d.ID, p.ID)
		pmd := map[string]any{"page_id": p.ID, "doc_id": d.ID, "doc": docName, "hidden": p.IsHidden}
		setIf(pmd, "content_type", p.ContentType)
		setIf(pmd, "url", p.BrowserLink)
		setIf(pmd, "created_at", timestamp(p.CreatedAt))
		setIf(pmd, "updated_at", timestamp(p.UpdatedAt))
		from := docMRN
		if p.Parent != nil && p.Parent.ID != "" {
			pmd["parent_page_id"] = p.Parent.ID
			if pageIDs[p.Parent.ID] {
				from = b.mrn(pageType, d.ID, p.Parent.ID)
			}
		}
		if !b.add(pageType, nameOr(p.Name, p.ID), pmrn, capText(oneLine(p.Subtitle), maxDescriptionBytes), p.BrowserLink, pmd) {
			continue
		}
		b.edge(from, pmrn, containsEdge)
		if text, ok := texts[p.ID]; ok {
			if cleaned := cleanText(text); strings.TrimSpace(cleaned) != "" {
				b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{MRN: pmrn, Content: cleaned, Source: provider})
				if b.untold[d.ID] {
					pmd["text_closed_reason"] = closedReason
				} else {
					b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: pmrn, MetricName: openMark, Value: 1})
				}
			}
		}
	}

	for i := range dt.tables {
		t := &dt.tables[i]
		if t.TableType == "view" {
			b.view(d.ID, docName, t)
			continue
		}
		if err := b.table(d.ID, docName, docMRN, t, dt.columns[t.ID]); err != nil {
			return err
		}
	}
	return nil
}

func pageOf(t *table, md map[string]any) {
	if t.Parent != nil {
		setIf(md, "page", oneLine(t.Parent.Name))
		setIf(md, "page_id", t.Parent.ID)
	}
}

func (b *builder) table(docID, docName, docMRN string, t *table, cols []column) error {
	mrn := b.mrn(tableType, docID, t.ID)
	md := map[string]any{"table_id": t.ID, "doc_id": docID, "doc": docName}
	pageOf(t, md)
	setIf(md, "layout", t.Layout)
	setIf(md, "url", t.BrowserLink)
	setIf(md, "created_at", timestamp(t.CreatedAt))
	if t.DisplayColumn != nil {
		for _, c := range cols {
			if c.ID == t.DisplayColumn.ID {
				setIf(md, "display_column", oneLine(c.Name))
			}
		}
	}
	var linked []string
	var targets []string
	for _, c := range cols {
		if c.Format.Type != formatLookup || c.Format.Table == nil || !idPattern.MatchString(c.Format.Table.ID) {
			continue
		}
		refDoc := docOfHref(c.Format.Table.Href, docID)
		key := tableKey(refDoc, c.Format.Table.ID)
		if !slices.Contains(linked, key) {
			linked = append(linked, key)
		}
		if typ, ok := b.known[key]; ok && key != tableKey(docID, t.ID) {
			targets = append(targets, b.tableMRN(refDoc, c.Format.Table.ID, typ))
		}
	}
	if len(linked) > 0 {
		sort.Strings(linked)
		md["linked_tables"] = linked
	}
	if !b.add(tableType, nameOr(t.Name, t.ID), mrn, "", t.BrowserLink, md) {
		return nil
	}
	if out := columnsOf(cols, docID); len(out) > 0 {
		if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], out); err != nil {
			return fmt.Errorf("attaching the columns of Coda table %s: %w", t.ID, err)
		}
	}
	if t.RowCount != nil {
		b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: "row_count", Value: float64(*t.RowCount)})
	}
	b.edge(docMRN, mrn, containsEdge)
	for _, target := range targets {
		b.edge(mrn, target, referencesEdge)
	}
	return nil
}

func (b *builder) view(docID, docName string, t *table) {
	mrn := b.mrn(viewType, docID, t.ID)
	md := map[string]any{"view_id": t.ID, "doc_id": docID, "doc": docName, "filtered": t.Filter != nil}
	pageOf(t, md)
	setIf(md, "layout", t.Layout)
	setIf(md, "url", t.BrowserLink)
	parent := ""
	if t.ParentTable != nil && idPattern.MatchString(t.ParentTable.ID) {
		md["table_id"] = t.ParentTable.ID
		setIf(md, "table", oneLine(t.ParentTable.Name))
		if typ, ok := b.known[tableKey(docID, t.ParentTable.ID)]; ok && typ != "view" {
			parent = b.mrn(tableType, docID, t.ParentTable.ID)
		}
	}
	if b.add(viewType, nameOr(t.Name, t.ID), mrn, "", t.BrowserLink, md) {
		b.edge(b.mrn(docType, docID), mrn, containsEdge)
		b.edge(parent, mrn, dependsOnEdge)
	}
}

// hrefDoc reads the doc ID out of an API link such as https://coda.io/apis/v1/docs/AbCDeFGH/tables/grid-x.
var hrefDoc = regexp.MustCompile(`/docs/([A-Za-z0-9_-]{1,64})/tables/`)

// docOfHref returns the doc a table link names, or fallback when it names none.
func docOfHref(href, fallback string) string {
	if m := hrefDoc.FindStringSubmatch(href); m != nil {
		return m[1]
	}
	return fallback
}

// codaColumn is a column as Marmot keeps it: the canonical column plus what Coda says about its format. The formula text is never kept.
type codaColumn struct {
	pluginsdk.Column
	ColumnID         string   `json:"column_id"`
	Calculated       bool     `json:"calculated"`
	DisplayColumn    bool     `json:"display_column,omitempty"`
	IsArray          bool     `json:"is_array,omitempty"`
	Options          []string `json:"options,omitempty"`
	OptionsTruncated bool     `json:"options_truncated,omitempty"`
	LinkedTable      string   `json:"linked_table,omitempty"`
	LinkedTableID    string   `json:"linked_table_id,omitempty"`
}

func columnsOf(cols []column, docID string) []codaColumn {
	out := make([]codaColumn, 0, len(cols))
	for _, c := range cols {
		name := oneLine(c.Name)
		if name == "" {
			continue
		}
		cc := codaColumn{
			Column:        pluginsdk.Column{Name: name, DataType: c.Format.Type, Nullable: true, PII: c.Format.Type == formatPerson || c.Format.Type == formatEmail},
			ColumnID:      c.ID,
			Calculated:    c.Calculated,
			DisplayColumn: c.Display,
			IsArray:       c.Format.IsArray,
		}
		if cc.DataType == "" {
			cc.DataType = "other"
		}
		if c.Format.Type == formatSelect {
			for _, o := range c.Format.Options {
				if len(cc.Options) == maxOptions {
					cc.OptionsTruncated = true
					break
				}
				if n := oneLine(o.Name); n != "" {
					cc.Options = append(cc.Options, n)
				}
			}
		}
		if c.Format.Type == formatLookup && c.Format.Table != nil && idPattern.MatchString(c.Format.Table.ID) {
			cc.LinkedTable = oneLine(c.Format.Table.Name)
			cc.LinkedTableID = tableKey(docOfHref(c.Format.Table.Href, docID), c.Format.Table.ID)
		}
		out = append(out, cc)
	}
	return out
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any) bool {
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
	if description != "" {
		asset.Description = &description
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Coda", Icon: "coda", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

// edge adds a lineage edge once, and only when both ends are known.
func (b *builder) edge(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "\x00" + target + "\x00" + edgeType
	if b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

func setIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}
