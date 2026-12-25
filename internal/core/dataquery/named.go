package dataquery

import (
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"
)

// A plugin says which tables a statement reads, but a database may leave out of its plan what it answers without reading rows. This file reads the statement on its own for the names that stand where a table does, so that a plan without one of them is not taken for complete. It is no parser: it knows the places a table can stand in, not what the statement means.
//
// Known to be missed, and left to the plugins: what a function reads outside a table's place, a function of somebody's own that has a name in fromValues or that of a planned table, a table's name after IN without brackets, what follows a quote beyond ASCII, which ClickHouse takes for a quote, a FROM right after the money $. of SQL Server, and one after a column called is that is given the name distinct, where DISTINCT ON or TOP stands before it, and a WITH ROLLUP after a column called all, minus, explain or analyze, where a later window has a table's name.

type sqlKind int

const (
	sqlWord sqlKind = iota
	sqlName
	sqlString
	sqlNumber
	sqlSymbol
)

type sqlToken struct {
	kind sqlKind
	// text is a word as written, a name without its quotes or a symbol of one character.
	text string
	// low is a word in small letters, for those that can mean something here.
	low string
	// quote is what a name or a string begins with.
	quote byte
	// open is set for a string in double quotes, which some dialects read as a name.
	open bool
	// joined is set when nothing stands between this and the token before.
	joined bool
}

func (t sqlToken) is(words ...string) bool { return t.low != "" && slices.Contains(words, t.low) }

func (t sqlToken) symbol(s string) bool { return t.kind == sqlSymbol && t.text == s }

func (t sqlToken) named() bool { return t.kind == sqlWord || t.kind == sqlName }

// reading is one way to tell strings, names and comments apart. Dialects and their settings differ in it, and a plan does not say which holds.
type reading struct {
	backslash bool // a backslash escapes the next character of a string
	strings   bool // double quotes hold a string
	brackets  bool // square brackets hold a name
	dollars   bool // $$ and $tag$ hold a string
	hash      bool // # begins a comment
	spaced    bool // two dashes begin a comment only before a space
	nested    bool // comments nest
	hints     bool // the text of /*! */ is part of the statement
	triple    bool // three quotes hold a string
	slashes   bool // // begins a comment
	escapes   bool // a backslash escapes in E'', whatever it does in other strings
	names     bool // a backslash escapes in the quotes of a name
	wide      bool // blanks beyond ASCII part words
	returns   bool // a carriage return ends a comment
}

// settled is what holds for a source whichever way it is set up, by the names in readings. What is not here is read both ways.
var settled = map[string]string{
	"postgresql":  "strings=no brackets=no dollars=yes hash=no spaced=no nested=yes hints=no triple=no slashes=no escapes=yes names=no wide=no returns=yes",
	"cockroachdb": "strings=no brackets=no dollars=yes hash=no spaced=no nested=yes hints=no triple=no slashes=no escapes=yes names=no wide=no returns=yes",
	"redshift":    "strings=no brackets=no dollars=yes hash=no spaced=no nested=yes hints=no triple=no slashes=no escapes=yes names=no wide=no returns=yes",
	"risingwave":  "strings=no brackets=no dollars=yes hash=no spaced=no nested=yes hints=no triple=no slashes=no escapes=yes names=no wide=no returns=yes",
	"duckdb":      "backslash=no strings=no brackets=no dollars=yes hash=no spaced=no hints=no triple=no slashes=no escapes=yes names=no returns=yes",
	"mysql":       "brackets=no hash=yes spaced=yes nested=no triple=no slashes=no escapes=no names=no wide=no",
	"mariadb":     "brackets=no hash=yes spaced=yes nested=no triple=no slashes=no escapes=no names=no wide=no",
	"sql-server":  "backslash=no brackets=yes dollars=no hash=no spaced=no nested=yes hints=no triple=no slashes=no escapes=no names=no",
	"sqlite":      "backslash=no brackets=yes dollars=no hash=no spaced=no nested=no hints=no triple=no slashes=no escapes=no names=no",
	"clickhouse":  "backslash=yes strings=no brackets=no spaced=no hints=no triple=no slashes=no escapes=no names=yes",
	"snowflake":   "backslash=yes strings=no brackets=no dollars=yes hash=no spaced=no nested=no hints=no triple=no slashes=yes escapes=no names=no",
	"bigquery":    "backslash=yes strings=yes brackets=no dollars=no hash=yes spaced=no nested=no hints=no triple=yes slashes=no escapes=no names=yes",
	"spanner":     "backslash=yes strings=yes brackets=no dollars=no hash=yes spaced=no nested=no hints=no triple=yes slashes=no escapes=no names=yes",
}

const (
	// maxRead is how much may be read of a statement in all, its length for each way it can be read. Above it the statement counts as one that cannot be read.
	maxRead = 128 << 10
	// leastRead is what one reading counts for at least, so that a short statement is not read in countless ways either.
	leastRead = maxRead / 64
	// maxViews is how many MRNs are looked up for the names a plan does not have.
	maxViews = 1000
	// maxParts is how many parts the name of a table can have.
	maxParts = 32
)

// dialects are the plugins whose name is not that of their dialect. A plan's MRNs do not tell it, since an engine such as Trino names the tables of other systems.
var dialects = map[string]string{"mssql": "sql-server", "timescale": "postgresql"}

func dialectOf(plugin string) string {
	plugin = strings.ToLower(plugin)
	if d := dialects[plugin]; d != "" {
		return d
	}
	return plugin
}

// readings are the ways a statement can be read, only those that make a difference to it.
func readings(statement, dialect string) []reading {
	out := []reading{{}}
	or := func(name string, differs bool, set func(*reading)) {
		if !differs || strings.Contains(settled[dialect], name+"=no") {
			return
		}
		if !strings.Contains(settled[dialect], name+"=yes") {
			for _, r := range out {
				set(&r)
				out = append(out, r)
			}
			return
		}
		for i := range out {
			set(&out[i])
		}
	}
	has := func(s string) bool { return strings.Contains(statement, s) }
	or("backslash", has(`\`), func(r *reading) { r.backslash = true })
	or("strings", has(`"`), func(r *reading) { r.strings = true })
	or("brackets", has("["), func(r *reading) { r.brackets = true })
	or("dollars", strings.Count(statement, "$") > 1, func(r *reading) { r.dollars = true })
	or("hash", has("#"), func(r *reading) { r.hash = true })
	or("spaced", has("--"), func(r *reading) { r.spaced = true })
	or("nested", strings.Count(statement, "/*") > 1, func(r *reading) { r.nested = true })
	or("hints", has("/*!") || has("/*M!"), func(r *reading) { r.hints = true })
	or("triple", has(`"""`) || has("'''"), func(r *reading) { r.triple = true })
	or("slashes", has("//"), func(r *reading) { r.slashes = true })
	or("escapes", has(`\`) && (has("e'") || has("E'")), func(r *reading) { r.escapes = true })
	or("names", has(`\`) && strings.ContainsAny(statement, "\"`"), func(r *reading) { r.names = true })
	or("wide", strings.ContainsFunc(statement, wideBlank), func(r *reading) { r.wide = true })
	or("returns", strings.Count(statement, "\r") > strings.Count(statement, "\r\n"), func(r *reading) { r.returns = true })
	return out
}

func wideBlank(c rune) bool {
	return c >= utf8.RuneSelf && unicode.IsSpace(c) || c == '\ufeff' || c == '\u200b'
}

func digit(c rune) bool { return c >= '0' && c <= '9' }

func wordRune(c rune) bool {
	return c >= utf8.RuneSelf || c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || digit(c)
}

// lowered is a word in small letters, or empty for one that means nothing here.
func lowered(s string) string {
	if len(s) > 32 || strings.ContainsFunc(s, func(c rune) bool { return c >= utf8.RuneSelf }) {
		return ""
	}
	return strings.ToLower(s)
}

// tokens splits a statement. ends is false when a string, a name or a comment has no end, which no database would run either, and sure is false when one can end elsewhere for some source.
func (r reading) tokens(s string) (toks []sqlToken, ends, sure bool) {
	out := make([]sqlToken, 0, len(s)/4)
	// escaped is set after a string in which a backslash escapes, because the string can go on after a line break
	joined, escaped := false, false
	add := func(t sqlToken, n int) {
		t.joined, joined, escaped = joined, true, false
		out = append(out, t)
		s = s[n:]
	}
	hinted := false
	for s != "" {
		c, size := utf8.DecodeRuneInString(s)
		switch {
		case c < utf8.RuneSelf && unicode.IsSpace(c) || c == 0 || r.wide && wideBlank(c):
			s, joined = s[size:], false
		case strings.HasPrefix(s, "--") && (!r.spaced || len(s) == 2 || s[2] <= ' '), r.hash && c == '#', r.slashes && strings.HasPrefix(s, "//"):
			end := strings.IndexByte(s, '\n')
			if r.returns {
				end = strings.IndexAny(s, "\r\n")
			}
			if end < 0 {
				end = len(s)
			}
			s, joined = s[end:], false
		case r.hints && (strings.HasPrefix(s, "/*!") || strings.HasPrefix(s, "/*M!")):
			s = strings.TrimLeft(s[strings.IndexByte(s, '!')+1:], "0123456789")
			hinted, joined = true, false
		case hinted && strings.HasPrefix(s, "*/"):
			s, hinted, joined = s[2:], false, false
		case strings.HasPrefix(s, "/*"):
			end := commentEnd(s, r.nested)
			if end < 0 {
				return nil, false, true
			}
			s, joined = s[end:], false
		case r.dollars && c == '$' && dollarTag(s) != "":
			tag := dollarTag(s)
			end := strings.Index(s[len(tag):], tag)
			if end < 0 {
				return nil, false, true
			}
			add(sqlToken{kind: sqlString}, end+2*len(tag))
		case c == '\'' || c == '"' || c == '`' || r.brackets && c == '[':
			kind, backslash := sqlName, r.names
			if c == '\'' || c == '"' && r.strings {
				kind, backslash = sqlString, r.backslash
			}
			goesOn := r.escapes && c == '\'' && (escaped || joined && len(out) > 0 && out[len(out)-1].is("e"))
			n, text := r.quoted(s, backslash || goesOn)
			if n == otherEnd || n > 0 && joined && len(out) > 0 && endsElsewhere(out[len(out)-1], s[:n]) {
				return nil, false, false
			}
			if n == noEnd {
				return nil, false, true
			}
			add(sqlToken{kind: kind, text: text, quote: s[0], open: c == '"'}, n)
			escaped = goesOn
		case digit(c), (c == '$' || unicode.Is(unicode.Sc, c)) && len(s) > size && digit(rune(s[size])):
			// What follows its digits is a word: some sources read 1JOIN as 1 and JOIN
			n := strings.IndexFunc(s[size:], func(c rune) bool { return !digit(c) && c != '.' }) + size
			if n < size {
				n = len(s)
			}
			add(sqlToken{kind: sqlNumber, text: s[:n]}, n)
		case wordRune(c):
			n := strings.IndexFunc(s, func(c rune) bool { return !wordRune(c) || r.wide && wideBlank(c) })
			if n < 0 {
				n = len(s)
			}
			add(sqlToken{kind: sqlWord, text: s[:n], low: lowered(s[:n])}, n)
		default:
			add(sqlToken{kind: sqlSymbol, text: s[:size]}, size)
		}
	}
	return out, !hinted, true
}

// noEnd and otherEnd are what quoted gives for a string that does not end, or may do so elsewhere for some source.
const noEnd, otherEnd = -1, -2

// endsElsewhere reports whether a string can end elsewhere than where it was read to, for the letters before it.
func endsElsewhere(before sqlToken, text string) bool {
	return before.is("q", "nq") || before.is("b", "r", "br", "rb") && strings.Contains(text, `\`+text[:1])
}

func commentEnd(s string, nested bool) int {
	depth := 1
	for i := 2; i+1 < len(s); i++ {
		switch {
		case s[i:i+2] == "*/":
			if depth--; depth == 0 {
				return i + 2
			}
			i++
		case nested && s[i:i+2] == "/*":
			depth++
			i++
		}
	}
	return -1
}

// dollarTag is the $tag$ at the start of s, or empty.
func dollarTag(s string) string {
	end := strings.IndexByte(s[1:], '$')
	if end < 0 || strings.ContainsFunc(s[1:end+1], func(c rune) bool { return !wordRune(c) }) || end > 0 && unicode.IsDigit(rune(s[1])) {
		return ""
	}
	return s[:end+2]
}

// quoted is the length of what the quote at the start of s holds, with its quotes, and the text in it, or noEnd or otherEnd.
func (r reading) quoted(s string, backslash bool) (int, string) {
	quote := s[:1]
	if quote == "[" {
		quote = "]"
	}
	if three := strings.Repeat(quote, 3); r.triple && quote != "]" && strings.HasPrefix(s, three) {
		end := strings.Index(s[3:], three)
		if end < 0 {
			return noEnd, ""
		}
		if backslash && strings.Contains(s[3:end+6], `\`+quote) {
			return otherEnd, ""
		}
		return end + 6, s[3 : end+3]
	}
	if end := strings.Index(s[1:], quote) + 1; end == 0 {
		return noEnd, ""
	} else if !strings.HasPrefix(s[end+1:], quote) && !(backslash && strings.Contains(s[:end], `\`)) {
		return end + 1, s[1:end]
	}
	var text strings.Builder
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '\\' && backslash && quote != "]":
			if i++; i < len(s) {
				text.WriteByte(s[i])
			}
		case s[i:i+1] != quote:
			text.WriteByte(s[i])
		case strings.HasPrefix(s[i+1:], quote):
			text.WriteByte(s[i])
			i++
		default:
			return i + 1, text.String()
		}
	}
	return noEnd, ""
}

// frame is what stands between one pair of brackets.
type frame struct {
	// query is set once this is a query and not an expression, and from while a comma lists another table.
	query, from bool
	// rows is set after VALUES, where a comma lists another row instead.
	rows bool
	// table is set where a table has to come next.
	table bool
	// with is set from WITH until the query it belongs to.
	with, recursive bool
	// names are the ones given in here, by WITH and to tables, which end with the brackets.
	names []string
	// cte is what the brackets around this frame are the query of, and itself is set where that can read its own rows after a UNION.
	cte    *sqlToken
	itself bool
}

var (
	// fromValues are functions in a table's place that only work on the values they are given.
	fromValues = []string{"unnest", "generate_series", "generate_subscripts", "generate_date_array", "generate_timestamp_array", "generate_array", "flatten", "explode", "explode_outer", "posexplode", "posexplode_outer", "inline", "range", "numbers", "values", "sequence", "json_table", "json_each", "json_tree", "json_array_elements", "json_array_elements_text", "jsonb_array_elements", "jsonb_array_elements_text", "jsonb_each", "jsonb_each_text", "json_object_keys", "jsonb_object_keys", "jsonb_to_recordset", "json_to_recordset", "openjson", "string_split", "split_to_table", "string_to_table", "regexp_split_to_table", "regexp_matches", "jsonb_path_query"}
	// selfNaming are the sources where a query in WITH may read its own rows after a UNION without the word RECURSIVE.
	selfNaming = []string{"sql-server", "sqlite", "oracle", "snowflake"}
	// inRows are those where a table's name before a dot means a column of its rows, which FROM can then list.
	inRows = []string{"bigquery", "spanner", "redshift"}
	// hidden are the words that would be missed if some source parted them from the number they stand behind.
	hidden = []string{"from", "join", "cross", "outer", "union", "except", "intersect", "minus"}
	// firstWords begin what is read here. Without one of them a statement is in no SQL, or does more than read.
	firstWords = []string{"select", "with", "from", "table", "values", "pivot", "unpivot", "summarize", "describe", "desc", "show", "explain"}
)

type nameScan struct {
	dialect string
	toks    []sqlToken
	frames  []*frame
	// given counts the names of all frames, and aliased is one of a table.
	given map[string]int
	// tables are the paths that stand where a table does. unknown is set where something else does, and wrong where only another reading of the statement can hold.
	tables         map[string][]sqlToken
	unknown, wrong bool
	// path and key are used again for each table
	path []sqlToken
	key  []byte
}

func (n *nameScan) at(i int) sqlToken {
	if i < 0 || i >= len(n.toks) {
		return sqlToken{kind: sqlSymbol}
	}
	return n.toks[i]
}

func (n *nameScan) top() *frame { return n.frames[len(n.frames)-1] }

func (n *nameScan) give(f *frame, name string) {
	f.names = append(f.names, name)
	n.given[name]++
}

// forget ends what the tables of a SELECT are called, which the next one does not know.
func (n *nameScan) forget(f *frame) {
	f.names = slices.DeleteFunc(f.names, func(name string) bool {
		if !strings.HasPrefix(name, "\x00") {
			return false
		}
		n.given[name]--
		return true
	})
}

// glued reports whether sources part the token at i from the word right behind it in different places, such as 1eFROM.
func (n *nameScan) glued(i int) bool {
	t, next := n.at(i), n.at(i+1)
	word := next.kind == sqlWord && next.joined
	// Outside quotes a backslash is only known from \N
	return t.kind == sqlNumber && word && slices.ContainsFunc(hidden, func(end string) bool { return strings.HasSuffix(strings.ToLower(next.text), end) }) || t.symbol(`\`) && !(word && next.is("n"))
}

// compared reports whether the FROM at i belongs to IS DISTINCT FROM or IS NOT DISTINCT FROM.
func (n *nameScan) compared(i int) bool {
	if !n.at(i - 1).is("distinct") {
		return false
	}
	if i -= 2; n.at(i).is("not") {
		i--
	}
	// A column can be called is, so something has to stand before it that it compares
	before := n.at(i - 1)
	return n.at(i).is("is") && (before.kind != sqlSymbol || before.symbol(")") || before.symbol("]") || before.symbol("?")) && !before.is("select", "all", "distinct", "as")
}

// keyword reports whether the word at i can be one, rather than a name after a dot or AS.
func (n *nameScan) keyword(i int) bool {
	before, after := n.at(i-1), n.at(i+1)
	if before.is("as") && n.at(i).is("from") {
		// A column can be called as, and one called from is followed by what no FROM is
		return !after.symbol(",") && !after.symbol(")") && !after.is("from")
	}
	if before.symbol(".") || before.is("as") && !n.top().with && !n.at(i-2).symbol(".") && !n.at(i-2).is("as") {
		return false
	}
	return !after.symbol(".") || n.at(i).is("from", "join", "straight_join")
}

// begins is the first token of a statement.
func begins(toks []sqlToken) sqlToken {
	for _, t := range toks {
		if !t.symbol("(") && !t.symbol(";") {
			return t
		}
	}
	return sqlToken{}
}

func (n *nameScan) read() {
	n.frames, n.given = []*frame{{}}, map[string]int{}
	starts := true
	for i := 0; i < len(n.toks); i++ {
		t, f := &n.toks[i], n.top()
		if starts && !t.symbol("(") && !t.symbol(";") {
			starts = false
			n.unknown = n.unknown || !t.is(firstWords...) || t.is("show", "describe", "desc")
		}
		n.unknown = n.unknown || n.glued(i)
		// A name after its rows ends VALUES
		f.rows = f.rows && (!t.named() || t.is("row"))
		switch {
		case t.symbol("(") || t.symbol("["):
			if f.table && t.text == "[" {
				n.wrong = true
			}
			inner := &frame{}
			if f.table && t.text == "(" {
				inner.query, inner.from, inner.table = true, true, true
				f.table = false
			}
			if f.with {
				inner.cte, inner.itself = n.nameBefore(i), f.recursive || slices.Contains(selfNaming, n.dialect)
			}
			n.frames = append(n.frames, inner)
		case t.symbol(")") || t.symbol("]"):
			n.unknown = n.unknown || f.table
			if len(n.frames) > 1 {
				n.frames = n.frames[:len(n.frames)-1]
				for _, name := range f.names {
					n.given[name]--
				}
				if f.cte != nil {
					n.give(n.top(), n.fold(*f.cte))
				}
			}
		case t.symbol(";"):
			n.unknown = n.unknown || f.table
			n.frames, n.given, starts = []*frame{{}}, map[string]int{}, true
		case t.symbol(",") && f.from:
			n.unknown = n.unknown || f.table
			f.table = !f.rows || !n.at(i+1).symbol("(") && !n.at(i+1).is("row")
		case t.low != "" && n.keyword(i) && n.clause(i):
		case f.table:
			i = n.table(i)
		}
	}
	n.unknown = n.unknown || n.top().table
}

// nameBefore is the name that WITH gives the brackets at i, or nil for an expression.
func (n *nameScan) nameBefore(i int) *sqlToken {
	i--
	for n.at(i).is("not", "materialized") {
		i--
	}
	if !n.at(i).is("as") {
		return nil
	}
	i--
	if n.at(i).symbol(")") {
		for i--; i > 0 && !n.at(i).symbol("("); i-- {
		}
		i--
	}
	if before := n.at(i - 1); !n.at(i).named() || !before.is("with", "recursive") && !before.symbol(",") {
		return nil
	}
	return &n.toks[i]
}

// clause takes a word that says what comes after it, and reports whether it was one. Which words are free to be the name of a table differs, so a word only ends the tables of a FROM where what follows it could not follow a name.
func (n *nameScan) clause(i int) bool {
	t, f := n.toks[i], n.top()
	before, after := n.at(i-1), n.at(i+1)
	// GROUP BY ALL and a column called name also stand before WITH ROLLUP and the like
	first := i == 0 || before.symbol("(") || before.symbol(";") || before.symbol(")") && f.with || before.is("union", "except", "intersect", "minus", "explain", "analyze") || before.is("all") && !n.at(i-2).is("by") ||
		before.is("distinct") && n.at(i-2).is("union", "except", "intersect") || before.is("name") && n.at(i-2).is("by") && !n.at(i-3).is("group")
	if f.table && t.is("by", "window", "limit", "settings", "for", "union") {
		return false
	}
	ends := false
	switch t.low {
	case "select":
		n.forget(f)
		f.query, f.from, f.table, f.with, f.rows = true, false, false, false, false
	case "with":
		// Inside a query it says something else, as in WITH ROLLUP and WITH TIES
		if !first && (f.query || f.from) || f.from && after.symbol("(") {
			return false
		}
		f.query, f.from, f.table, f.rows = true, false, false, false
		f.with, f.recursive = true, after.is("recursive")
	case "values":
		if !first && !f.table || !after.symbol("(") && !after.is("row") {
			return false
		}
		f.query, f.from, f.table, f.with, f.rows = true, true, false, false, true
	case "pivot", "unpivot", "summarize":
		if !first || after.symbol(")") || after.symbol(",") || f.from && after.symbol("(") {
			return false
		}
		f.query, f.from, f.table, f.with, f.rows = true, false, true, false, false
	case "table":
		if !after.named() || n.dialect == "clickhouse" && !first {
			return false
		}
		f.query, f.table, f.with = true, true, false
	case "delete", "insert", "merge", "update", "execute":
		n.unknown = n.unknown || first && after.named()
		return false
	case "from":
		trims := before.symbol("(") && n.at(i-2).is("trim", "ltrim", "rtrim")
		if trims || !f.query && !first && len(n.frames) > 1 || n.compared(i) {
			return true
		}
		f.query, f.from, f.table, f.with, f.rows = true, true, true, false, false
	case "join", "straight_join":
		// An index for joins has columns in its brackets
		if before.is("for") && n.at(i-2).is("index", "key") {
			return true
		}
		// ARRAY JOIN lists columns, unless array is the name of a table here
		if b := n.at(i - 2); n.dialect == "clickhouse" && before.is("array") && !b.is("from", "join", "as") && !b.symbol(",") && !b.symbol(".") {
			f.from, f.table = false, false
			return true
		}
		f.from, f.table, f.rows = true, true, false
	case "apply":
		if !before.is("cross", "outer") {
			return false
		}
		f.table = true
	case "view":
		if f.table || !before.is("lateral") {
			return false
		}
		f.from = false
	case "lateral", "only":
		return f.table
	case "union", "except", "intersect", "minus":
		n.forget(f)
		if t.low != "union" {
			return false
		}
		if f.cte != nil && f.itself {
			n.give(f, n.fold(*f.cte))
		}
	case "by":
		ends = before.is("group", "order", "siblings", "sort", "cluster", "distribute") && n.keyword(i-1) && !(n.at(i-2).is("for") && n.at(i-3).is("index", "key"))
	case "window":
		ends = after.named() && n.at(i+2).is("as")
	case "limit":
		ends = after.kind == sqlNumber || after.symbol("?") || after.symbol(":") || after.symbol("@")
	case "settings":
		ends = after.named() && n.at(i+2).symbol("=")
	case "for":
		ends = after.is("update", "share", "key", "xml", "json", "browse") || after.is("no") && n.at(i+2).is("key")
	default:
		return false
	}
	f.from = f.from && !ends
	return true
}

// table reads what stands in a table's place from i and returns where it ends.
func (n *nameScan) table(i int) int {
	f := n.top()
	f.table = false
	if t := n.at(i); !t.named() {
		n.wrong = n.wrong || t.open
		n.unknown = n.unknown || !t.open
		return i
	}
	n.path = append(n.path[:0], n.at(i))
	path := n.path
	for parts := 0; ; parts++ {
		if parts > maxParts {
			n.unknown = true
			return i
		}
		next, after := n.at(i+1), n.at(i+2)
		switch {
		case next.symbol(".") && after.symbol(".") && n.at(i+3).named():
			path = append(path, sqlToken{}, n.at(i+3))
			i += 3
			continue
		case next.symbol(".") && (after.kind == sqlString && after.open || after.symbol("[")):
			n.wrong = true
			return i + 1
		case next.symbol(".") && after.named():
			path = append(path, after)
			i += 2
			continue
		case next.symbol("-") && next.joined && after.joined && (after.named() || after.kind == sqlNumber):
			path[len(path)-1].text += "-" + after.text
			i += 2
			continue
		case n.at(i).kind == sqlNumber && next.kind == sqlWord && next.joined:
			path[len(path)-1].text += next.text
			i++
			continue
		}
		break
	}
	if next := n.at(i + 1); next.symbol("#") && next.joined || next.symbol("@") && !n.sameTable(i+2) || next.symbol(":") {
		// The name goes on, belongs to another database or is what the table after it is called
		n.unknown = true
		return i
	}
	last := path[len(path)-1]
	called := n.at(i+1).symbol("(") && !(n.dialect == "sql-server" && n.at(i+2).is("nolock"))
	rows := slices.Contains(inRows, n.dialect)
	switch {
	case called && len(path) == 1 && last.is(fromValues...):
	case called && last.is("table") && len(path) == 1:
		// TABLE(f(x)) is what its function gives
		if !n.at(i + 2).is(fromValues...) {
			n.unknown = true
		}
	case len(path) == 1 && n.given[n.fold(last)] > 0:
	case len(path) > 1 && rows && n.given[aliased(path[0])] > 0:
	default:
		n.key = n.key[:0]
		for _, t := range path {
			n.key = append(append(n.key, strings.ToLower(t.text)...), 0)
		}
		if n.tables[string(n.key)] == nil {
			n.tables[string(n.key)] = slices.Clone(path)
		}
	}
	n.path = path
	if !rows {
		return i
	}
	n.give(f, aliased(last))
	alias := n.at(i + 1)
	if alias.is("as") {
		alias = n.at(i + 2)
	}
	if alias.named() {
		n.give(f, aliased(alias))
	}
	return i
}

// sameTable reports whether what stands at i, behind a table's name and an @, says how to read that table: its index or its version.
func (n *nameScan) sameTable(i int) bool {
	switch t := n.at(i); n.dialect {
	case "cockroachdb":
		return true
	case "spanner":
		return t.symbol("{")
	case "databricks":
		return strings.HasPrefix(t.low, "v") && strings.Trim(t.low[1:], "0123456789") == ""
	}
	return false
}

// aliased is what a table is called by, which no name that fold gives begins as.
func aliased(t sqlToken) string { return "\x00" + strings.ToLower(t.text) }

// fold gives two names one spelling where they are one to the source. In other capitals or quotes it is the same name to some sources and that of a table to others.
func (n *nameScan) fold(t sqlToken) string {
	switch n.dialect {
	case "postgresql", "cockroachdb", "redshift", "risingwave":
		if t.kind == sqlWord {
			return strings.ToLower(t.text)
		}
		return t.text
	case "snowflake", "oracle":
		if t.kind == sqlWord {
			return strings.ToUpper(t.text)
		}
		return t.text
	case "mysql", "mariadb", "clickhouse", "sql-server":
		return t.text
	case "duckdb", "sqlite", "bigquery", "spanner", "trino", "databricks":
		return strings.ToLower(t.text)
	}
	return string(rune(t.quote)) + t.text
}

// notNamed gives the tables a statement names that are not among the planned MRNs, each as the MRNs it would have if it were a view beside one of them. sure is false when the statement has something in a table's place that is no name, is too much to read or was not read to its end.
func notNamed(ctx context.Context, dialect, statement string, planned []string) (missing [][]string, sure bool) {
	defer func() {
		if problem := recover(); problem != nil {
			log.Error().Interface("problem", problem).Msg("Could not read a statement for its names; it needs access to the whole source")
			missing, sure = nil, false
		}
	}()
	if len(statement) > maxRead {
		return nil, false
	}
	ways := readings(statement, dialect)
	if len(ways)*max(len(statement), leastRead) > maxRead {
		return nil, false
	}
	var parsed []mrn.MRN
	// ends holds every way to name a planned table, from its last part to its whole path
	ends := map[string]bool{}
	for _, id := range planned {
		m, err := mrn.ParseMRN(id)
		if err != nil {
			// A plugin may write the path with slashes, which is no MRN of ours but still names the table
			parts := strings.SplitN(strings.ToLower(strings.TrimPrefix(id, mrn.Prefix)), "/", 3)
			if len(parts) < 3 {
				continue
			}
			m = mrn.MRN{Kind: mrn.KindAsset, Type: parts[0], Provider: parts[1], Name: parts[2]}
		}
		parsed = append(parsed, m)
		path := pathOf(m)
		for i := range path {
			ends[strings.Join(path[i:], "\x00")] = true
		}
	}
	understood := false
	seen := map[string]bool{}
	views := 0
	for _, r := range ways {
		if ctx.Err() != nil {
			return nil, false
		}
		toks, closed, certain := r.tokens(statement)
		if !certain || !closed && r.hints {
			// Without an end some of its comments may run and others not
			return nil, false
		}
		if !closed {
			continue
		}
		if settled[dialect] == "" && !begins(toks).is(firstWords...) {
			understood = true
			continue
		}
		n := &nameScan{dialect: dialect, toks: toks, tables: map[string][]sqlToken{}}
		n.read()
		if n.wrong {
			continue
		}
		if n.unknown {
			return nil, false
		}
		understood = true
		for key, path := range n.tables {
			if seen[key] {
				continue
			}
			seen[key] = true
			names := namesOf(path)
			if slices.ContainsFunc(names, func(name []string) bool {
				return ends[strings.Join(mrn.Asset("", "", name...).Path(), "\x00")]
			}) {
				continue
			}
			beside := viewsBeside(parsed, names)
			if views += len(beside); len(beside) == 0 || views > maxViews {
				return nil, false
			}
			missing = append(missing, beside)
		}
	}
	return missing, understood
}

// namesOf is a path's parts in small letters. In one pair of quotes a dot can part two names or belong to one.
func namesOf(path []sqlToken) [][]string {
	var whole, split []string
	for _, t := range path {
		if t.text == "" {
			// Two dots leave out the schema, so only the name itself tells
			whole, split = nil, nil
			continue
		}
		whole = append(whole, strings.ToLower(t.text))
		split = append(split, strings.Split(strings.ToLower(t.text), ".")...)
	}
	if len(whole) == len(split) {
		return [][]string{whole}
	}
	return [][]string{whole, split}
}

// pathOf is the path of an MRN, which some plugins write with slashes.
func pathOf(m mrn.MRN) []string {
	if strings.Contains(m.Name, "/") {
		return strings.Split(m.Name, "/")
	}
	return m.Path()
}

// viewsBeside gives the MRNs a name has as a view, with the parts it leaves out taken from the planned tables.
func viewsBeside(planned []mrn.MRN, names [][]string) []string {
	var out []string
	seen := map[string]bool{}
	for _, m := range planned {
		for i, name := range names {
			path := pathOf(m)
			if len(name) > len(path) {
				continue
			}
			before := path[:len(path)-len(name)]
			if key := string(rune(i)) + m.ProviderSegment() + "\x00" + strings.Join(before, "\x00"); seen[key] {
				continue
			} else {
				seen[key] = true
			}
			path = append(slices.Clone(before), name...)
			for _, kind := range []string{"View", "Materialized View"} {
				out = append(out, mrn.Asset(kind, m.ProviderSegment(), path...).String())
			}
		}
	}
	return out
}

// leavesOut reports whether a statement names a table the plan does not, or may. A name catalogued as a view is let through, because a plan names the tables under it instead, and which those are only the plugin can say.
func (s *service) leavesOut(ctx context.Context, dialect, statement string, planned []string) bool {
	missing, sure := notNamed(ctx, dialect, statement, planned)
	if !sure {
		return true
	}
	if len(missing) == 0 {
		return false
	}
	views, err := s.assets.GetByMRNs(ctx, slices.Concat(missing...))
	if err != nil {
		log.Warn().Err(err).Msg("Could not look up the names of a statement; it needs access to the whole source")
		return true
	}
	return slices.ContainsFunc(missing, func(ids []string) bool {
		return !slices.ContainsFunc(ids, func(id string) bool { return views[id] != nil })
	})
}
