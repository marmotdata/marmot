// Package tablefacts says what the catalogue knows of a table that changes how a query of it is written: its key, and so what one row is, what its columns point to and what people wrote of them. Chat, MCP and agents all take their words from here.
package tablefacts

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/safetext"
)

// Bounds on what is said beside one query's result, since each line a small model reads costs it accuracy.
const (
	// MaxTables is how many of the tables a query read are described: a statement seldom joins more, and those it names first come first.
	MaxTables = 3
	// Room is the characters for one table, half of what chat's note gives it so that its description keeps the other half. A key of four long names takes about 150, which leaves room for two references.
	Room = 300
	// maxKeyColumns is past any key a person would model.
	maxKeyColumns = 32
)

// Table is what the catalogue knows of a table, as its source declares it.
type Table struct {
	// Key is the columns of its primary key, or none when the source declares none or says two different things.
	Key        []string
	References []asset.ForeignKey
	// Words are what people wrote of its columns, which With adds. They are data like a row is, so whoever hands them to a model of Marmot's says where they came from: see Told.
	Words []Word
}

// Of reads the facts of a table from what its plugins store. Nothing is guessed: a key or reference that names a column the table does not have is left out.
func Of(providers []string, schema map[string]string, metadata map[string]any) Table {
	var t Table
	columns := map[string]string{}
	for _, c := range asset.Columns(schema) {
		columns[strings.ToLower(c.Name)] = c.Name
	}
	// has is whether the table has every one of these columns, which cannot be told when the catalogue has none
	has := func(names []string) bool {
		return len(columns) == 0 || !slices.ContainsFunc(names, func(n string) bool { return columns[strings.ToLower(n)] == "" })
	}
	if key := PrimaryKey(providers, schema, metadata); has(key) {
		t.Key = key
	}
	refs, _ := asset.ForeignKeys(metadata)
	for _, ref := range refs {
		if has(ref.Columns) && !slices.ContainsFunc(t.References, func(o asset.ForeignKey) bool {
			return o.ReferencedTable == ref.ReferencedTable && slices.Equal(o.Columns, ref.Columns) && slices.Equal(o.ReferencedColumns, ref.ReferencedColumns)
		}) {
			t.References = append(t.References, ref)
		}
	}
	return t
}

// PrimaryKey is the columns of a table's primary key, from the marks on its columns or the list in its metadata, or none when its source declares none or the two differ. A ClickHouse primary key only orders the rows and a SageMaker record identifier comes back with each event, so neither is one here.
func PrimaryKey(providers []string, schema map[string]string, metadata map[string]any) []string {
	if slices.ContainsFunc(providers, func(p string) bool {
		p = strings.ToLower(p)
		return strings.Contains(p, "clickhouse") || strings.Contains(p, "sagemaker")
	}) {
		return nil
	}
	var key []string
	for _, name := range slices.Sorted(maps.Keys(schema)) {
		marked, ok := markedKey(schema[name])
		if !ok || len(marked) > 0 && len(key) > 0 && !sameNames(key, marked) {
			return nil
		}
		if len(key) == 0 {
			key = marked
		}
	}
	for _, name := range []string{"primary_key", "primary_key_columns"} {
		listed := nameList(metadata[name])
		if len(listed) == 0 {
			continue
		}
		if len(key) > 0 && !sameNames(key, listed) {
			return nil
		}
		if len(key) == 0 {
			key = listed
		}
	}
	if len(key) > maxKeyColumns {
		return nil
	}
	return key
}

// markedKey is the columns a JSON list of columns marks as the primary key's, and false when one of them has no name.
func markedKey(raw string) ([]string, bool) {
	var list []map[string]any
	if json.Unmarshal([]byte(raw), &list) != nil {
		return nil, true
	}
	var key []string
	for _, column := range list {
		if part, _ := column["is_primary_key"].(bool); !part {
			continue
		}
		name := ""
		for _, k := range []string{"column_name", "name", "field", "column"} {
			if s, _ := column[k].(string); name == "" && strings.TrimSpace(s) != "" {
				name = s
			}
		}
		if name == "" {
			return nil, false
		}
		if !slices.Contains(key, name) {
			key = append(key, name)
		}
	}
	return key, true
}

// nameList is a list of names in metadata, or none when it is anything else.
func nameList(v any) []string {
	raw, err := json.Marshal(v)
	var names []string
	if err != nil || json.Unmarshal(raw, &names) != nil || slices.ContainsFunc(names, func(n string) bool { return strings.TrimSpace(n) == "" }) {
		return nil
	}
	return names
}

func sameNames(a, b []string) bool {
	fold := func(names []string) []string {
		out := make([]string, len(names))
		for i, n := range names {
			out[i] = strings.ToLower(n)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}
	return slices.Equal(fold(a), fold(b))
}

// KeyLine says what one row of the table is, or is empty when its source declares no key.
func (t Table) KeyLine() string {
	switch len(t.Key) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("One row for each %s (primary key).", line(t.Key[0]))
	}
	return fmt.Sprintf("One row for each %s together (primary key). One of them alone may repeat.", and(t.Key))
}

// Lines says what bears on a statement that reads the table, in at most room characters: what one row is, then the references whose columns or table the statement names, those to a table it names first, then what people wrote of the columns it names. A line that does not fit is left out whole, since half a key is a wrong one.
func (t Table) Lines(statement string, room int) []string {
	words := strings.ToLower(statement)
	var joined, named []string
	for _, ref := range t.References {
		target := ref.ReferencedTable[strings.LastIndex(ref.ReferencedTable, ".")+1:]
		switch {
		case Names(words, strings.ToLower(target)):
			joined = append(joined, referenceLine(ref))
		case slices.ContainsFunc(ref.Columns, func(c string) bool { return Names(words, strings.ToLower(c)) }):
			named = append(named, referenceLine(ref))
		}
	}
	var said []string
	for _, w := range t.named(statement) {
		said = append(said, w.Column()+" is "+w.Said(maxSaid)+".")
	}
	var out []string
	for _, l := range slices.Concat([]string{t.KeyLine()}, joined, named, said) {
		if n := utf8.RuneCountInString(l); n > 0 && n <= room {
			out = append(out, l)
			room -= n
		}
	}
	return out
}

func referenceLine(ref asset.ForeignKey) string {
	table := line(ref.ReferencedTable)
	switch {
	case len(ref.Columns) == 1 && len(ref.ReferencedColumns) == 1:
		return fmt.Sprintf("%s points to %s.%s.", line(ref.Columns[0]), table, line(ref.ReferencedColumns[0]))
	case len(ref.Columns) == 1:
		return fmt.Sprintf("%s points to %s.", line(ref.Columns[0]), table)
	case len(ref.ReferencedColumns) == 0:
		return fmt.Sprintf("%s together point to %s.", and(ref.Columns), table)
	}
	on := make([]string, len(ref.Columns))
	for i, c := range ref.Columns {
		on[i] = fmt.Sprintf("%s = %s.%s", line(c), table, line(ref.ReferencedColumns[i]))
	}
	return "Joins to " + table + " on " + strings.Join(on, " AND ") + "."
}

func and(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = line(n)
	}
	return strings.Join(out[:len(out)-1], ", ") + " and " + out[len(out)-1]
}

// line keeps catalogue text on one line and drops what nobody can see in it, so that it cannot pass for a line of its own.
func line(s string) string { return strings.Join(strings.Fields(safetext.Scrub(s, ' ')), " ") }

// Names reports whether a lowercased statement holds a lowercased name as a word of its own.
func Names(statement, name string) bool {
	if name == "" {
		return false
	}
	for i := 0; ; {
		j := strings.Index(statement[i:], name)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(name)
		if !wordByte(statement, start-1) && !wordByte(statement, end) {
			return true
		}
		i = start + 1
	}
}

func wordByte(s string, i int) bool {
	if i < 0 || i >= len(s) {
		return false
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	return r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z'
}
