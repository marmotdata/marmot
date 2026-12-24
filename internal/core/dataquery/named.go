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
	// raw is a name as written, with its quotes.
	raw string
	// open is set for a string in double quotes, which some dialects read as a name.
	open bool
	// joined is set when nothing stands between this and the token before.
	joined bool
}

func (t sqlToken) is(words ...string) bool {
	return t.kind == sqlWord && slices.ContainsFunc(words, func(w string) bool { return strings.EqualFold(w, t.text) })
}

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
}

// settled is what holds for a source whichever way it is set up, by the names in readings. What is not here is read both ways.
var settled = map[string]string{
	"postgresql":  "strings=no brackets=no dollars=yes hash=no spaced=no nested=yes hints=no triple=no slashes=no",
	"cockroachdb": "strings=no brackets=no dollars=yes hash=no spaced=no nested=yes hints=no triple=no slashes=no",
	"redshift":    "strings=no brackets=no dollars=yes hash=no spaced=no nested=yes hints=no triple=no slashes=no",
	"risingwave":  "strings=no brackets=no dollars=yes hash=no spaced=no nested=yes hints=no triple=no slashes=no",
	"duckdb":      "strings=no brackets=no dollars=yes hash=no spaced=no hints=no triple=no slashes=no",
	"mysql":       "brackets=no hash=yes spaced=yes nested=no triple=no slashes=no",
	"mariadb":     "brackets=no hash=yes spaced=yes nested=no triple=no slashes=no",
	"sql-server":  "backslash=no brackets=yes dollars=no hash=no spaced=no nested=yes hints=no triple=no slashes=no",
	"sqlite":      "backslash=no brackets=yes dollars=no hash=no spaced=no nested=no hints=no triple=no slashes=no",
	"clickhouse":  "backslash=yes strings=no brackets=no spaced=no hints=no triple=no slashes=no",
	"snowflake":   "backslash=yes strings=no brackets=no dollars=yes hash=no spaced=no nested=no hints=no triple=no slashes=yes",
	"bigquery":    "backslash=yes strings=yes brackets=no dollars=no hash=yes spaced=no nested=no hints=no triple=yes slashes=no",
	"spanner":     "backslash=yes strings=yes brackets=no dollars=no hash=yes spaced=no nested=no hints=no triple=yes slashes=no",
}

// maxReadings is how many ways a statement may be read before it counts as one that cannot.
const maxReadings = 64

// readings are the ways a statement can be read, only those that make a difference to it.
func readings(statement, provider string) []reading {
	out := []reading{{}}
	or := func(name string, differs bool, set func(*reading)) {
		if !differs || strings.Contains(settled[provider], name+"=no") {
			return
		}
		if !strings.Contains(settled[provider], name+"=yes") {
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
	return out
}

func wordRune(c rune) bool {
	return c == '_' || c == '$' || unicode.IsLetter(c) || unicode.IsDigit(c) || unicode.Is(unicode.Mn, c)
}

// tokens splits a statement, or reports false when a string, a name or a comment has no end, which no database would run either.
func (r reading) tokens(s string) ([]sqlToken, bool) {
	var out []sqlToken
	joined := false
	add := func(t sqlToken, n int) {
		t.joined, joined = joined, true
		out = append(out, t)
		s = s[n:]
	}
	hinted := false
	for s != "" {
		c, size := utf8.DecodeRuneInString(s)
		switch {
		case unicode.IsSpace(c) || c == '\ufeff' || c == '\u200b' || c == 0:
			s, joined = s[size:], false
		case strings.HasPrefix(s, "--") && (!r.spaced || len(s) == 2 || s[2] <= ' '), r.hash && c == '#', r.slashes && strings.HasPrefix(s, "//"):
			end := strings.IndexByte(s, '\n')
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
				return nil, false
			}
			s, joined = s[end:], false
		case r.dollars && c == '$' && dollarTag(s) != "":
			tag := dollarTag(s)
			end := strings.Index(s[len(tag):], tag)
			if end < 0 {
				return nil, false
			}
			add(sqlToken{kind: sqlString}, end+2*len(tag))
		case c == '\'' || c == '"' || c == '`' || r.brackets && c == '[':
			n, text := r.quoted(s)
			if n < 0 {
				return nil, false
			}
			kind := sqlName
			if c == '\'' || c == '"' && r.strings {
				kind = sqlString
			}
			add(sqlToken{kind: kind, text: text, raw: s[:n], open: c == '"'}, n)
		case unicode.IsDigit(c):
			n := strings.IndexFunc(s, func(c rune) bool { return !wordRune(c) && c != '.' })
			if n < 0 {
				n = len(s)
			}
			add(sqlToken{kind: sqlNumber, text: s[:n]}, n)
		case wordRune(c):
			n := strings.IndexFunc(s, func(c rune) bool { return !wordRune(c) })
			if n < 0 {
				n = len(s)
			}
			add(sqlToken{kind: sqlWord, text: s[:n], raw: s[:n]}, n)
		default:
			add(sqlToken{kind: sqlSymbol, text: s[:size]}, size)
		}
	}
	return out, !hinted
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

// quoted is the length of what the quote at the start of s holds, with its quotes, and the text in it, or -1 without an end.
func (r reading) quoted(s string) (int, string) {
	quote := s[:1]
	if quote == "[" {
		quote = "]"
	}
	if three := strings.Repeat(quote, 3); r.triple && quote != "]" && strings.HasPrefix(s, three) {
		if end := strings.Index(s[3:], three); end >= 0 {
			return end + 6, s[3 : end+3]
		}
		return -1, ""
	}
	var text strings.Builder
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '\\' && r.backslash && quote != "]":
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
	return -1, ""
}

// frame is what stands between one pair of brackets.
type frame struct {
	// query is set once this is a query and not an expression, and from while the tables of a FROM are being listed.
	query, from bool
	// union is set after a UNION.
	union bool
	// table is set where a table has to come next.
	table bool
	// with is set from WITH until the query it belongs to.
	with, recursive bool
	ctes            []sqlToken
	aliases         []string
	// cte is what the brackets around this frame are the query of.
	cte *sqlToken
}

var (
	// afterFrom end the tables of a FROM.
	afterFrom = []string{"where", "prewhere", "group", "order", "having", "limit", "offset", "window", "qualify", "fetch", "for", "connect", "start", "settings", "format", "option", "union", "intersect", "except", "minus"}
	// fromValues are functions in a table's place that only work on the values they are given.
	fromValues = []string{"unnest", "generate_series", "generate_subscripts", "generate_date_array", "generate_timestamp_array", "generate_array", "flatten", "explode", "explode_outer", "posexplode", "posexplode_outer", "inline", "range", "numbers", "values", "sequence", "json_table", "json_each", "json_tree", "json_array_elements", "json_array_elements_text", "jsonb_array_elements", "jsonb_array_elements_text", "jsonb_each", "jsonb_each_text", "json_object_keys", "jsonb_object_keys", "jsonb_to_recordset", "json_to_recordset", "openjson", "string_split", "split_to_table", "string_to_table", "regexp_split_to_table", "regexp_matches", "jsonb_path_query"}
	// selfNaming are the sources where a query in WITH may read its own rows after a UNION without the word RECURSIVE.
	selfNaming = []string{"sql-server", "sqlite", "oracle", "snowflake"}
	// inRows are those where a table's name before a dot means a column of its rows, which FROM can then list.
	inRows = []string{"bigquery", "spanner", "redshift"}
	// firstWords begin what is read here. Without one of them a statement is in no SQL.
	firstWords = []string{"select", "with", "from", "table", "values", "pivot", "unpivot", "summarize", "describe", "desc", "show", "explain"}
)

type nameScan struct {
	provider string
	toks     []sqlToken
	frames   []*frame
	// tables are the paths that stand where a table does. unknown is set where something else does, and wrong where only another reading of the statement can hold.
	tables         [][]sqlToken
	unknown, wrong bool
}

func (n *nameScan) at(i int) sqlToken {
	if i < 0 || i >= len(n.toks) {
		return sqlToken{kind: sqlSymbol}
	}
	return n.toks[i]
}

func (n *nameScan) top() *frame { return n.frames[len(n.frames)-1] }

// keyword reports whether the word at i can be one, rather than a name after a dot or AS or the value of a comparison.
func (n *nameScan) keyword(i int) bool {
	before, after := n.at(i-1), n.at(i+1)
	if before.symbol(".") || after.symbol(".") || before.is("as") && !n.top().with {
		return false
	}
	return true
}

// column reports whether the word at i is compared or put together with something, as a column is.
func (n *nameScan) column(i int) bool {
	before, after := n.at(i-1), n.at(i+1)
	return before.is("on", "and", "or", "not") || before.kind == sqlSymbol && strings.ContainsAny(before.text, "=<>+-/%|,") ||
		after.kind == sqlSymbol && strings.ContainsAny(after.text, "=<>+/%|,)") || after.is("is", "in", "like", "between", "and", "or")
}

func (n *nameScan) read() {
	n.frames = []*frame{{}}
	for i := 0; i < len(n.toks); i++ {
		t, f := n.toks[i], n.top()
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
				inner.cte = n.nameBefore(i)
				if inner.cte != nil && f.recursive {
					f.ctes = append(f.ctes, *inner.cte)
				}
			}
			n.frames = append(n.frames, inner)
		case t.symbol(")") || t.symbol("]"):
			if f.table {
				n.unknown = true
			}
			if len(n.frames) > 1 {
				n.frames = n.frames[:len(n.frames)-1]
				if f.cte != nil {
					n.top().ctes = append(n.top().ctes, *f.cte)
				}
			}
		case t.symbol(";"):
			n.frames = []*frame{{}}
		case t.symbol(",") && f.from:
			f.table = true
		case t.kind == sqlWord && n.keyword(i) && n.clause(i):
		case f.table:
			i = n.table(i)
		}
	}
	if n.top().table {
		n.unknown = true
	}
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

// clause takes a word that says what comes after it, and reports whether it was one.
func (n *nameScan) clause(i int) bool {
	t, f := n.toks[i], n.top()
	before := n.at(i - 1)
	begins := i == 0 || before.symbol("(") || before.symbol(";") || before.symbol(")") && f.with || before.is("all", "union", "except", "intersect", "minus", "explain", "analyze")
	switch {
	case t.is("select"):
		f.query, f.from, f.table, f.with = true, false, false, false
	case t.is("with") && (!f.from || before.symbol("(")):
		f.query, f.from, f.table = true, false, false
		f.with, f.recursive = true, n.at(i+1).is("recursive")
	case t.is("values") && (begins || f.table):
		f.from, f.table = false, false
	case (begins || t.is("table") && before.is("distinct") && !f.from) && t.is("table", "from", "pivot", "unpivot", "summarize") && !(t.is("table") && n.at(i+1).symbol("(")) && (i == 0 || !before.symbol("(") || n.at(i-2).kind != sqlWord || !n.at(i-2).is("trim", "ltrim", "rtrim")):
		f.query, f.from, f.table, f.with = true, true, true, false
	case t.is("from"):
		if !f.query || before.is("distinct") && n.at(i-2).is("is", "not") {
			return true
		}
		f.from, f.table, f.with = true, true, false
	case t.is("join", "straight_join") && f.query && f.from && !before.is("for") && !n.column(i):
		// ARRAY JOIN lists columns, unless array is the name of a table here
		if a := i - 1; n.provider == "clickhouse" && (n.at(a).is("array") && !n.at(a-1).is("from", "join") && !n.at(a-1).symbol(",") || n.at(a-1).is("array")) {
			f.from, f.table = false, false
			return true
		}
		f.table = true
	case t.is("apply") && f.from && before.is("cross", "outer"):
		f.table = true
	case t.is("view") && f.from && before.is("lateral"):
		f.from, f.table = false, false
	case t.is("lateral", "only") && f.table:
	case t.is(afterFrom...) && (f.from && !f.table || t.is("union")) && !n.column(i):
		f.from, f.union = false, f.union || t.is("union")
	default:
		return false
	}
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
	path := []sqlToken{n.at(i)}
	for {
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
		}
		break
	}
	last := path[len(path)-1]
	called := n.at(i+1).symbol("(") && !(n.provider == "sql-server" && n.at(i+2).is("nolock"))
	switch {
	case called && len(path) == 1 && last.is(fromValues...):
	case called && last.is("table") && len(path) == 1:
		// TABLE(f(x)) is what its function gives
		if !n.at(i + 2).is(fromValues...) {
			n.unknown = true
		}
	case len(path) == 1 && n.given(last):
	case len(path) > 1 && slices.Contains(inRows, n.provider) && n.aliased(path[0].text):
	default:
		n.tables = append(n.tables, path)
	}
	f.aliases = append(f.aliases, last.text)
	alias := n.at(i + 1)
	if alias.is("as") {
		alias = n.at(i + 2)
	}
	if alias.named() {
		f.aliases = append(f.aliases, alias.text)
	}
	return i
}

// given reports whether WITH gave a name to a query.
func (n *nameScan) given(name sqlToken) bool {
	return slices.ContainsFunc(n.frames, func(f *frame) bool {
		return f.cte != nil && f.union && slices.Contains(selfNaming, n.provider) && n.same(*f.cte, name) ||
			slices.ContainsFunc(f.ctes, func(c sqlToken) bool { return n.same(c, name) })
	})
}

// same reports whether two names are one to the source. In other capitals or quotes it is the same name to some sources and that of a table to others.
func (n *nameScan) same(a, b sqlToken) bool {
	fold := func(t sqlToken) string { return t.raw }
	switch n.provider {
	case "postgresql", "cockroachdb", "redshift", "risingwave":
		fold = func(t sqlToken) string {
			if t.kind == sqlWord {
				return strings.ToLower(t.text)
			}
			return t.text
		}
	case "snowflake", "oracle":
		fold = func(t sqlToken) string {
			if t.kind == sqlWord {
				return strings.ToUpper(t.text)
			}
			return t.text
		}
	case "mysql", "mariadb", "clickhouse", "sql-server":
		fold = func(t sqlToken) string { return t.text }
	case "duckdb", "sqlite", "bigquery", "spanner", "trino", "databricks":
		fold = func(t sqlToken) string { return strings.ToLower(t.text) }
	}
	return fold(a) == fold(b)
}

func (n *nameScan) aliased(name string) bool {
	return slices.ContainsFunc(n.frames, func(f *frame) bool {
		return slices.ContainsFunc(f.aliases, func(a string) bool { return strings.EqualFold(a, name) })
	})
}

// notNamed gives the tables a statement names that are not among the planned MRNs, each as the MRNs it would have if it were a view beside one of them. sure is false when the statement has something in a table's place that is no name.
func notNamed(statement string, planned []string) (missing [][]string, sure bool) {
	var parsed []mrn.MRN
	provider := ""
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
		provider = strings.ToLower(m.Provider)
	}
	understood := false
	seen := map[string]bool{}
	ways := readings(statement, provider)
	if len(ways) > maxReadings {
		return nil, false
	}
	for _, r := range ways {
		toks, ok := r.tokens(statement)
		if !ok {
			continue
		}
		first := 0
		for first < len(toks) && toks[first].symbol("(") {
			first++
		}
		if first == len(toks) || !toks[first].is(firstWords...) {
			understood = true
			continue
		}
		n := &nameScan{provider: provider, toks: toks}
		n.read()
		if n.wrong {
			continue
		}
		if n.unknown || toks[first].is("show", "describe", "desc") {
			return nil, false
		}
		understood = true
		for _, path := range n.tables {
			names := namesOf(path)
			if slices.ContainsFunc(parsed, func(m mrn.MRN) bool {
				return slices.ContainsFunc(names, func(name []string) bool { return endsWith(pathOf(m), name) })
			}) {
				continue
			}
			views := viewsBeside(parsed, names)
			if key := strings.Join(views, " "); !seen[key] {
				seen[key] = true
				missing = append(missing, views)
			}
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

func endsWith(path, name []string) bool {
	if len(name) > len(path) {
		return false
	}
	return slices.Equal(path[len(path)-len(name):], mrn.Asset("", "", name...).Path())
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
	for _, m := range planned {
		for _, name := range names {
			path := pathOf(m)
			if len(name) > len(path) {
				continue
			}
			path = append(path[:len(path)-len(name):len(path)-len(name)], name...)
			for _, kind := range []string{"View", "Materialized View"} {
				if id := mrn.Asset(kind, m.ProviderSegment(), path...).String(); !slices.Contains(out, id) {
					out = append(out, id)
				}
			}
		}
	}
	return out
}

// leavesOut reports whether a statement names a table the plan does not. A name catalogued as a view is let through, because a plan names the tables under it instead, and which those are only the plugin can say.
func (s *service) leavesOut(ctx context.Context, statement string, planned []string) bool {
	missing, sure := notNamed(statement, planned)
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
