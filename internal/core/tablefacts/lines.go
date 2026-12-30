// Package tablefacts says what the catalogue knows of a table that changes how a query of it is written: its key, and so what one row is, what its columns point to and what people wrote of them. Chat, MCP and agents all take their words from here.
package tablefacts

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/safetext"
)

// Bounds on what is said beside one query's result, since each line a small model reads costs it accuracy.
const (
	// MaxTables is how many of the tables a query read are described: a statement seldom joins more, and those it names first come first.
	MaxTables = 3
	// Room is the characters for one table, beside what is said of it already: how to count a table is in its description, which must not be cut for its key. A key of four long names takes about 150, which leaves room for two references.
	Room = 300
	// maxKeyLine is past any key a person would read, for a card, which has no Room.
	maxKeyLine = 1000
	// maxKeyColumns is past any key a person would model.
	maxKeyColumns = 32
)

// Table is what the catalogue knows of a table, as its source declares it.
type Table struct {
	// MRN is the table's own, so that one it refers to is known for itself. It may be empty.
	MRN string
	// Key is the columns of its primary key, or none when the source declares none or says two different things.
	Key []string
	// Unique is whether its source keeps the key from repeating, and does not only write it down.
	Unique bool
	// Tested are the keys that tests showed, which nobody declares. WithTested leaves out those somebody turned off.
	Tested     []Tested
	References []asset.ForeignKey
	// Declared are the columns whose source declares every value they may hold, or a test lists them.
	Declared []Declared
	// Words are what people wrote of its columns, which With adds. They are data like a row is, so whoever hands them to a model of Marmot's says where they came from: see Told.
	Words []Word
	// Measured is what Marmot counted in its columns, which WithMeasured adds. Values among it are data as well.
	Measured []Measured
	// Joins are those to other tables that Marmot found and nobody declared, which WithJoins adds.
	Joins []KnownJoin
	// Pointed is what points to the table, which WithPointedFrom adds.
	Pointed []PointedFrom
	// nothing is whether a query's result had no figure in it, and beside the line decided for a period it asked for, which outsideLine finds where nobody decided.
	nothing bool
	beside  *string
	// twice is the same for the line of rows that a statement adds up twice, see twiceLine.
	twice *string
	// notRead are the columns that are a whole schema nobody can read.
	notRead []string
	// held is the columns Without was told of.
	held func(column string) bool
	// unread is set when nobody knows which columns are held.
	unread bool
}

// Of reads the facts of a table from what its plugins store. Nothing is guessed: a key or reference that names a column the table does not have is left out.
func Of(providers []string, schema map[string]string, metadata map[string]any) Table {
	var t Table
	listed := asset.Columns(schema)
	t.Declared = append(declaredOf(listed), acceptedOf(listed, metadata)...)
	for _, c := range listed {
		if asset.Unread(schema, c) {
			t.notRead = append(t.notRead, c.Name)
		}
	}
	has := hasColumns(listed)
	if key := PrimaryKey(providers, schema, metadata); has(key) {
		t.Key, t.Unique = key, len(key) > 0 && slices.ContainsFunc(providers, func(p string) bool { return slices.Contains(enforcing, strings.ToLower(p)) })
	}
	t.Tested = testedOf(schema, metadata)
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

// hasColumns tells whether a table has every one of some columns, which cannot be told when the catalogue has none of it.
func hasColumns(listed []asset.SchemaColumn) func(names []string) bool {
	columns := map[string]bool{}
	for _, c := range listed {
		columns[strings.ToLower(c.Name)] = c.Name != ""
	}
	return func(names []string) bool {
		return len(columns) == 0 || !slices.ContainsFunc(names, func(n string) bool { return !columns[strings.ToLower(n)] })
	}
}

// enforcing are the sources that refuse or replace a second row with the same primary key. Snowflake, Databricks, Unity Catalog, Hive and an Oracle key that is switched off only write it down, and so may any other.
var enforcing = []string{"postgresql", "mysql", "mariadb", "sql server", "cockroachdb", "sqlite", "cassandra", "doris", "starrocks", "spanner", "bigtable"}

// repeating are the sources whose marks are no key of their tables: ClickHouse's only orders the rows, a SageMaker record comes back with each event, RisingWave's view may hide a part of its key, MongoDB marks _id in a view that repeats it, Fivetran marks the key of the table it copied from, Neo4j joins two keys into one and a Kafka key is of a message.
var repeating = []string{"clickhouse", "sagemaker", "risingwave", "mongodb", "fivetran", "neo4j", "kafka"}

// PrimaryKey is the columns of a table's primary key, from the marks on its columns or the list in its metadata, or none when its source declares none, the two differ or the key is known to repeat.
func PrimaryKey(providers []string, schema map[string]string, metadata map[string]any) []string {
	if slices.ContainsFunc(providers, func(p string) bool {
		return slices.ContainsFunc(repeating, func(r string) bool { return strings.Contains(strings.ToLower(p), r) })
	}) {
		return nil
	}
	// History mode keeps a row for each version of the row it copied
	if mode, _ := metadata["fivetran_sync_mode"].(string); strings.EqualFold(mode, "history") {
		return nil
	}
	var key []string
	says := false
	for _, name := range slices.Sorted(maps.Keys(schema)) {
		marked, marks, ok := markedKey(schema[name])
		says = says || marks
		if !ok || len(marked) > 0 && len(key) > 0 && !sameNames(key, marked) {
			return nil
		}
		if len(key) == 0 {
			key = marked
		}
	}
	if says && len(key) == 0 {
		// The columns say there is none, as those of a view do, so a list beside them is another plugin's or an old one
		return nil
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

// markedKey is the columns a JSON list of columns marks as the primary key's, whether it says of every column that it is or is not, and false when one of the key has no name.
func markedKey(raw string) (key []string, marks, ok bool) {
	var list []map[string]any
	if json.Unmarshal([]byte(raw), &list) != nil {
		return nil, false, true
	}
	marks = len(list) > 0
	for _, column := range list {
		part, said := column["is_primary_key"].(bool)
		if marks = marks && said; !part {
			continue
		}
		called := ""
		for _, k := range []string{"column_name", "name", "field", "column"} {
			if s, _ := column[k].(string); called == "" && strings.TrimSpace(s) != "" {
				called = s
			}
		}
		if called == "" {
			return nil, marks, false
		}
		if !slices.Contains(key, called) {
			key = append(key, called)
		}
	}
	return key, marks, true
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

// KeyLine says what one row of the table is, or what is declared of it where the source does not hold rows to that, with the test that passed when there is one. It is empty when its source declares no key.
func (t Table) KeyLine() string {
	if len(t.Key) == 0 {
		return ""
	}
	one := len(t.Key) == 1
	tested, passed := t.ofKey()
	var l string
	switch {
	case passed:
		l = tested.said() + " (declared as the primary key)."
		if !one {
			l += " One of them alone may repeat."
		}
	case t.Unique && one:
		l = fmt.Sprintf("One row for each %s (primary key).", name(t.Key[0]))
	case t.Unique:
		l = fmt.Sprintf("One row for each %s together (primary key). One of them alone may repeat.", and(t.Key))
	case one:
		l = fmt.Sprintf("%s is declared as the primary key, but its source may not enforce that.", name(t.Key[0]))
	default:
		l = fmt.Sprintf("%s together are declared as the primary key, but its source may not enforce that. One of them alone may repeat.", and(t.Key))
	}
	if utf8.RuneCountInString(l) > maxKeyLine {
		return ""
	}
	return l
}

// Lines says what bears on a statement that reads the table: that it has no rows of a period the statement asks for, which is why a result has nothing or less than was asked for, or that it adds rows up twice, which take no room from the rest, and then rest.
func (t Table) Lines(statement string, room int) []string {
	first := t.beside
	if first == nil {
		_, l := t.outsideLine(statement)
		first = &l
	}
	twice := t.twice
	if twice == nil {
		_, _, l := t.twiceLine(statement)
		twice = &l
	}
	var out []string
	for _, l := range []string{*first, *twice} {
		if l != "" {
			out = append(out, l)
		}
	}
	return append(out, t.rest(statement, room)...)
}

// rest says what bears on a statement that reads the table, in at most room characters: what one row is, then the references whose columns or table the statement names, those to a table it names first, then a second tested key it names a column of, then what people wrote of the columns it names, then the values their source declares, then what was measured of them and last the joins Marmot found that it does not have already. A table that refers to itself counts as named when it is read twice. A line that does not fit is left out whole, since half a key is a wrong one.
func (t Table) rest(statement string, room int) []string {
	sql := readStatement(statement)
	// Without an MRN nobody knows which of the tables it is
	own := func(path string) bool { return t.MRN == "" || t.itself(path) }
	always, others := t.keyLines()
	var joined, named, has, tested, foundJoined, foundNamed []string
	bearing := func(table string, columns []string, line string, joined, named *[]string) {
		switch {
		case sql.joins(table, t.itself(table)):
			*joined = append(*joined, line)
		case slices.ContainsFunc(columns, func(c string) bool { return Names(sql.words, strings.ToLower(c)) }):
			*named = append(*named, line)
		}
	}
	for _, ref := range t.References {
		// What the statement does already gives way to a key it may not know of
		if len(t.Tested) > 0 && sql.has(own, ref.ReferencedTable, ref.Columns, ref.ReferencedColumns) {
			bearing(ref.ReferencedTable, ref.Columns, t.referenceLine(ref), &has, &has)
			continue
		}
		bearing(ref.ReferencedTable, ref.Columns, t.referenceLine(ref), &joined, &named)
	}
	for _, j := range t.Joins {
		if j.AsText || !sql.has(own, j.Table, j.Columns, j.ToColumns) {
			bearing(j.Table, j.Columns, j.line(), &foundJoined, &foundNamed)
		}
	}
	for _, k := range others {
		if slices.ContainsFunc(k.Columns, func(c string) bool { return Names(sql.words, strings.ToLower(c)) }) {
			tested = append(tested, k.line())
		}
	}
	found := slices.Concat(foundJoined, foundNamed)
	found = found[:min(len(found), maxJoinsBeside)]
	var declared, measured, said []string
	for _, d := range t.declaredIn(statement) {
		declared = append(declared, d.line())
	}
	for _, m := range t.columnsOf(statement) {
		measured = append(measured, m.line())
	}
	for _, w := range t.named(statement) {
		said = append(said, w.line())
	}
	var out []string
	for _, l := range slices.Concat(always, joined, named, tested, has, said, declared, measured, found) {
		if n := utf8.RuneCountInString(l); n > 0 && n <= room {
			out = append(out, l)
			room -= n
		}
	}
	return out
}

// referenceLine is referenceLine with who says so, where another says that the same columns point elsewhere or a test has no known result.
func (t Table) referenceLine(ref asset.ForeignKey) string {
	l := referenceLine(ref)
	who := func(s string) string { return name(cut(line(s), maxSource)) }
	by := asset.ForeignKey{DeclaredIn: who(ref.DeclaredIn), TestedBy: who(ref.TestedBy), Tested: ref.Tested}.Said()
	if by != "" && (!ref.Shown() || slices.ContainsFunc(t.References, func(o asset.ForeignKey) bool { return sameNames(o.Columns, ref.Columns) && !o.SameSource(ref) })) {
		return strings.TrimSuffix(l, ".") + " (" + by + ")."
	}
	return l
}

func referenceLine(ref asset.ForeignKey) string {
	table := name(ref.ReferencedTable)
	switch {
	case len(ref.Columns) == 1 && len(ref.ReferencedColumns) == 1:
		return fmt.Sprintf("%s points to %s.%s.", name(ref.Columns[0]), table, name(ref.ReferencedColumns[0]))
	case len(ref.Columns) == 1:
		return fmt.Sprintf("%s points to %s.", name(ref.Columns[0]), table)
	case len(ref.ReferencedColumns) == 0:
		return fmt.Sprintf("%s together point to %s.", and(ref.Columns), table)
	}
	on := make([]string, len(ref.Columns))
	for i, c := range ref.Columns {
		on[i] = fmt.Sprintf("%s = %s.%s", name(c), table, name(ref.ReferencedColumns[i]))
	}
	return "Joins to " + table + " on " + strings.Join(on, " AND ") + "."
}

func and(names []string) string {
	out := make([]string, len(names))
	for i, n := range names {
		out[i] = name(n)
	}
	return strings.Join(out[:len(out)-1], ", ") + " and " + out[len(out)-1]
}

// name is a name as a line has it: in quotes when it is more than a word, since one can hold a sentence or a heading.
func name(s string) string {
	s = line(s)
	if strings.ContainsFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsMark(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_.$[]-", r)
	}) || strings.HasPrefix(s, "-") {
		return `"` + quoteMarks.ReplaceAllString(s, "'") + `"`
	}
	return s
}

var quoteMarks = regexp.MustCompile("[\"“”„‟«»″‶＂❝❞〝〞〟ˮʺ״⹂🙶🙷「」『』]")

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
		before, _ := utf8.DecodeLastRuneInString(statement[:start])
		after, _ := utf8.DecodeRuneInString(statement[end:])
		if !inWord(before) && !inWord(after) {
			return true
		}
		i = start + 1
	}
}

func inWord(r rune) bool { return r == '_' || unicode.In(r, unicode.L, unicode.M, unicode.Nd) }
