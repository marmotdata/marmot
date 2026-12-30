package assistant

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
)

// A query result names the tables it read, but says of each only the catalogue's description, which a plugin such as ClickHouse's leaves empty and puts the table's comment in its metadata instead. gpt-oss summed every record type of a cost table whose comment says to sum only Usage, and gave the person the residue of credits netting off as the day's spend. So after query_data the model reads, beside the result, what the catalogue says each table holds and how to count it, and can query again when that contradicts what it ran. Nothing is run again for it.

// Bounds on the note, which every query_data result carries: a few tables, each in a short paragraph.
const (
	maxNoteTables        = tablefacts.MaxTables
	maxNoteRunes         = tablefacts.MaxNoteRunes
	maxNoteColumnComment = tablefacts.MaxNoteColumnComment
	maxNoteLookups       = 16
	maxNoteColumns       = tablefacts.MaxNoteColumns
)

// tableNoteHeading leads the note, inside the result's data tag like the rest of it.
const tableNoteHeading = tablefacts.NoteHeading

// tablesReadLine is a table the query result lists under the tables it read, ending with its MRN.
var tablesReadLine = regexp.MustCompile("(?m)^- \\*\\*.*· `([^`\\n]+)`$")

// tablesReadHeading starts that list in a query_data result.
const tablesReadHeading = "## What the catalog says about the tables read"

// noteTables keeps what a turn looked up for table notes, so a table read by several queries is read once.
type noteTables struct {
	// ids is the asset a table's MRN, or a source and table name, was found to be, or empty when it was not
	ids map[string]string
	// assets is each asset as the person may read it, or nil when they may not; the note is written afresh for each statement, whose columns come first
	assets  map[string]*noteAsset
	lookups int
	// like is a source's tables with a name like one a statement gave
	like map[string][]dataquery.SourceTable
}

func newNoteTables() *noteTables {
	return &noteTables{ids: map[string]string{}, assets: map[string]*noteAsset{}, like: map[string][]dataquery.SourceTable{}}
}

// tableNote is what the catalogue says about the tables a query_data call read, read as the person, or empty, and the origin of the result with it. result is the call's answer and from its origin: on success it lists the tables read by MRN; on failure the statement's own table names are looked up in the source.
func (t *turnRows) tableNote(ctx context.Context, tr *transport, source, statement, result string, failed bool, from sensitivity.Origin, judge func(sensitivity.Origin) sensitivity.Held) (string, sensitivity.Origin) {
	if t.tables == nil {
		t.tables = newNoteTables()
	}
	nt := t.tables
	if failed {
		var listed []dataquery.SourceTable
		note := tablefacts.Failed(statement, func(name string) []tablefacts.Named {
			listed = nil
			if strings.TrimSpace(source) != "" {
				listed = nt.listed(ctx, tr, source, name)
			}
			return tablefacts.NamesOf(listed)
		}, func(i int) *tablefacts.Described {
			id := listed[i].AssetID
			if _, ok := nt.assets[id]; !ok {
				nt.assets[id] = readNoteAsset(ctx, tr, id)
			}
			return nt.assets[id].described()
		})
		return note, from
	}
	var ids []string
	// listed is each table's MRN as the result and the query log have it
	listed := map[string]string{}
	if i := strings.Index(result, tablesReadHeading); i >= 0 {
		for _, m := range tablesReadLine.FindAllStringSubmatch(result[i:], -1) {
			id := nt.assetByMRN(ctx, tr, m[1])
			if id != "" && !slices.Contains(ids, id) && len(ids) < maxNoteTables {
				ids = append(ids, id)
			}
			listed[id] = m[1]
		}
	}
	var b strings.Builder
	nothing := nothingIn(result)
	called := map[string]int{}
	for _, id := range ids {
		if _, ok := nt.assets[id]; !ok {
			nt.assets[id] = readNoteAsset(ctx, tr, id)
		}
		if a := nt.assets[id]; a != nil {
			called[strings.ToLower(a.Name)]++
		}
	}
	for _, id := range ids {
		a := nt.assets[id]
		if a != nil && called[strings.ToLower(a.Name)] > 1 {
			// Two schemas can each have an orders, and what is said of one is not true of the other
			a = a.inFull()
		}
		facts := a.facts(false)
		facts, from = facts.WithResult(nothing).Told(statement, listed[id], from, judge)
		lines := facts.Lines(statement, tablefacts.Room)
		if a != nil && a.Replaced != nil {
			lines = append([]string{catalogueLine(a.Replaced.Advice())}, lines...)
		}
		note := a.note(statement, lines...)
		if note != "" {
			b.WriteString(note)
			b.WriteString("\n")
		}
	}
	if b.Len() == 0 {
		return "", from
	}
	return tableNoteHeading + strings.TrimRight(b.String(), "\n"), from
}

// maxEveryTable bounds the tables listed whole, each with its columns: past it a list says little and costs a lookup for each.
const maxEveryTable = 40

// everyTable is every table the person can query, by source, with its columns, or empty when there are none or too many to list.
func (t *turnRows) everyTable(ctx context.Context, tr *transport) string {
	if t.tables == nil {
		t.tables = newNoteTables()
	}
	var list struct {
		Sources []struct {
			Name string `json:"name"`
		} `json:"sources"`
		Total int `json:"total"`
	}
	if !getJSON(ctx, tr, "/api/v1/query/sources?limit=20", &list) || list.Total > len(list.Sources) {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, source := range list.Sources {
		var tables []struct {
			AssetID  string          `json:"asset_id"`
			Name     string          `json:"name"`
			Schema   string          `json:"schema"`
			Replaced *asset.Replaced `json:"replaced"`
		}
		if !getJSON(ctx, tr, "/api/v1/query/sources/"+url.PathEscape(source.Name)+"/tables?"+url.Values{"limit": {strconv.Itoa(maxEveryTable + 1)}}.Encode(), &tables) {
			continue
		}
		if n += len(tables); n > maxEveryTable {
			return ""
		}
		for _, table := range tables {
			a, ok := t.tables.assets[table.AssetID]
			if !ok {
				a = readNoteAsset(ctx, tr, table.AssetID)
				t.tables.assets[table.AssetID] = a
			}
			fmt.Fprintf(&b, "- %s in source %s: %s\n", strings.TrimPrefix(catalogueLine(table.Schema)+"."+catalogueLine(table.Name), "."), catalogueLine(source.Name), a.columns(maxNoteRunes))
			if table.Replaced != nil {
				fmt.Fprintf(&b, "  %s\n", catalogueLine(table.Replaced.Advice()))
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// assetByMRN is the id of the asset an MRN names, if the person may see it.
func (nt *noteTables) assetByMRN(ctx context.Context, tr *transport, mrn string) string {
	key := "mrn " + mrn
	if id, ok := nt.ids[key]; ok {
		return id
	}
	if nt.lookups >= maxNoteLookups {
		return ""
	}
	nt.lookups++
	var r struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	}
	id := ""
	if getJSON(ctx, tr, "/api/v1/mrn/resolve?"+url.Values{"mrn": {mrn}}.Encode(), &r) && r.Kind == "asset" {
		id = r.ID
	}
	nt.ids[key] = id
	return id
}

// listed is the source's tables with a name like one, among those the person may query.
func (nt *noteTables) listed(ctx context.Context, tr *transport, source, name string) []dataquery.SourceTable {
	key := source + "\x00" + strings.ToLower(name)
	if tables, ok := nt.like[key]; ok {
		return tables
	}
	if nt.lookups >= maxNoteLookups {
		return nil
	}
	nt.lookups++
	var tables []dataquery.SourceTable
	if !getJSON(ctx, tr, "/api/v1/query/sources/"+url.PathEscape(source)+"/tables?"+url.Values{"q": {name}, "limit": {"10"}}.Encode(), &tables) {
		tables = nil
	}
	nt.like[key] = tables
	return tables
}

// assetByName is the id of the table a statement names, among the source's tables the person may query, or empty when there is none or when nobody can tell which of several it is.
func (nt *noteTables) assetByName(ctx context.Context, tr *transport, source, ident string) string {
	schema, name := tablefacts.NameIn(ident)
	key := "name " + source + "\x00" + schema + "\x00" + name
	if id, ok := nt.ids[key]; ok {
		return id
	}
	tables := nt.listed(ctx, tr, source, name)
	id := ""
	if found, _ := tablefacts.Match(ident, tablefacts.NamesOf(tables)); len(found) == 1 {
		id = tables[found[0]].AssetID
	}
	nt.ids[key] = id
	return id
}

// noteAsset is what a note says of a table, as the catalogue holds it.
type noteAsset struct {
	MRN             string            `json:"mrn"`
	Name            string            `json:"name"`
	Providers       []string          `json:"providers"`
	Description     string            `json:"description"`
	UserDescription string            `json:"user_description"`
	Metadata        map[string]any    `json:"metadata"`
	Schema          map[string]string `json:"schema"`
	// FieldAnnotations are what people marked and wrote on its columns.
	FieldAnnotations []assetdetail.FieldAnnotation `json:"field_annotations"`
	// ColumnFacts are what Marmot counted in them.
	ColumnFacts []tablefacts.Measured `json:"column_facts"`
	// Joins are those Marmot found that nobody declared.
	Joins []tablefacts.KnownJoin `json:"joins"`
	// TestedKeys are those tests showed and nobody turned off.
	TestedKeys []tablefacts.Tested `json:"tested_keys"`
	Tags       []string            `json:"tags"`
	// Replaced is the table that somebody said replaces it.
	Replaced *asset.Replaced `json:"replaced"`
	// held is whether a column is sensitive, once judge was asked.
	held func(column string) bool
}

// readNoteAsset reads an asset as the person, or nil when they may not read it.
func readNoteAsset(ctx context.Context, tr *transport, id string) *noteAsset {
	var a noteAsset
	if !getJSON(ctx, tr, "/api/v1/assets/"+url.PathEscape(id), &a) {
		return nil
	}
	if slices.ContainsFunc(asset.Columns(a.Schema), asset.SchemaColumn.Lists) {
		a.judge(ctx, tr, id)
	}
	return &a
}

// judge finds which columns are held, every one when the asset's glossary terms cannot be read.
func (a *noteAsset) judge(ctx context.Context, tr *transport, id string) {
	if a.held != nil {
		return
	}
	var terms []asset.AssetTerm
	if !getJSON(ctx, tr, "/api/v1/assets/terms/"+url.PathEscape(id), &terms) {
		a.held = func(string) bool { return true }
		return
	}
	about := asset.Asset{MRN: &a.MRN, Name: &a.Name, Tags: a.Tags, Metadata: a.Metadata, Schema: a.Schema, Description: &a.Description, UserDescription: &a.UserDescription}
	a.held = sensitivity.Describe(&about, terms, a.FieldAnnotations).ColumnHeld
}

// facts is what the catalogue knows of the table. Where every column is given with what it points to, as beside a statement that failed, only the key is left to say.
func (a *noteAsset) facts(everyColumn bool) tablefacts.Table {
	if a == nil {
		return tablefacts.Table{}
	}
	t := tablefacts.Of(a.Providers, a.Schema, a.Metadata).WithTested(a.TestedKeys)
	if everyColumn {
		t.References = nil
		return t
	}
	return t.With(a.Schema, a.FieldAnnotations).WithMeasured(a.ColumnFacts).WithJoins(a.Joins)
}

// described is the asset as a note writes it.
func (a *noteAsset) described() *tablefacts.Described {
	if a == nil {
		return nil
	}
	return &tablefacts.Described{MRN: a.MRN, Name: a.Name, Providers: a.Providers, Description: a.Description, UserDescription: a.UserDescription, Metadata: a.Metadata, Schema: a.Schema, Tested: a.TestedKeys, Held: a.held}
}

func (a *noteAsset) inFull() *noteAsset {
	full := *a
	full.Name = a.described().InFull().Name
	return &full
}

func (a *noteAsset) note(statement string, facts ...string) string {
	return a.described().Note(statement, facts...)
}

func (a *noteAsset) columns(limit int) string { return a.described().Columns(limit) }
