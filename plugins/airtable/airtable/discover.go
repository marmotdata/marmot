package airtable

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// maxDescriptionBytes caps a description kept on an asset; a longer or multi-line one also goes to documentation whole.
	maxDescriptionBytes = 512
	// maxDocBytes caps a description kept as documentation.
	maxDocBytes = 64 << 10
	// maxColumnDescription caps a field description kept on its column.
	maxColumnDescription = 4096
	// maxChoices caps the select choices kept on a column.
	maxChoices = 50
	// maxFormulaBytes caps the formula text kept on a column.
	maxFormulaBytes = 4096
	webBase         = "https://airtable.com/"
)

// Field types the plugin reads options from, as the metadata API names them.
const (
	typeLink          = "multipleRecordLinks"
	typeLookup        = "multipleLookupValues"
	typeRollup        = "rollup"
	typeFormula       = "formula"
	typeSingleSelect  = "singleSelect"
	typeMultiSelect   = "multipleSelects"
	typeExternalSync  = "externalSyncSource"
	typeCollaborator  = "singleCollaborator"
	typeCollaborators = "multipleCollaborators"
	typeCreatedBy     = "createdBy"
	typeModifiedBy    = "lastModifiedBy"
	typeAttachments   = "multipleAttachments"
)

// The types below decode only what the plugin keeps. The metadata API carries no record values; select choice colours, view field lists and similar display settings are not decoded.

type baseInfo struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	PermissionLevel string `json:"permissionLevel"`
}

type fieldOptions struct {
	Choices []struct {
		Name string `json:"name"`
	} `json:"choices"`
	LinkedTableID        string `json:"linkedTableId"`
	Formula              string `json:"formula"`
	RecordLinkFieldID    string `json:"recordLinkFieldId"`
	FieldIDInLinkedTable string `json:"fieldIdInLinkedTable"`
	Result               *struct {
		Type string `json:"type"`
	} `json:"result"`
}

type field struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Type        string        `json:"type"`
	Description string        `json:"description"`
	Options     *fieldOptions `json:"options"`
}

type view struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"`
}

type table struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Description    string  `json:"description"`
	PrimaryFieldID string  `json:"primaryFieldId"`
	Fields         []field `json:"fields"`
	Views          []view  `json:"views"`
}

func (t *table) field(id string) *field {
	for i := range t.Fields {
		if t.Fields[i].ID == id {
			return &t.Fields[i]
		}
	}
	return nil
}

func basePath(baseID string) string {
	return "/v0/meta/bases/" + url.PathEscape(baseID)
}

// listBases reads every base the token can see, following Airtable's offset paging.
func listBases(ctx context.Context, c *client) ([]baseInfo, error) {
	var all []baseInfo
	offset := ""
	for range maxPages {
		q := url.Values{}
		if offset != "" {
			q.Set("offset", offset)
		}
		var page struct {
			Bases  []baseInfo `json:"bases"`
			Offset string     `json:"offset"`
		}
		if err := c.get(ctx, "/v0/meta/bases", q, &page); err != nil {
			return nil, fmt.Errorf("listing Airtable bases: %w", err)
		}
		all = append(all, page.Bases...)
		if page.Offset == "" {
			return all, nil
		}
		offset = page.Offset
	}
	return nil, fmt.Errorf("listing Airtable bases: more than %d pages", maxPages)
}

// readTables reads the schema of every table in one base. It never reads a record.
func readTables(ctx context.Context, c *client, baseID string) ([]table, error) {
	var out struct {
		Tables []table `json:"tables"`
	}
	if err := c.get(ctx, basePath(baseID)+"/tables", nil, &out); err != nil {
		return nil, fmt.Errorf("reading the tables of Airtable base %s: %w", baseID, err)
	}
	for _, t := range out.Tables {
		if !tableIDPattern.MatchString(t.ID) {
			return nil, fmt.Errorf("Airtable listed a table with ID %q in base %s, which is not a table ID", t.ID, baseID)
		}
	}
	return out.Tables, nil
}

// Discover catalogues every base in scope and its schema. Any read that fails fails the run, so a denied read never wipes metadata or reads as a removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-airtable")
	if err != nil {
		return nil, err
	}
	bases, err := listBases(ctx, c)
	if err != nil {
		return nil, err
	}
	if len(config.Bases) > 0 {
		var kept []baseInfo
		for _, id := range config.Bases {
			i := slices.IndexFunc(bases, func(b baseInfo) bool { return b.ID == id })
			if i < 0 {
				return nil, fmt.Errorf("base %s is not one the Airtable token can see; give the token access to it or remove it from bases", id)
			}
			kept = append(kept, bases[i])
		}
		bases = kept
	}
	b := &builder{config: config, result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}, edges: map[string]int{}}
	for _, base := range bases {
		if !baseIDPattern.MatchString(base.ID) {
			return nil, fmt.Errorf("Airtable listed a base with ID %q, which is not a base ID", base.ID)
		}
		tables, err := readTables(ctx, c, base.ID)
		if err != nil {
			return nil, err
		}
		if err := b.base(base, tables); err != nil {
			return nil, err
		}
	}
	b.result.Lineage = dropShadowedReferences(b.result.Lineage)
	sayWhoMaySee(b.result, config.IncludeLimited, func(string) string { return closedReason })
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Int("documentation", len(b.result.Documentation)).
		Msg("Airtable discovery completed")
	return b.result, nil
}

// builder turns what was read into assets, edges and documentation.
type builder struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	// edges maps each edge's key to its index in result.Lineage.
	edges map[string]int
}

func (b *builder) tableMRN(baseID, tableID string) string {
	return b.config.AssetMRN(tableType, provider, baseID, tableID)
}

func (b *builder) base(base baseInfo, tables []table) error {
	name := oneLine(base.Name)
	if name == "" {
		name = base.ID
	}
	baseMRN := b.config.AssetMRN(baseType, provider, base.ID)
	md := map[string]any{"base_id": base.ID, "url": webBase + base.ID}
	setIf(md, "permission_level", base.PermissionLevel)
	if !b.add(baseType, name, baseMRN, "", webBase+base.ID, md) {
		return nil
	}
	byID := make(map[string]*table, len(tables))
	for i := range tables {
		byID[tables[i].ID] = &tables[i]
	}
	for i := range tables {
		if err := b.table(base.ID, name, baseMRN, &tables[i], byID); err != nil {
			return err
		}
	}
	return nil
}

func (b *builder) table(baseID, baseName, baseMRN string, t *table, byID map[string]*table) error {
	mrn := b.tableMRN(baseID, t.ID)
	link := webBase + baseID + "/" + t.ID
	md := map[string]any{"table_id": t.ID, "base_id": baseID, "base": baseName, "url": link}
	if pf := t.field(t.PrimaryFieldID); pf != nil {
		setIf(md, "primary_field", oneLine(pf.Name))
	}
	if slices.ContainsFunc(t.Fields, func(f field) bool { return f.Type == typeExternalSync }) {
		md["synced"] = true
	}
	description := ""
	if b.config.IncludeLimited {
		description = describe(t.Description)
	}
	if !b.add(tableType, oneLine(t.Name), mrn, description, link, md) {
		return nil
	}
	cols := columns(t, byID)
	if len(cols) > 0 {
		if err := pluginsdk.SetColumns(&b.result.Assets[len(b.result.Assets)-1], cols); err != nil {
			return fmt.Errorf("attaching the fields of Airtable table %s: %w", t.ID, err)
		}
	}
	b.edge(baseMRN, mrn, containsEdge, nil)
	b.document(mrn, t.Description)

	for _, f := range t.Fields {
		if f.Options == nil {
			continue
		}
		switch f.Type {
		case typeLink:
			if _, ok := byID[f.Options.LinkedTableID]; ok {
				b.edge(mrn, b.tableMRN(baseID, f.Options.LinkedTableID), referencesEdge, nil)
			}
		case typeLookup, typeRollup:
			linkField := t.field(f.Options.RecordLinkFieldID)
			if linkField == nil || linkField.Options == nil {
				continue
			}
			src, ok := byID[linkField.Options.LinkedTableID]
			if !ok || src.ID == t.ID {
				continue
			}
			var colEdge *pluginsdk.ColumnEdge
			if sf := src.field(f.Options.FieldIDInLinkedTable); sf != nil && oneLine(sf.Name) != "" && oneLine(f.Name) != "" {
				colEdge = &pluginsdk.ColumnEdge{FromColumns: []string{oneLine(sf.Name)}, ToColumn: oneLine(f.Name), Transform: transformOf(f.Type)}
			}
			b.edge(b.tableMRN(baseID, src.ID), mrn, dependsOnEdge, colEdge)
		}
	}

	if b.config.IncludeViews {
		for _, v := range t.Views {
			if !viewIDPattern.MatchString(v.ID) {
				return fmt.Errorf("Airtable listed a view with ID %q in table %s, which is not a view ID", v.ID, t.ID)
			}
			vmrn := b.config.AssetMRN(viewType, provider, baseID, t.ID, v.ID)
			vlink := link + "/" + v.ID
			vmd := map[string]any{"view_id": v.ID, "table_id": t.ID, "table": oneLine(t.Name), "base_id": baseID, "url": vlink}
			setIf(vmd, "view_type", v.Type)
			if b.add(viewType, oneLine(v.Name), vmrn, "", vlink, vmd) {
				b.edge(mrn, vmrn, containsEdge, nil)
			}
		}
	}
	return nil
}

// dropShadowedReferences removes a REFERENCES edge when a DEPENDS_ON edge joins the same two tables in the same direction. Marmot keeps one edge per source and target, so sending both would merge them; the DEPENDS_ON edge says more, since it carries the column lineage. A link with a lookup or rollup on its other side is the usual case, because Airtable links go both ways.
func dropShadowedReferences(edges []pluginsdk.LineageEdge) []pluginsdk.LineageEdge {
	depends := map[string]bool{}
	for _, e := range edges {
		if e.Type == dependsOnEdge {
			depends[e.Source+"\x00"+e.Target] = true
		}
	}
	out := edges[:0]
	for _, e := range edges {
		if e.Type == referencesEdge && depends[e.Source+"\x00"+e.Target] {
			continue
		}
		out = append(out, e)
	}
	return out
}

func transformOf(fieldType string) string {
	if fieldType == typeRollup {
		return "rollup"
	}
	return "lookup"
}

// fieldColumn is a field as a column: the canonical column plus what Airtable says about the field's options.
type fieldColumn struct {
	pluginsdk.Column
	FieldID          string   `json:"field_id"`
	Choices          []string `json:"choices,omitempty"`
	ChoicesTruncated bool     `json:"choices_truncated,omitempty"`
	LinkedTable      string   `json:"linked_table,omitempty"`
	LinkField        string   `json:"link_field,omitempty"`
	SourceField      string   `json:"source_field,omitempty"`
	Formula          string   `json:"formula,omitempty"`
	ResultType       string   `json:"result_type,omitempty"`
}

// columns turns a table's fields into columns, in the table's field order.
func columns(t *table, byID map[string]*table) []fieldColumn {
	out := make([]fieldColumn, 0, len(t.Fields))
	for _, f := range t.Fields {
		name := oneLine(f.Name)
		if name == "" {
			continue
		}
		col := fieldColumn{
			Column: pluginsdk.Column{
				Name: name, DataType: f.Type, Nullable: true,
				Description: capText(strings.TrimSpace(stripControl(f.Description)), maxColumnDescription),
			},
			FieldID: f.ID,
		}
		if o := f.Options; o != nil {
			switch f.Type {
			case typeSingleSelect, typeMultiSelect:
				for _, ch := range o.Choices {
					if len(col.Choices) == maxChoices {
						col.ChoicesTruncated = true
						break
					}
					if n := oneLine(ch.Name); n != "" {
						col.Choices = append(col.Choices, n)
					}
				}
			case typeLink:
				if lt, ok := byID[o.LinkedTableID]; ok {
					col.LinkedTable = oneLine(lt.Name)
				}
			case typeLookup, typeRollup:
				if lf := t.field(o.RecordLinkFieldID); lf != nil {
					col.LinkField = oneLine(lf.Name)
					if lf.Options != nil {
						if lt, ok := byID[lf.Options.LinkedTableID]; ok {
							col.LinkedTable = oneLine(lt.Name)
							if sf := lt.field(o.FieldIDInLinkedTable); sf != nil {
								col.SourceField = oneLine(sf.Name)
							}
						}
					}
				}
			case typeFormula:
				col.Formula = capText(formulaText(o.Formula, t), maxFormulaBytes)
			}
			if o.Result != nil && (f.Type == typeFormula || f.Type == typeLookup || f.Type == typeRollup) {
				col.ResultType = o.Result.Type
			}
		}
		out = append(out, col)
	}
	return out
}

// fieldRef is how the metadata API writes a field inside a formula: its ID in braces.
var fieldRef = regexp.MustCompile(`\{(fld[A-Za-z0-9]{14})\}`)

// formulaText writes a formula as people see it in Airtable, with each field ID replaced by the field's name.
func formulaText(formula string, t *table) string {
	formula = strings.TrimSpace(stripControl(formula))
	return fieldRef.ReplaceAllStringFunc(formula, func(m string) string {
		if f := t.field(m[1 : len(m)-1]); f != nil && oneLine(f.Name) != "" {
			return "{" + oneLine(f.Name) + "}"
		}
		return m
	})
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
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Airtable", Icon: "airtable", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

// edge adds a lineage edge once, and only when both ends are known. A column edge joins the edge's column lineage, once.
func (b *builder) edge(source, target, edgeType string, col *pluginsdk.ColumnEdge) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "\x00" + target + "\x00" + edgeType
	i, ok := b.edges[key]
	if !ok {
		i = len(b.result.Lineage)
		b.edges[key] = i
		b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
	}
	if col == nil {
		return
	}
	e := &b.result.Lineage[i]
	if !slices.ContainsFunc(e.ColumnLineage, func(c pluginsdk.ColumnEdge) bool { return c.ToColumn == col.ToColumn }) {
		e.ColumnLineage = append(e.ColumnLineage, *col)
	}
}

// document keeps a description whole as documentation when the one-line description cannot hold it, or would show a closed text.
func (b *builder) document(mrn, text string) {
	text = strings.TrimSpace(stripControl(text))
	if text == "" || b.config.IncludeLimited && text == describe(text) {
		return
	}
	b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{
		MRN: mrn, Content: capText(text, maxDocBytes), Source: provider,
	})
}

// describe turns a description into one line.
func describe(text string) string {
	return capText(oneLine(text), maxDescriptionBytes)
}

func setIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}
