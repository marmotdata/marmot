package assistant

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/marmotdata/plugin-sdk/mrn"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
)

// A query result names the tables it read, but says of each only the catalogue's description, which a plugin such as ClickHouse's leaves empty and puts the table's comment in its metadata instead. gpt-oss summed every record type of a cost table whose comment says to sum only Usage, and gave the person the residue of credits netting off as the day's spend. So after query_data the model reads, beside the result, what the catalogue says each table holds and how to count it, and can query again when that contradicts what it ran. Nothing is run again for it.

// Bounds on the note, which every query_data result carries: a few tables, each in a short paragraph.
const (
	maxNoteTables        = tablefacts.MaxTables
	maxNoteRunes         = 600
	maxNoteColumnComment = 160
	maxNoteLookups       = 16
	// maxNoteColumns bounds the column names a failed statement is answered with
	maxNoteColumns = 2000
)

// tableNoteHeading leads the note, inside the result's data tag like the rest of it.
const tableNoteHeading = "\n\n## About these tables\nWhat the catalogue says each table read holds, in its owners' words. Check the query against it.\n"

// tablesReadLine is a table the query result lists under the tables it read, ending with its MRN.
var tablesReadLine = regexp.MustCompile("(?m)^- \\*\\*.*· `([^`\\n]+)`$")

// tablesReadHeading starts that list in a query_data result.
const tablesReadHeading = "## What the catalog says about the tables read"

// statementTable is a table a statement names after FROM or JOIN, quoted or not, with its schema when given.
var statementTable = regexp.MustCompile("(?i)\\b(?:from|join)\\s+((?:[\"`\\[]?[\\w$-]+[\"`\\]]?\\.){0,2}[\"`\\[]?[\\w$-]+[\"`\\]]?)")

// noteTables keeps what a turn looked up for table notes, so a table read by several queries is read once.
type noteTables struct {
	// ids is the asset a table's MRN, or a source and table name, was found to be, or empty when it was not
	ids map[string]string
	// assets is each asset as the person may read it, or nil when they may not; the note is written afresh for each statement, whose columns come first
	assets  map[string]*noteAsset
	lookups int
	// near is the source's tables with a name like one a statement gave that is none of them
	near map[string][]string
}

func newNoteTables() *noteTables {
	return &noteTables{ids: map[string]string{}, assets: map[string]*noteAsset{}, near: map[string][]string{}}
}

// tableNote is what the catalogue says about the tables a query_data call read, read as the person, or empty, and the origin of the result with it. result is the call's answer and from its origin: on success it lists the tables read by MRN; on failure the statement's own table names are looked up in the source.
func (t *turnRows) tableNote(ctx context.Context, tr *transport, source, statement, result string, failed bool, from sensitivity.Origin, judge func(sensitivity.Origin) sensitivity.Held) (string, sensitivity.Origin) {
	if t.tables == nil {
		t.tables = newNoteTables()
	}
	nt := t.tables
	var ids, near []string
	// listed is each table's MRN as the result and the query log have it
	listed := map[string]string{}
	add := func(id string) {
		if id != "" && !slices.Contains(ids, id) && len(ids) < maxNoteTables {
			ids = append(ids, id)
		}
	}
	if !failed {
		if i := strings.Index(result, tablesReadHeading); i >= 0 {
			for _, m := range tablesReadLine.FindAllStringSubmatch(result[i:], -1) {
				id := nt.assetByMRN(ctx, tr, m[1])
				add(id)
				listed[id] = m[1]
			}
		}
	} else if strings.TrimSpace(source) != "" {
		for _, m := range statementTable.FindAllStringSubmatch(statement, -1) {
			id := nt.assetByName(ctx, tr, source, m[1])
			add(id)
			if tables := nt.near[source+"\x00"+m[1]]; id == "" && len(tables) > 0 {
				near = append(near, fmt.Sprintf("- There is no %s in this source. Tables with a like name: %s", catalogueLine(m[1]), strings.Join(tables, ", ")))
			}
		}
	}
	var b strings.Builder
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
		facts := a.facts(failed)
		facts, from = facts.Told(statement, listed[id], from, judge)
		note := a.note(statement, facts.Lines(statement, tablefacts.Room)...)
		if columns := a.columns(maxNoteColumns); failed && columns != "" {
			// A statement that failed over a name is put right from the real ones
			note = strings.TrimPrefix(note+"\n- The columns of "+catalogueLine(a.Name)+": "+columns, "\n")
		}
		if note != "" {
			b.WriteString(note)
			b.WriteString("\n")
		}
	}
	for _, line := range near {
		b.WriteString(line + "\n")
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
			AssetID string `json:"asset_id"`
			Name    string `json:"name"`
			Schema  string `json:"schema"`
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

// assetByName is the id of the table a statement names, among the source's tables the person may query: the one whose name matches, and whose schema matches when the statement gives one.
func (nt *noteTables) assetByName(ctx context.Context, tr *transport, source, ident string) string {
	parts := strings.Split(ident, ".")
	for i, p := range parts {
		parts[i] = strings.Trim(p, "\"`[]")
	}
	name := parts[len(parts)-1]
	schema := ""
	if len(parts) > 1 {
		schema = parts[len(parts)-2]
	}
	key := "name " + source + "\x00" + schema + "\x00" + name
	if id, ok := nt.ids[key]; ok {
		return id
	}
	if nt.lookups >= maxNoteLookups {
		return ""
	}
	nt.lookups++
	var tables []struct {
		AssetID string `json:"asset_id"`
		Name    string `json:"name"`
		Schema  string `json:"schema"`
	}
	id := ""
	if getJSON(ctx, tr, "/api/v1/query/sources/"+url.PathEscape(source)+"/tables?"+url.Values{"q": {name}, "limit": {"10"}}.Encode(), &tables) {
		for _, tb := range tables {
			if strings.EqualFold(tb.Name, name) && (schema == "" || tb.Schema == "" || strings.EqualFold(tb.Schema, schema)) {
				id = tb.AssetID
				break
			}
		}
	}
	if id == "" {
		for _, tb := range tables {
			nt.near[source+"\x00"+ident] = append(nt.near[source+"\x00"+ident], strings.TrimPrefix(catalogueLine(tb.Schema)+"."+catalogueLine(tb.Name), "."))
		}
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

// inFull is the table with its database and schema before its name, as its MRN has them.
func (a *noteAsset) inFull() *noteAsset {
	full := *a
	if m, err := mrn.ParseMRN(a.MRN); err == nil && m.Name != "" {
		full.Name = m.Name
	}
	return &full
}

// facts is what the catalogue knows of the table. A statement that failed is answered with every column and what it points to, so there only the key is left to say.
func (a *noteAsset) facts(failed bool) tablefacts.Table {
	if a == nil {
		return tablefacts.Table{}
	}
	t := tablefacts.Of(a.Providers, a.Schema, a.Metadata).WithTested(a.TestedKeys)
	if failed {
		t.References = nil
		return t
	}
	return t.With(a.Schema, a.FieldAnnotations).WithMeasured(a.ColumnFacts).WithJoins(a.Joins)
}

// note is the table's part of the note: what people wrote of it, or else its description, its comment, and its columns' comments, those the statement names first, with each of facts on a line below. Empty when the catalogue says nothing of it.
func (a *noteAsset) note(statement string, facts ...string) string {
	if a == nil {
		return ""
	}
	below := ""
	for _, f := range facts {
		below += "\n  " + f
	}
	about, room := catalogueLine(a.UserDescription), maxNoteRunes
	if about == "" {
		about = catalogueLine(a.Description)
	}
	// A description is no reason to leave the comment out: PostgreSQL's plugin describes every table as a table in its database
	comment, ok := a.Metadata["comment"].(string)
	if !ok {
		// BigQuery's keeps it here
		comment, _ = a.Metadata["description"].(string)
	}
	if comment = catalogueLine(comment); !strings.Contains(about, comment) {
		if about != "" {
			about, room = truncate(about, maxNoteRunes)+" Its comment in the source: ", 2*maxNoteRunes
		}
		about += truncate(comment, maxNoteRunes)
	}
	columns := columnComments(a.Schema, statement)
	if about == "" && columns == "" && below == "" {
		return ""
	}
	line := "- " + catalogueLine(a.Name)
	if about != "" {
		line += ": " + about
	}
	if columns != "" {
		// What the columns hold keeps up to a quarter of the line, and a cut adds a character
		columns = " Columns: " + columns
		line = truncate(line, room-1-min(utf8.RuneCountInString(columns), room/4)) + columns
	}
	return truncate(line, room) + below
}

// columns is every column of the table as "name type", and "-> table.column" when it is a foreign key, within limit characters and with the names before the keys, or empty when the catalogue has none.
func (a *noteAsset) columns(limit int) string {
	if a == nil {
		return ""
	}
	keys, _ := asset.ColumnReferences(a.Metadata)
	var out, refs []string
	room := limit
	for _, c := range asset.Columns(a.Schema) {
		if asset.Unread(a.Schema, c) {
			c.Type = asset.NotRead
		} else if a.held != nil && a.held(c.Name) {
			c.Type = asset.TypeAlone(c.Type)
		}
		column := strings.TrimSpace(catalogueLine(c.Name) + " " + truncate(catalogueLine(c.Type), 40))
		ref := ""
		if keys[c.Name] != "" {
			ref = " -> " + truncate(catalogueLine(keys[c.Name]), maxNoteColumnComment)
		}
		out, refs = append(out, column), append(refs, ref)
		room -= utf8.RuneCountInString(column + ", ")
	}
	for i, ref := range refs {
		if n := utf8.RuneCountInString(ref); n <= room {
			out[i] += ref
			room -= n
		}
	}
	return truncate(strings.Join(out, ", "), limit)
}

// columnComments is a table's commented columns as "name: comment", the ones the statement names first, so what the query used is what survives the note's bound.
func columnComments(schema map[string]string, statement string) string {
	var used, rest []string
	words := strings.ToLower(statement)
	for _, c := range asset.Columns(schema) {
		if c.Comment == "" {
			continue
		}
		entry := fmt.Sprintf("%s: %s", catalogueLine(c.Name), truncate(catalogueLine(c.Comment), maxNoteColumnComment))
		if tablefacts.Names(words, strings.ToLower(c.Name)) {
			used = append(used, entry)
		} else {
			rest = append(rest, entry)
		}
	}
	return strings.Join(append(used, rest...), "; ")
}
