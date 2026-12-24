package assistant

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A query can run without error and still ask the wrong thing, so the server reads the statement for what it filters on (querychecks.go). This is not a SQL parser: it reads the parts that are written the same in every dialect, and marks as unknown, or gives up on, anything it is not sure of, since a note about a statement it misread would do more harm than none.

type tokenKind int

const (
	tokWord tokenKind = iota
	tokQuoted
	tokString
	tokNumber
	tokSymbol
)

// sqlToken is one piece of a statement. text is a word or symbol as written, or what is between a string's or name's quotes.
type sqlToken struct {
	kind tokenKind
	text string
}

// is reports whether a token is one of these keywords or symbols.
func (t sqlToken) is(words ...string) bool {
	return (t.kind == tokWord || t.kind == tokSymbol) && slices.ContainsFunc(words, func(w string) bool { return strings.EqualFold(w, t.text) })
}

// named reports whether a token can be a name.
func (t sqlToken) named() bool { return t.kind == tokWord || t.kind == tokQuoted }

// sqlTokens splits a statement into tokens without its comments, or gives false when it holds something read differently from one dialect to the next, such as a backslash in a string.
func sqlTokens(s string) ([]sqlToken, bool) {
	var out []sqlToken
	for i := 0; i < len(s); {
		c := s[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case strings.HasPrefix(s[i:], "--"):
			end := strings.IndexByte(s[i:], '\n')
			if end < 0 {
				return out, true
			}
			i += end
		case strings.HasPrefix(s[i:], "/*"):
			end := strings.Index(s[i:], "*/")
			if end < 0 {
				return nil, false
			}
			i += end + 2
		case c == '\'' || c == '"' || c == '`' || c == '[':
			text, n, ok := quotedPart(s[i:])
			if !ok {
				return nil, false
			}
			kind := tokQuoted
			if c == '\'' {
				kind = tokString
				// E'..' and r'..' change what the string means
				if i > 0 && len(out) > 0 && out[len(out)-1].kind == tokWord && !strings.ContainsRune(" \t\r\n", rune(s[i-1])) {
					return nil, false
				}
			}
			out = append(out, sqlToken{kind, text})
			i += n
		case c >= '0' && c <= '9' || c == '.' && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9':
			j := i
			for j < len(s) && (s[j] >= '0' && s[j] <= '9' || s[j] == '.' || s[j] == '_' || s[j] >= 'a' && s[j] <= 'z' || s[j] >= 'A' && s[j] <= 'Z') {
				j++
			}
			out = append(out, sqlToken{tokNumber, s[i:j]})
			i = j
		default:
			r, size := utf8.DecodeRuneInString(s[i:])
			if r == '_' || unicode.IsLetter(r) {
				j := i
				for j < len(s) {
					r, size := utf8.DecodeRuneInString(s[j:])
					if r != '_' && r != '$' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
						break
					}
					j += size
				}
				out = append(out, sqlToken{tokWord, s[i:j]})
				i = j
				continue
			}
			if strings.ContainsRune("$#{\\", r) {
				return nil, false
			}
			for _, sym := range []string{"::", "<=", ">=", "<>", "!=", "||", "->>", "->", s[i : i+size]} {
				if strings.HasPrefix(s[i:], sym) {
					out = append(out, sqlToken{tokSymbol, sym})
					i += len(sym)
					break
				}
			}
		}
	}
	return out, true
}

// quotedPart reads what a statement has between a quote and its end, where a doubled quote stands for one, and how long it was.
func quotedPart(s string) (string, int, bool) {
	open, end := s[0], s[0]
	if open == '[' {
		end = ']'
	}
	var b strings.Builder
	for i := 1; i < len(s); i++ {
		switch {
		case s[i] == '\\':
			return "", 0, false
		case s[i] != end:
			b.WriteByte(s[i])
		case i+1 < len(s) && s[i+1] == end:
			b.WriteByte(end)
			i++
		default:
			return b.String(), i + 1, true
		}
	}
	return "", 0, false
}

// columnRef is a column as a statement names it, with the table or alias before it when it gives one.
type columnRef struct{ table, name string }

// tableRef is a table a statement reads: its name as written, and its alias, which is the table's own name when it has none.
type tableRef struct {
	name, alias string
	// matchedOn is, for a table a LEFT JOIN adds, the columns the join is on, joined with spaces: a row where one of them has no value is a row with no match in it. It is empty for any other.
	matchedOn string
	// optional is set when a join keeps rows without one of the table's, so any of its columns may have no value
	optional bool
}

// short is the table's name without its schema.
func (t tableRef) short() string {
	return t.name[strings.LastIndex(t.name, ".")+1:]
}

// selectItem is one column of a select's result: the plain column it is, when it is one, the name the statement gives it, when it gives one, and whether it counts rows.
type selectItem struct {
	column    *columnRef
	alias     string
	countsAll bool
	// noneIsZero is set for a count or a sum with nothing taken from it, which are 0 when no row was found; not every source gives a sum of none as NULL
	noneIsZero bool
	// words are what the statement writes for it, without its alias
	words []sqlToken
}

// sqlSelect is one SELECT of a statement.
type sqlSelect struct {
	tables []tableRef
	items  []sqlToken
	// columns is what each item of the list is, or nil when the list holds a *, whose columns are the table's.
	columns []selectItem
	star    bool
	where   *condition
	// from, filter and group are what was written after its FROM, WHERE and GROUP, for what is not read into the fields here
	from, filter, group []sqlToken
	// listed are the conditions its list holds, of each CASE WHEN, FILTER and countIf
	listed  []*condition
	groups  []columnRef
	grouped bool
	// limited is set by a LIMIT, TOP or FETCH, having by a HAVING or QUALIFY
	limited, having, distinct bool
	// nested is set when it reads from a select of its own rather than from tables only
	nested bool
	// partial is set when its list or its joins hold conditions this did not read, and joinsPartial when its rows are narrowed by more than its filter and its figures: by a join, or to one of each kind
	partial, joinsPartial bool
}

// condition is a filter: an AND or OR of others, a NOT of one, a test of one column or something this does not read.
type condition struct {
	op   string // and, or, not, test or unknown
	kids []*condition
	test columnTest
	// words are what an unknown holds
	words []sqlToken
}

// columnTest compares a column with values a statement writes out.
type columnTest struct {
	column columnRef
	// through is the function the column is read through that keeps its meaning: lower, upper or day, or empty
	through string
	// op is =, <>, <, <=, >, >=, in, not in, between, not between, like, not like, null, not null, true or false
	op     string
	values []sqlValue
	// anyCase is set for an ILIKE
	anyCase bool
}

// sqlValue is a value a statement writes out.
type sqlValue struct {
	text string
	kind tokenKind
}

// readSQL reads a statement's selects, the outermost first, or gives false when it is not one this can read.
func readSQL(statement string) ([]*sqlSelect, bool) {
	tokens, ok := sqlTokens(statement)
	if !ok || len(tokens) == 0 || !balanced(tokens) {
		return nil, false
	}
	for len(tokens) > 0 && tokens[len(tokens)-1].is(";") {
		tokens = tokens[:len(tokens)-1]
	}
	if slices.ContainsFunc(tokens, func(t sqlToken) bool { return t.is(";") }) {
		return nil, false
	}
	var out []*sqlSelect
	readSelects(tokens, &out)
	return out, len(out) > 0
}

func balanced(tokens []sqlToken) bool {
	depth := 0
	for _, t := range tokens {
		switch {
		case t.is("("):
			depth++
		case t.is(")"):
			depth--
		}
		if depth < 0 {
			return false
		}
	}
	return depth == 0
}

// closing is where the bracket opened at i closes.
func closing(tokens []sqlToken, i int) int {
	depth := 0
	for j := i; j < len(tokens); j++ {
		switch {
		case tokens[j].is("("):
			depth++
		case tokens[j].is(")"):
			if depth--; depth == 0 {
				return j
			}
		}
	}
	return len(tokens)
}

// readSelects reads every select in tokens, those in brackets after the one that holds them.
func readSelects(tokens []sqlToken, out *[]*sqlSelect) {
	start := -1
	var inner [][]sqlToken
	named := false
	flush := func(end int) {
		if start >= 0 {
			s := readSelect(tokens[start+1 : end])
			s.partial, s.joinsPartial = s.partial || named, s.joinsPartial || named
			*out = append(*out, s)
		}
		start = -1
	}
	for i := 0; i < len(tokens); i++ {
		switch {
		case tokens[i].is("("):
			end := closing(tokens, i)
			inner = append(inner, tokens[i+1:end])
			i = end
		case tokens[i].is("select"):
			// ClickHouse's WITH (state = 'open') AS open gives a condition a name to sum by
			named = named || start < 0 && len(*out) == 0 && tokens[0].is("with") && holdsCondition(tokens[:i], nil)
			flush(i)
			start = i
		case tokens[i].is("union", "intersect", "except"):
			// EXCEPT is also BigQuery's SELECT * EXCEPT (a)
			if !tokens[i].is("except") || i+1 < len(tokens) && !tokens[i+1].is("(") {
				flush(i)
			}
		}
	}
	flush(len(tokens))
	for _, part := range inner {
		readSelects(part, out)
	}
}

var clauses = []string{"from", "where", "group", "having", "qualify", "window", "order", "limit", "offset", "fetch", "settings", "format", "for"}

// readSelect reads one select from what follows its SELECT.
func readSelect(tokens []sqlToken) *sqlSelect {
	s := &sqlSelect{}
	parts := map[string][]sqlToken{}
	name, start := "select", 0
	for i := 0; i <= len(tokens); i++ {
		if i < len(tokens) && tokens[i].is("(") {
			i = closing(tokens, i)
			continue
		}
		// The FROM of IS DISTINCT FROM and the GROUP of WITHIN GROUP start nothing
		if i == len(tokens) || tokens[i].is(clauses...) && (i == 0 || !tokens[i-1].is(".", "as", "within")) && (i < 2 || !tokens[i-1].is("distinct") || !tokens[i-2].is("is", "not")) {
			parts[name] = tokens[start:i]
			if i < len(tokens) {
				name, start = strings.ToLower(tokens[i].text), i+1
			}
		}
	}
	_, s.limited = parts["limit"]
	if _, ok := parts["fetch"]; ok {
		s.limited = true
	}
	if _, ok := parts["offset"]; ok {
		s.limited = true
	}
	_, having := parts["having"]
	_, qualify := parts["qualify"]
	s.having = having || qualify
	s.readFrom(parts["from"])
	// FOR SYSTEM_TIME AS OF reads the table as it was
	_, asOf := parts["for"]
	// LIMIT 1 BY kind keeps the first of each
	firstOf := slices.ContainsFunc(slices.Concat(parts["limit"], parts["offset"]), func(t sqlToken) bool { return t.is("by") })
	s.joinsPartial = s.partial || asOf || firstOf || !tablesOnly(parts["from"])
	s.readList(parts["select"])
	s.from, s.filter, s.group = parts["from"], parts["where"], parts["group"]
	if where, ok := parts["where"]; ok {
		s.where = readCondition(where)
	}
	if group, ok := parts["group"]; ok {
		s.grouped = true
		if len(group) > 0 && group[0].is("by") {
			s.readGroups(group[1:])
		}
	}
	return s
}

// splitAt is tokens split at the separators that stand outside brackets.
func splitAt(tokens []sqlToken, sep string) [][]sqlToken {
	var out [][]sqlToken
	start := 0
	for i := 0; i < len(tokens); i++ {
		if tokens[i].is("(") {
			i = closing(tokens, i)
		} else if tokens[i].is(sep) {
			out = append(out, tokens[start:i])
			start = i + 1
		}
	}
	return append(out, tokens[start:])
}

// comparers are the functions that are conditions themselves, as ClickHouse has one for each comparison.
var comparers = wordSet("equals notequals less greater lessorequals greaterorequals and or not xor in notin has hasany hasall like notlike ilike match startswith starts_with endswith ends_with contains regexp_like empty notempty isnull isnotnull")

// holdsCondition reports whether tokens hold a condition other than those already read, so that a figure made with it may leave rows out: a comparison multiplied or summed as 0 and 1, a function that compares, or one whose name has an If this does not know. What a select in brackets or a window holds is not part of it.
func holdsCondition(tokens []sqlToken, read [][2]int) bool {
	for i := 0; i < len(tokens); i++ {
		if r := slices.IndexFunc(read, func(r [2]int) bool { return i >= r[0] && i < r[1] }); r >= 0 {
			i = read[r][1] - 1
			continue
		}
		t := tokens[i]
		if t.is("(") && i+1 < len(tokens) && (tokens[i+1].is("select", "with") || i > 0 && tokens[i-1].is("over")) {
			i = closing(tokens, i)
			continue
		}
		if t.is("=", "<>", "!=", "<", "<=", ">", ">=") {
			return true
		}
		if t.kind != tokWord || i > 0 && tokens[i-1].is(".", "as") {
			continue
		}
		if t.is("and", "or", "not", "in", "is", "like", "ilike", "between", "similar", "rlike", "regexp", "exists") {
			return true
		}
		if i+1 >= len(tokens) || !tokens[i+1].is("(") {
			continue
		}
		name := strings.ToLower(t.text)
		switch {
		case comparers[name], name == "multiif":
			return true
		case name == "nullif":
			// Over a total, as in sum(a) / nullif(count(*), 0), it only keeps a division from failing
			if !slices.ContainsFunc(splitAt(tokens[i+2:closing(tokens, i+1)], ",")[0], func(x sqlToken) bool { return overRows[strings.ToLower(x.text)] }) {
				return true
			}
		case strings.Contains(name, "if") && !strings.HasSuffix(name, "if") && !strings.Contains(name, "diff"):
			// sumIfOrNull and its like
			return true
		}
	}
	return false
}

func (s *sqlSelect) readList(tokens []sqlToken) {
	if len(tokens) > 0 && tokens[0].is("distinct") {
		s.distinct = true
		tokens = tokens[1:]
		s.joinsPartial = s.joinsPartial || len(tokens) > 0 && tokens[0].is("on")
	}
	if len(tokens) > 0 && tokens[0].is("top") {
		s.limited = true
		tokens = tokens[1:]
		if len(tokens) > 0 {
			tokens = tokens[1:]
		}
	}
	s.items = tokens
	// read are the conditions below, from their first token to the one after their last
	var read [][2]int
	list := func(from, to int) {
		s.listed = append(s.listed, readCondition(tokens[from:to]))
		read = append(read, [2]int{from, to})
	}
	for i, t := range tokens {
		calls := i+1 < len(tokens) && tokens[i+1].is("(")
		switch {
		case t.is("case"):
			s.partial = s.partial || i+1 < len(tokens) && !tokens[i+1].is("when")
		case t.is("when"):
			if then := slices.IndexFunc(tokens[i:], func(x sqlToken) bool { return x.is("then") }); then > 0 {
				list(i+1, i+then)
			}
		case t.is("filter") && calls && i+2 < len(tokens) && tokens[i+2].is("where"):
			list(i+3, closing(tokens, i+1))
		case t.is("iif", "if") && calls:
			list(i+2, i+2+len(splitAt(tokens[i+2:closing(tokens, i+1)], ",")[0]))
		case t.kind == tokWord && calls && len(t.text) > 2 && strings.HasSuffix(strings.ToLower(t.text), "if") && !t.is("nullif", "multiif"):
			end := closing(tokens, i+1)
			args := splitAt(tokens[i+2:end], ",")
			list(end-len(args[len(args)-1]), end)
		case t.is("decode") && calls:
			s.partial = true
		}
		s.nested = s.nested || t.is("select")
	}
	s.partial = s.partial || holdsCondition(tokens, read)
	for _, item := range splitAt(tokens, ",") {
		if len(item) == 0 {
			continue
		}
		if last := item[len(item)-1]; last.is("*") && (len(item) == 1 || item[len(item)-2].is(".")) {
			s.star = true
		}
		it := selectItem{}
		if column, rest, ok := readColumn(item); ok && (len(rest) == 0 || rest[0].is("as") || len(rest) == 1 && rest[0].named()) {
			it.column = &column
		}
		if n := len(item); n >= 2 && item[n-1].named() && !item[n-2].is(".", "::") && (item[n-2].kind != tokSymbol || item[n-2].is(")")) && (!item[n-1].is("end") || item[n-2].is("as", "end")) {
			it.alias = item[n-1].text
			item := item[:n-1]
			if item[n-2].is("as") {
				item = item[:n-2]
			}
			it.words = item
		} else {
			it.words = item
		}
		if len(item) >= 4 && item[0].is("count") && item[1].is("(") && (item[2].is("*") || item[2].text == "1") && item[3].is(")") && (len(item) == 4 || !item[4].is("over", "filter")) || len(item) >= 3 && item[0].is("count") && item[1].is("(") && item[2].is(")") {
			it.countsAll = true
		}
		it.noneIsZero = slices.ContainsFunc(item, func(t sqlToken) bool { return t.is("count", "countif", "sum", "sumif") }) && !slices.ContainsFunc(item, func(t sqlToken) bool { return t.is("-", "/", "min", "max", "avg") })
		s.columns = append(s.columns, it)
	}
}

// endsTable are the words after a table that are not its alias.
var endsTable = []string{"join", "inner", "left", "right", "full", "cross", "natural", "on", "using", "final", "sample", "tablesample", "lateral", "array", "outer", "anti", "semi", "asof", "global", "any", "all", "with", "prewhere", "use", "at", "for"}

func (s *sqlSelect) readFrom(tokens []sqlToken) {
	for i := 0; i < len(tokens); i++ {
		if i > 0 && !tokens[i-1].is(",", "join") {
			// The rest of a join: what it is on
			if tokens[i].is("prewhere", "sample", "tablesample", "lateral") {
				s.partial = true
			}
			if tokens[i].is("array") && i+1 < len(tokens) && tokens[i+1].is("join") {
				// ARRAY JOIN tags AS tag gives a row for each tag of a row and none for a row without tags, so what follows is no table until the next join of one
				s.partial = true
				for i += 2; i < len(tokens) && (!tokens[i].is("join") || tokens[i-1].is("array")); i++ {
					if tokens[i].is("(") {
						i = closing(tokens, i)
					}
				}
			}
			if i >= len(tokens) {
				break
			}
			if tokens[i].kind == tokString || tokens[i].kind == tokNumber || tokens[i].is("true", "false", "null") {
				s.partial = true
			}
			if tokens[i].is("(") {
				end := closing(tokens, i)
				if slices.ContainsFunc(tokens[i:end], func(t sqlToken) bool { return t.kind == tokString || t.is("select") }) {
					s.partial = true
				}
				i = end
			}
			continue
		}
		if tokens[i].is("(", "lateral", "unnest") {
			s.nested = true
			if end := closing(tokens, i); tokens[i].is("(") {
				i = end
			}
			continue
		}
		if !tokens[i].named() {
			s.nested = true
			continue
		}
		name, joined := tokens[i].text, i
		for i+2 < len(tokens) && tokens[i+1].is(".") && tokens[i+2].named() {
			name += "." + tokens[i+2].text
			i += 2
		}
		if i+1 < len(tokens) && tokens[i+1].is("(") {
			// A function that gives rows
			s.nested = true
			i = closing(tokens, i+1)
			continue
		}
		t := tableRef{name: name}
		t.alias = t.short()
		if i+1 < len(tokens) && tokens[i+1].is("as") {
			i++
		}
		if i+1 < len(tokens) && tokens[i+1].named() && !tokens[i+1].is(endsTable...) {
			i++
			t.alias = tokens[i].text
		}
		if joined > 1 && (tokens[joined-2].is("left") || tokens[joined-2].is("outer") && joined > 2 && tokens[joined-3].is("left")) {
			t.matchedOn = joinedOn(t, tokens[i+1:])
			t.optional = true
		}
		if joined > 1 {
			kind := tokens[joined-2]
			if kind.is("outer") && joined > 2 {
				kind = tokens[joined-3]
			}
			if kind.is("right", "full") {
				for i := range s.tables {
					s.tables[i].optional = true
				}
				t.optional = kind.is("full")
			}
		}
		s.tables = append(s.tables, t)
	}
}

// endsJoin are the words that end what a joined table is joined on.
var endsJoin = []string{",", "join", "inner", "left", "right", "full", "cross", "natural"}

// tablesOnly reports whether a FROM is nothing but tables, each with its alias, and the plain joins of them. Any other word may leave rows out, as STRAIGHT_JOIN, ANTI JOIN, PARTITION and ONLY do in one database or another.
func tablesOnly(tokens []sqlToken) bool {
	for len(tokens) > 0 {
		if !tokens[0].named() || tokens[0].is("only") {
			return false
		}
		tokens = tokens[1:]
		for len(tokens) > 1 && tokens[0].is(".") && tokens[1].named() {
			tokens = tokens[2:]
		}
		if len(tokens) > 1 && tokens[0].is("as") {
			tokens = tokens[1:]
		}
		if len(tokens) > 0 && tokens[0].named() && !tokens[0].is(endsTable...) {
			tokens = tokens[1:]
		}
		// How the table is to be read, which changes no row
		switch {
		case len(tokens) > 0 && tokens[0].is("final"):
			tokens = tokens[1:]
		case len(tokens) > 1 && tokens[0].is("with") && tokens[1].is("("):
			tokens = tokens[closing(tokens, 1)+1:]
		case len(tokens) > 2 && tokens[0].is("use") && tokens[1].is("index") && tokens[2].is("("):
			tokens = tokens[closing(tokens, 2)+1:]
		}
		if len(tokens) > 1 && tokens[0].is("using") && tokens[1].is("(") {
			tokens = tokens[closing(tokens, 1)+1:]
		} else if len(tokens) > 0 && tokens[0].is("on") {
			end := 1
			for ; end < len(tokens) && !tokens[end].is(endsJoin...); end++ {
				if tokens[end].is("(") {
					end = closing(tokens, end)
				}
			}
			if !matchesOnly(tokens[1:end]) {
				return false
			}
			tokens = tokens[end:]
		}
		if len(tokens) == 0 {
			return true
		}
		if tokens[0].is(",") {
			tokens = tokens[1:]
			continue
		}
		if tokens[0].is("natural") {
			tokens = tokens[1:]
		}
		if len(tokens) > 0 && tokens[0].is("left", "right", "full", "inner", "cross") {
			tokens = tokens[1:]
			if len(tokens) > 0 && tokens[0].is("outer") {
				tokens = tokens[1:]
			}
		}
		if len(tokens) < 2 || !tokens[0].is("join") {
			return false
		}
		tokens = tokens[1:]
	}
	return true
}

// matchesOnly reports whether what a table is joined on asks only that columns of one table equal those of another, so that the join is no filter of its own.
func matchesOnly(tokens []sqlToken) bool {
	return !slices.ContainsFunc(readCondition(tokens).parts(), func(c *condition) bool {
		sides := splitAt(c.words, "=")
		if c.op != "unknown" || len(sides) != 2 || slices.ContainsFunc(c.words, func(t sqlToken) bool {
			return t.kind == tokSymbol && !t.is("=", ".", "(", ")") || t.is("and", "or", "not", "is", "in", "like", "ilike", "between", "case", "div", "mod", "xor")
		}) {
			return true
		}
		for i, t := range c.words {
			// Another function may hold a condition, as nullif and decode do
			if i > 0 && t.is("(") && c.words[i-1].kind == tokWord && keepsMeaning[strings.ToLower(c.words[i-1].text)] == "" && !c.words[i-1].is("trim", "cast") {
				return true
			}
		}
		left, right := onlyTable(sides[0]), onlyTable(sides[1])
		return left == "" || right == "" || strings.EqualFold(left, right)
	})
}

// onlyTable is the table all the columns in tokens say they are of, or empty when there is none or more than one.
func onlyTable(tokens []sqlToken) string {
	table := ""
	for i := range tokens {
		if i > 0 && tokens[i-1].is(".") {
			continue
		}
		if c, _, ok := readColumn(tokens[i:]); ok {
			if c.table == "" || table != "" && !strings.EqualFold(table, c.table) {
				return ""
			}
			table = c.table
		}
	}
	return table
}

// joinedOn is the names of its own columns that what follows a joined table says it is joined on, in lower case with spaces around each, or empty when it is not only a list of columns or of columns that equal each other.
func joinedOn(table tableRef, tokens []sqlToken) string {
	end := slices.IndexFunc(tokens, func(t sqlToken) bool { return t.is(endsJoin...) })
	if end >= 0 {
		tokens = tokens[:end]
	}
	if len(tokens) == 0 || !tokens[0].is("on", "using") {
		return ""
	}
	names := " "
	for i, t := range tokens[1:] {
		switch next := i + 2; {
		case t.is("and", "=", ".", "(", ")"):
		case !t.named():
			return ""
		case next < len(tokens) && tokens[next].is("."):
		case i < 2 || !tokens[i].is(".") || strings.EqualFold(tokens[i-1].text, table.alias):
			names += strings.ToLower(t.text) + " "
		}
	}
	return names
}

func (s *sqlSelect) readGroups(tokens []sqlToken) {
	for _, g := range splitAt(tokens, ",") {
		if column, rest, ok := readColumn(g); ok && len(rest) == 0 {
			s.groups = append(s.groups, column)
		}
	}
}

// readColumn reads a column's name from the start of tokens, and gives what follows it. A type cast is left in what follows.
func readColumn(tokens []sqlToken) (columnRef, []sqlToken, bool) {
	if len(tokens) == 0 || !tokens[0].named() || tokens[0].is("true", "false", "null", "case", "not", "exists", "select", "interval") {
		return columnRef{}, tokens, false
	}
	c := columnRef{name: tokens[0].text}
	i := 1
	for i+1 < len(tokens) && tokens[i].is(".") && tokens[i+1].named() {
		c.table, c.name = c.name, tokens[i+1].text
		i += 2
	}
	if i < len(tokens) && (tokens[i].is("(", ".") || tokens[i].kind == tokString) {
		return columnRef{}, tokens, false
	}
	return c, tokens[i:], true
}

// readCondition reads a filter. Whatever it cannot read is an unknown in its place.
func readCondition(tokens []sqlToken) *condition {
	for len(tokens) > 1 && tokens[0].is("(") && closing(tokens, 0) == len(tokens)-1 {
		tokens = tokens[1 : len(tokens)-1]
	}
	for _, op := range []string{"or", "and"} {
		if parts := splitLogic(tokens, op); len(parts) > 1 {
			c := &condition{op: op}
			for _, p := range parts {
				c.kids = append(c.kids, readCondition(p))
			}
			return c
		}
	}
	if len(tokens) > 1 && tokens[0].is("not") {
		k := readCondition(tokens[1:])
		if k.op == "test" && (k.test.op == "true" || k.test.op == "false") && slices.ContainsFunc(tokens, func(t sqlToken) bool { return t.is("is") }) {
			// NOT (a IS TRUE) takes in rows with no value, unlike NOT a
			k.test.op = "is not " + k.test.op
			return k
		}
		return &condition{op: "not", kids: []*condition{k}}
	}
	if t, ok := readTest(tokens); ok {
		return &condition{op: "test", test: t}
	}
	return &condition{op: "unknown", words: tokens}
}

// splitLogic splits a filter at its own ANDs or ORs, leaving a BETWEEN's AND and those inside a CASE where they are.
func splitLogic(tokens []sqlToken, op string) [][]sqlToken {
	var out [][]sqlToken
	start, between, cases := 0, false, 0
	for i := 0; i < len(tokens); i++ {
		switch {
		case tokens[i].is("("):
			i = closing(tokens, i)
		case tokens[i].is("case"):
			cases++
		case tokens[i].is("end") && cases > 0:
			cases--
		case cases > 0:
		case tokens[i].is("between"):
			between = true
		case tokens[i].is("and") && between:
			between = false
		case tokens[i].is(op):
			out = append(out, tokens[start:i])
			start = i + 1
		}
	}
	return append(out, tokens[start:])
}

// keepsMeaning are the functions a column may be read through that this follows.
var keepsMeaning = map[string]string{"lower": "lower", "lcase": "lower", "upper": "upper", "ucase": "upper", "date": "day", "todate": "day", "to_date": "day"}

func readTest(tokens []sqlToken) (columnTest, bool) {
	var t columnTest
	var rest []sqlToken
	var ok bool
	if len(tokens) > 3 && tokens[0].kind == tokWord && tokens[1].is("(") {
		end := closing(tokens, 1)
		inner := tokens[2:min(end, len(tokens))]
		column, more, read := readColumn(inner)
		through := keepsMeaning[strings.ToLower(tokens[0].text)]
		switch {
		case read && len(more) == 0 && through != "":
		case read && tokens[0].is("cast") && len(more) == 2 && more[0].is("as") && more[1].is("date"):
			through = "day"
		default:
			return t, false
		}
		t.column, t.through, rest, ok = column, through, tokens[min(end+1, len(tokens)):], true
	} else {
		t.column, rest, ok = readColumn(tokens)
	}
	if !ok {
		return t, false
	}
	if len(rest) >= 2 && rest[0].is("::") {
		if !rest[1].is("date") {
			return t, false
		}
		t.through, rest = "day", rest[2:]
	}
	if len(rest) == 0 {
		t.op = "true"
		return t, t.through == ""
	}
	negated := rest[0].is("not")
	if negated {
		rest = rest[1:]
	}
	not := func(op string) string {
		if negated {
			return "not " + op
		}
		return op
	}
	if len(rest) == 0 {
		return t, false
	}
	switch {
	case rest[0].is("is") && !negated:
		rest = rest[1:]
		if len(rest) > 0 && rest[0].is("not") {
			negated, rest = true, rest[1:]
		}
		if len(rest) != 1 {
			return t, false
		}
		switch {
		case rest[0].is("null"):
			t.op = not("null")
		case rest[0].is("true", "false") && !negated:
			t.op = strings.ToLower(rest[0].text)
		case rest[0].is("true", "false"):
			// IS NOT TRUE takes in rows with no value, unlike NOT
			t.op = "is not " + strings.ToLower(rest[0].text)
		default:
			return t, false
		}
		return t, true
	case rest[0].is("in") && len(rest) > 2 && rest[1].is("(") && closing(rest, 1) == len(rest)-1:
		t.op = not("in")
		for _, part := range splitAt(rest[2:len(rest)-1], ",") {
			v, ok := readValue(part)
			if !ok {
				return t, false
			}
			t.values = append(t.values, v)
		}
		return t, true
	case rest[0].is("between"):
		i := slices.IndexFunc(rest, func(x sqlToken) bool { return x.is("and") })
		if i < 0 {
			return t, false
		}
		from, ok1 := readValue(rest[1:i])
		to, ok2 := readValue(rest[i+1:])
		t.op, t.values = not("between"), []sqlValue{from, to}
		return t, ok1 && ok2
	case rest[0].is("like", "ilike"):
		v, ok := readValue(rest[1:])
		t.op, t.values, t.anyCase = not("like"), []sqlValue{v}, rest[0].is("ilike")
		return t, ok && v.kind == tokString
	case !negated && rest[0].is("=", "==", "<>", "!=", "<", "<=", ">", ">="):
		v, ok := readValue(rest[1:])
		t.op, t.values = rest[0].text, []sqlValue{v}
		switch t.op {
		case "!=":
			t.op = "<>"
		case "==":
			t.op = "="
		}
		if ok && v.kind == tokWord {
			// = true, <> false and the like
			if v.text == "null" || t.op != "=" && t.op != "<>" {
				return t, false
			}
			if (v.text == "true") == (t.op == "=") {
				t.op = "true"
			} else {
				t.op = "false"
			}
			t.values = nil
		}
		return t, ok
	}
	return t, false
}

// readValue reads a value written out: a string, a number, a date or a truth value, cast or not.
func readValue(tokens []sqlToken) (sqlValue, bool) {
	for len(tokens) > 1 && tokens[0].is("(") && closing(tokens, 0) == len(tokens)-1 {
		tokens = tokens[1 : len(tokens)-1]
	}
	// '2026-08-01'::date
	if len(tokens) >= 3 && tokens[1].is("::") && (tokens[2].is("date", "timestamp", "timestamptz", "text", "varchar") && len(tokens) == 3) {
		tokens = tokens[:1]
	}
	// DATE '2026-08-01'
	if len(tokens) == 2 && tokens[0].is("date", "timestamp", "timestamptz", "datetime") && tokens[1].kind == tokString {
		tokens = tokens[1:]
	}
	// toDate('2026-08-01'), CAST('2026-08-01' AS DATE)
	if len(tokens) >= 4 && tokens[1].is("(") && closing(tokens, 1) == len(tokens)-1 && tokens[2].kind == tokString {
		if tokens[0].is("date", "todate", "to_date", "timestamp", "todatetime", "to_timestamp") && len(tokens) == 4 || tokens[0].is("cast") && len(tokens) == 6 && tokens[3].is("as") {
			tokens = tokens[2:3]
		}
	}
	sign := ""
	if len(tokens) == 2 && tokens[0].is("-") && tokens[1].kind == tokNumber {
		sign, tokens = "-", tokens[1:]
	}
	if len(tokens) != 1 {
		return sqlValue{}, false
	}
	switch t := tokens[0]; {
	case t.kind == tokString:
		return sqlValue{t.text, tokString}, true
	case t.kind == tokNumber:
		return sqlValue{sign + t.text, tokNumber}, true
	case t.is("true", "false", "null"):
		return sqlValue{strings.ToLower(t.text), tokWord}, true
	}
	return sqlValue{}, false
}

// conditions are a select's filter and those its list holds.
func (s *sqlSelect) conditions() []*condition {
	if s.where == nil {
		return s.listed
	}
	return append([]*condition{s.where}, s.listed...)
}

// renames reports whether a select's list gives a column's name to something else, as toDate(created_at) AS created_at does.
func (s *sqlSelect) renames(c columnRef) bool {
	return c.table == "" && slices.ContainsFunc(s.columns, func(it selectItem) bool {
		return strings.EqualFold(it.alias, c.name) && (it.column == nil || !strings.EqualFold(it.column.name, c.name))
	})
}

// tests is every test of those conditions.
func (s *sqlSelect) tests() []columnTest {
	var out []columnTest
	for _, c := range s.conditions() {
		out = append(out, c.all()...)
	}
	return out
}

// always are the tests every row a filter keeps has passed: those it joins with AND, at any depth, not those under an OR or a NOT.
func (c *condition) always() []columnTest {
	if c == nil {
		return nil
	}
	switch c.op {
	case "test":
		return []columnTest{c.test}
	case "and":
		var out []columnTest
		for _, k := range c.kids {
			out = append(out, k.always()...)
		}
		return out
	case "not":
		// NOT refunded and NOT state IN (...) say what the test's own NOT would
		if k := c.kids[0]; k.op == "test" {
			if op, ok := map[string]string{"true": "false", "in": "not in", "=": "<>", "like": "not like"}[k.test.op]; ok {
				t := k.test
				t.op = op
				return []columnTest{t}
			}
		}
	}
	return nil
}

// all is every test a filter holds, wherever it is.
func (c *condition) all() []columnTest {
	if c == nil {
		return nil
	}
	if c.op == "test" {
		return []columnTest{c.test}
	}
	var out []columnTest
	for _, k := range c.kids {
		out = append(out, k.all()...)
	}
	return out
}

// kept are the tests a row may pass to be kept, those under an OR too, less those a NOT turns round.
func (c *condition) kept() []columnTest {
	if c == nil || c.op == "not" {
		return c.always()
	}
	if c.op == "test" {
		return []columnTest{c.test}
	}
	var out []columnTest
	for _, k := range c.kids {
		out = append(out, k.kept()...)
	}
	return out
}

// known reports whether every part of a filter was read.
func (c *condition) known() bool {
	return c == nil || c.op != "unknown" && !slices.ContainsFunc(c.kids, func(k *condition) bool { return !k.known() })
}
