package onetrust

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
)

// maxDepth bounds the walk from a column up to its data source, so a parent loop cannot keep a run going.
const maxDepth = 8

// classifiedTable gathers the approved classifications of one table's columns.
type classifiedTable struct {
	native     native
	name       string
	dataSource string
	columns    map[string][]string
	tags       []string
}

// classify reads OneTrust's Data Catalog: every column Data Discovery has classified becomes tags on the table its own plugin catalogues, and every database linked to an inventory asset is remembered so the inventory asset's details land on it too. Only classifications whose recommendation was approved, or that were set by hand, count.
func (d *discovery) classify(ctx context.Context) error {
	docs, err := d.c.searchCatalog(ctx)
	if err != nil {
		return fmt.Errorf("searching the OneTrust Data Catalog: %w", err)
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].ID < docs[j].ID })
	tables := map[string]*classifiedTable{}
	for _, doc := range docs {
		switch strings.ToUpper(strings.TrimSpace(doc.DocumentType)) {
		case "COLUMN", "FIELD":
			if err := d.classifyColumn(ctx, doc.ID, tables); err != nil {
				return err
			}
		case "DATABASE", "CATALOG":
			a, err := d.dataAsset(ctx, doc.ID)
			if err != nil {
				return err
			}
			d.linkDatabase(a)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(tables)) {
		t := tables[key]
		cols := map[string][]string{}
		for c, names := range t.columns {
			cols[c] = slices.Sorted(slices.Values(names))
		}
		meta := map[string]any{"onetrust.column_classifications": cols}
		if t.dataSource != "" {
			meta["onetrust.data_source"] = t.dataSource
		}
		d.addNative(t.native, t.name, meta, t.tags)
	}
	return nil
}

func (d *discovery) dataAsset(ctx context.Context, id string) (*dataAsset, error) {
	if a, ok := d.dataAssets[id]; ok {
		return a, nil
	}
	a, err := d.c.getDataAsset(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("reading OneTrust data asset %s: %w", id, err)
	}
	d.dataAssets[id] = a
	return a, nil
}

// linkDatabase remembers the native database a Data Catalog database stands for, keyed by the inventory asset it is linked to.
func (d *discovery) linkDatabase(a *dataAsset) {
	id := strings.TrimSpace(a.OneTrustAssetID)
	t := strings.ToUpper(a.Type)
	if id == "" || (t != "DATABASE" && t != "CATALOG") {
		return
	}
	n, ok := nativeDatabase(a.DataSource.SystemType, strings.TrimSpace(a.Name))
	if !ok {
		return
	}
	n.mrn = n.mrn.WithZone(d.zone(a.DataSource.Name, n.technology))
	if _, dup := d.linked[id]; !dup {
		d.linked[id] = n
	}
}

// approvedTags returns the names of a data asset's classification tags that count: approved recommendations and tags set by hand, which carry no status.
func approvedTags(a *dataAsset) []string {
	var out []string
	for _, t := range a.Tags {
		s := strings.ToUpper(strings.TrimSpace(t.Status))
		if s != "" && s != "APPROVED" {
			continue
		}
		out = appendOnce(out, oneLine(t.TagName))
	}
	return out
}

// classificationTag is the tag a column classification becomes: pii:<name> on a column Data Discovery marks as personal data, classification:<name> otherwise.
func classificationTag(name string, pii bool) string {
	s := slug(name)
	if s == "" {
		return ""
	}
	if pii {
		return "pii:" + s
	}
	return "classification:" + s
}

func (d *discovery) classifyColumn(ctx context.Context, id string, tables map[string]*classifiedTable) error {
	col, err := d.dataAsset(ctx, id)
	if err != nil {
		return err
	}
	if t := strings.ToUpper(col.Type); t != "COLUMN" && t != "FIELD" {
		return nil
	}
	names := approvedTags(col)
	if len(names) == 0 {
		return nil
	}
	levels := tableLevels{systemType: col.DataSource.SystemType, dataSource: col.DataSource.Name}
	parent := strings.TrimSpace(col.ParentID)
	for depth := 0; parent != "" && depth < maxDepth; depth++ {
		p, err := d.dataAsset(ctx, parent)
		if err != nil {
			return err
		}
		n := strings.TrimSpace(p.Name)
		switch strings.ToUpper(p.Type) {
		case "TABLE", "OBJECT":
			if levels.table == "" {
				levels.table = n
			}
		case "VIEW":
			if levels.table == "" {
				levels.table, levels.view = n, true
			}
		case "SCHEMA":
			if levels.schema == "" {
				levels.schema = n
			}
		case "DATABASE", "CATALOG":
			if levels.database == "" {
				levels.database = n
			}
			d.linkDatabase(p)
		case "DATASOURCE":
			parent = ""
			continue
		}
		if levels.systemType == "" {
			levels.systemType, levels.dataSource = p.DataSource.SystemType, p.DataSource.Name
		}
		parent = strings.TrimSpace(p.ParentID)
	}
	n, ok := nativeTable(levels)
	if !ok {
		return nil
	}
	n.mrn = n.mrn.WithZone(d.zone(levels.dataSource, n.technology))
	key := n.mrn.String()
	t := tables[key]
	if t == nil {
		t = &classifiedTable{native: n, name: levels.table, dataSource: levels.dataSource, columns: map[string][]string{}}
		tables[key] = t
	}
	colName := strings.TrimSpace(col.Name)
	for _, name := range names {
		t.columns[colName] = appendOnce(t.columns[colName], name)
		t.tags = appendOnce(t.tags, classificationTag(name, col.PII))
	}
	return nil
}
