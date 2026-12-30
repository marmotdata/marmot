package tablefacts

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/plugin-sdk/mrn"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
)

// Bounds on what is said of one table beside a query, in characters.
const (
	MaxNoteRunes         = 600
	MaxNoteColumnComment = 160
	// MaxNoteColumns bounds the column names a failed statement is answered with.
	MaxNoteColumns = 2000
	// maxNamed bounds the names of one failed statement that are looked up.
	maxNamed = 16
	// maxOthers bounds the tables named for one name in it, beside those described.
	maxOthers = 5
)

// NoteHeading leads what is said of the tables of a query.
const NoteHeading = "\n\n## About these tables\nWhat the catalogue says each table read holds, in its owners' words.\n"

// StatementTable is a table a statement names after FROM or JOIN, quoted or not, with its schema when given.
var StatementTable = regexp.MustCompile("(?i)\\b(?:from|join)\\s+((?:[\"`\\[]?[\\w$-]*[\"`\\]]?\\.){0,2}[\"`\\[]?[\\w$-]+[\"`\\]]?)")

// Named is a table as its source lists it.
type Named struct {
	MRN, Schema, Name string
	// Bare is set for the table that the source reads when a statement gives the name alone, where that is known.
	Bare bool
	// In is the schema of its source that a statement may leave out or write, whatever the catalogue has, as main in SQLite.
	In string
}

// NameIn is the schema, when it gives one, and the name of a table as a statement writes it, without their quotes.
func NameIn(ident string) (schema, name string) {
	parts := identParts(ident)
	if len(parts) > 1 {
		schema = parts[len(parts)-2]
	}
	return schema, parts[len(parts)-1]
}

// Match finds the tables that a statement may mean by ident among some of its source, by their index: the ones with that name, and in the schema or database that ident gives. When several have it, the one read by the name alone is the only one, if that is known. others are then all that have the name, and when none has it they are the tables given, as ones with a like name.
func Match(ident string, tables []Named) (found []int, others []string) {
	parts := identParts(ident)
	for i, t := range tables {
		if t.inPath(parts) {
			found = append(found, i)
		}
	}
	if len(found) == 0 || len(parts) == 1 {
		// Not every MRN has the names that its engine knows a table by
		found = nil
		for i, t := range tables {
			if t.called(parts) {
				found = append(found, i)
			}
		}
	}
	switch len(found) {
	case 0:
		for i := range tables {
			others = append(others, label(tables, i))
		}
	case 1:
	default:
		for _, i := range found {
			others = append(others, label(tables, i))
		}
		if i := slices.IndexFunc(found, func(i int) bool { return tables[i].Bare }); i >= 0 {
			found = found[i : i+1]
		}
	}
	return found, others
}

// NamesOf is the tables of a source as a statement may name them.
func NamesOf(tables []dataquery.SourceTable) []Named {
	out := make([]Named, len(tables))
	for i, t := range tables {
		out[i] = Named{MRN: t.MRN, Schema: t.Schema, Name: t.Name, Bare: t.Bare, In: t.In}
	}
	return out
}

// path is the table's name in its MRN by its parts, which often has the database too.
func (t Named) path() []string {
	m, err := mrn.ParseMRN(t.MRN)
	if err != nil || m.Name == "" {
		return nil
	}
	return strings.Split(m.Name, ".")
}

// identParts is ident by its parts, without their quotes. One is empty where the default is meant, as in shop..orders.
func identParts(ident string) []string {
	parts := strings.Split(ident, ".")
	for i, p := range parts {
		parts[i] = strings.Trim(p, "\"`[]")
	}
	return parts
}

// inPath reports whether the table's name in its MRN ends in parts.
func (t Named) inPath(parts []string) bool {
	path := t.path()
	return len(path) >= len(parts) && slices.EqualFunc(path[len(path)-len(parts):], parts, func(a, b string) bool { return b == "" || strings.EqualFold(a, b) })
}

// called reports whether a statement that writes the name in parts may mean the table.
func (t Named) called(parts []string) bool {
	name, schema := parts[len(parts)-1], ""
	if len(parts) > 1 {
		schema = parts[len(parts)-2]
	}
	if t.In != "" && strings.EqualFold(schema, t.In) {
		schema = ""
	}
	if schema == "" {
		return strings.EqualFold(t.Name, name) || t.inPath([]string{name})
	}
	if path := t.path(); t.In != "" && strings.EqualFold(t.Schema, t.In) && len(path) > 2 && strings.EqualFold(path[len(path)-3], schema) {
		// DuckDB reads shop.orders as orders in the default schema of the database shop
		return strings.EqualFold(t.Name, name)
	}
	if t.Schema == "" {
		// Its MRN may say which database it is in, and then it is another
		return strings.EqualFold(t.Name, name) && t.In == "" && len(t.path()) < len(parts)
	}
	return strings.EqualFold(t.Name, name) && strings.EqualFold(t.Schema, schema)
}

// label is what table i is called among tables: its schema and name, or its name in its MRN where those do not tell it from another.
func label(tables []Named, i int) string {
	t := tables[i]
	short := strings.TrimPrefix(catalogueLine(t.Schema)+"."+catalogueLine(t.Name), ".")
	same := func(o Named) bool {
		return o.MRN != t.MRN && strings.EqualFold(o.Schema, t.Schema) && strings.EqualFold(o.Name, t.Name)
	}
	if path := t.path(); len(path) > 0 && slices.ContainsFunc(tables, same) {
		return catalogueLine(strings.Join(path, "."))
	}
	return short
}

// Described is what is said of a table beside a query, as the catalogue holds it.
type Described struct {
	MRN             string
	Name            string
	Providers       []string
	Description     string
	UserDescription string
	Metadata        map[string]any
	Schema          map[string]string
	// Tested are the keys that tests showed and nobody turned off.
	Tested []Tested
	// Held is whether a column is sensitive, whose type is then given without the values it lists. Unset, none is.
	Held func(column string) bool
}

// Failed is what a statement that failed is answered with beside its error, in Ask Marmot, over MCP and in an agent's run: the columns and the key of each table it names, what the catalogue says of it, and the tables with a like name for one there is none of. list gives the tables of the source with a name like one, as whoever asked may see them, and read one of the last it gave, or nil when they may not read it. Where a name is that of several tables and nobody knows which the source reads, each is told, and never one of them as if it were the one.
func Failed(statement string, list func(name string) []Named, read func(i int) *Described) string {
	var tables []*Described
	var lines, missing []string
	names := StatementTable.FindAllStringSubmatch(statement, -1)
	seen := map[string]bool{}
	for _, m := range names[:min(len(names), maxNamed)] {
		if seen[strings.ToLower(m[1])] {
			continue
		}
		seen[strings.ToLower(m[1])] = true
		_, name := NameIn(m[1])
		found, others := Match(m[1], list(name))
		told := 0
		for _, i := range found[:min(len(found), MaxTables)] {
			t := read(i)
			if t == nil {
				continue
			}
			if len(others) > 0 {
				t = t.InFull()
			}
			told++
			if len(tables) < MaxTables && !slices.ContainsFunc(tables, func(o *Described) bool { return o.MRN == t.MRN && o.Name == t.Name }) {
				tables = append(tables, t)
			}
		}
		switch {
		case len(others) == 0:
		case len(found) == 0:
			missing = append(missing, fmt.Sprintf("- There is no %s in this source. Tables with a like name: %s", catalogueLine(m[1]), strings.Join(others[:min(len(others), maxOthers)], ", ")))
		case told > 0:
			many := strconv.Itoa(len(others))
			if len(others) > maxOthers {
				others, many = others[:maxOthers], "More than "+strconv.Itoa(maxOthers)
			}
			missing = append(missing, fmt.Sprintf("- %s tables in this source are called %s: %s. Name the schema or database of the one you mean.", many, catalogueLine(m[1]), strings.Join(others, ", ")))
		}
	}
	for _, t := range tables {
		if slices.ContainsFunc(tables, func(o *Described) bool { return o != t && strings.EqualFold(o.Name, t.Name) }) {
			// Two schemas can each have an orders, and what is said of one is not true of the other
			t = t.InFull()
		}
		facts := Of(t.Providers, t.Schema, t.Metadata).WithTested(t.Tested)
		// Every column is given with what it points to, and the values one may hold are not for everybody
		facts.References, facts.Declared = nil, nil
		note := t.Note(statement, facts.Lines(statement, Room)...)
		if columns := t.Columns(MaxNoteColumns); columns != "" {
			// A statement that failed over a name is put right from the real ones
			note = strings.TrimPrefix(note+"\n- The columns of "+catalogueLine(t.Name)+": "+columns, "\n")
		}
		if note != "" {
			lines = append(lines, note)
		}
	}
	if lines = append(lines, missing...); len(lines) == 0 {
		return ""
	}
	return NoteHeading + strings.Join(lines, "\n")
}

// InFull is the table with its database and schema before its name, as its MRN has them.
func (a *Described) InFull() *Described {
	full := *a
	if m, err := mrn.ParseMRN(a.MRN); err == nil && m.Name != "" {
		full.Name = m.Name
	}
	return &full
}

// Note is the table's part of the note: what people wrote of it, or else its description, its comment, and its columns' comments, those the statement names first, with each of facts on a line below. Empty when the catalogue says nothing of it.
func (a *Described) Note(statement string, facts ...string) string {
	if a == nil {
		return ""
	}
	below := ""
	for _, f := range facts {
		below += "\n  " + f
	}
	about, room := catalogueLine(a.UserDescription), MaxNoteRunes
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
			about, room = cutShort(about, MaxNoteRunes)+" Its comment in the source: ", 2*MaxNoteRunes
		}
		about += cutShort(comment, MaxNoteRunes)
	}
	columns := ColumnComments(a.Schema, statement)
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
		line = cutShort(line, room-1-min(utf8.RuneCountInString(columns), room/4)) + columns
	}
	return cutShort(line, room) + below
}

// Columns is every column of the table as "name type", and "-> table.column" when it is a foreign key, within limit characters and with the names before the keys, or empty when the catalogue has none.
func (a *Described) Columns(limit int) string {
	if a == nil {
		return ""
	}
	keys, _ := asset.ColumnReferences(a.Metadata)
	var out, refs []string
	room := limit
	for _, c := range asset.Columns(a.Schema) {
		if asset.Unread(a.Schema, c) {
			c.Type = asset.NotRead
		} else if a.Held != nil && a.Held(c.Name) {
			c.Type = asset.TypeAlone(c.Type)
		}
		column := strings.TrimSpace(catalogueLine(c.Name) + " " + cutShort(catalogueLine(c.Type), 40))
		ref := ""
		if keys[c.Name] != "" {
			ref = " -> " + cutShort(catalogueLine(keys[c.Name]), MaxNoteColumnComment)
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
	return cutShort(strings.Join(out, ", "), limit)
}

// ColumnComments is a table's commented columns as "name: comment", the ones the statement names first, so what the query used is what survives the note's bound.
func ColumnComments(schema map[string]string, statement string) string {
	var used, rest []string
	words := strings.ToLower(statement)
	for _, c := range asset.Columns(schema) {
		if c.Comment == "" {
			continue
		}
		entry := fmt.Sprintf("%s: %s", catalogueLine(c.Name), cutShort(catalogueLine(c.Comment), MaxNoteColumnComment))
		if Names(words, strings.ToLower(c.Name)) {
			used = append(used, entry)
		} else {
			rest = append(rest, entry)
		}
	}
	return strings.Join(append(used, rest...), "; ")
}

// catalogueLine is s on one line, without characters nobody can see.
func catalogueLine(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

func cutShort(s string, n int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
