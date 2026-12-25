package sensitivity

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Counting people is not reading about them. This file finds the queries whose every result column is certain to be a count, a sum or an average, or what the rows are grouped by, so that how many customers there are in each country is not refused for being about customers. It reads the whole statement against a small grammar, and anything outside that grammar is left to sensitiveRead, however harmless it looks. To allow more, extend the grammar and never skip what it does not know.

type tokenKind int

const (
	wordToken tokenKind = iota
	quotedToken
	stringToken
	numberToken
	symbolToken
	// anyLettersToken is a quoted name with letters outside ASCII. The lists of sensitive words do not know every language, so a column of such a name may be counted and never shown, grouped by or compared.
	anyLettersToken
)

type token struct {
	kind tokenKind
	// text is in lower case for a word and a quoted name, as it is written for an anyLettersToken, and empty for a string.
	text string
}

// strictToken is every token the grammar knows. A quoted name holds nothing that a dialect which reads it as a string could read differently.
var strictToken = regexp.MustCompile("^(?:([A-Za-z_][A-Za-z0-9_]*)|\"([A-Za-z0-9_ ]+)\"|`([A-Za-z0-9_ .-]+)`|('(?:[^'\\\\]|'')*')|([0-9]+(?:\\.[0-9]+)?)|(::|<>|<=|>=|!=|\\|\\||[-=<>+*/%(),.;]))")

// anyLettersName is a quoted name of letters and digits of any script.
var anyLettersName = regexp.MustCompile("^(?:\"([\\p{L}\\p{Nd}_][\\p{L}\\p{M}\\p{Nd}_ ]*)\"|`([\\p{L}\\p{Nd}_][\\p{L}\\p{M}\\p{Nd}_ ]*)`)")

// anyLetters reads a quoted name of any letters at the start of a statement, or gives "" when there is none or it could look like another: only the usual form of each letter will do and nothing invisible.
func anyLetters(statement string) (name string, length int) {
	m := anyLettersName.FindStringSubmatch(statement)
	if m == nil {
		return "", 0
	}
	name = m[1] + m[2]
	if !norm.NFC.IsNormalString(name) || strings.ContainsFunc(name, func(r rune) bool {
		return unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
	}) {
		return "", 0
	}
	return name, len(m[0])
}

// strictTokens splits a statement, with each token as it is written there beside it, or reports false when it holds anything strictToken does not know: a comment, a backslash, a dollar, a bracket, a character outside ASCII that is not in a string, or a word or number that runs into the next token.
func strictTokens(statement string) (toks []token, written []string, ok bool) {
	return tokensOf(statement, false)
}

// tokensOf is strictTokens, which with names set reads quoted names of any letters as well. onlyCounts sets it, which lets a column of such a name be counted and no more, and so does PickedBy, which only holds back for the names it finds.
func tokensOf(statement string, names bool) (toks []token, written []string, ok bool) {
	for {
		statement = strings.TrimLeft(statement, " \t\r\n")
		if statement == "" {
			return toks, written, true
		}
		if strings.HasPrefix(statement, "--") || strings.HasPrefix(statement, "/*") || strings.HasPrefix(statement, "//") {
			return nil, nil, false
		}
		m := strictToken.FindStringSubmatchIndex(statement)
		if m == nil {
			name, length := anyLetters(statement)
			if !names || name == "" || startsWord(statement[length:]) {
				return nil, nil, false
			}
			toks, written = append(toks, token{anyLettersToken, name}), append(written, statement[:length])
			statement = statement[length:]
			continue
		}
		group := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return strings.ToLower(statement[m[2*i]:m[2*i+1]])
		}
		var t token
		switch {
		case group(1) != "":
			t = token{wordToken, group(1)}
		case group(2) != "":
			t = token{quotedToken, group(2)}
		case group(3) != "":
			t = token{quotedToken, group(3)}
		case group(4) != "":
			// In BigQuery three quotes begin a string that only three end
			if strings.HasPrefix(statement, "'''") {
				if end := strings.Index(statement[3:], "'''"); end >= 0 && end+6 != m[1] {
					return nil, nil, false
				}
			}
			t = token{kind: stringToken}
		case group(5) != "":
			t = token{numberToken, group(5)}
		default:
			t = token{symbolToken, group(6)}
		}
		toks, written = append(toks, t), append(written, statement[:m[1]])
		statement = statement[m[1]:]
		// q'(it's)', 1e5 and "a""b" are read as something else by some dialects
		if t.kind != symbolToken && statement != "" && strings.ContainsAny(statement[:1], "'\"`_0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ") {
			return nil, nil, false
		}
	}
}

// slashesDivide reports whether two slashes are certain to divide whole numbers, as they do in DuckDB. They begin a comment in some dialects and mean nothing in the rest.
func slashesDivide(assets []Asset) bool {
	return len(assets) > 0 && !slices.ContainsFunc(assets, func(a Asset) bool { return providerOf(a.MRN) != "duckdb" })
}

// slashesOutside finds two slashes, after what they may be a part of.
var slashesOutside = regexp.MustCompile("--[^\\n]*|'[^']*'|\"[^\"]*\"|`[^`]*`|//")

// divided is a statement with one slash for two where these divide, so that strictTokens can read it.
func divided(statement string, assets []Asset) string {
	if !slashesDivide(assets) {
		return statement
	}
	return slashesOutside.ReplaceAllStringFunc(statement, func(s string) string {
		if s == "//" {
			return "/"
		}
		return s
	})
}

// startsWord reports whether what follows a name runs into it.
func startsWord(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return s != "" && (strings.ContainsRune("'\"`_", r) || unicode.In(r, unicode.L, unicode.M, unicode.N))
}

// withoutTop takes out SQL Server's TOP and what belongs to it, such as TOP (10) PERCENT WITH TIES, which only says how many of the rows to give.
func withoutTop(toks []token, written []string, assets []Asset) ([]token, []string) {
	if len(assets) == 0 || slices.ContainsFunc(assets, func(a Asset) bool { return providerOf(a.MRN) != "sql-server" }) {
		return toks, written
	}
	var (
		out []token
		raw []string
	)
	is := func(i int, kind tokenKind, text string) bool {
		return i < len(toks) && toks[i] == token{kind, text}
	}
	for i := 0; i < len(toks); i++ {
		after := len(out) - 1
		if after > 0 && (out[after] == token{wordToken, "distinct"} || out[after] == token{wordToken, "all"}) {
			after--
		}
		if is(i, wordToken, "top") && after >= 0 && out[after] == (token{wordToken, "select"}) {
			end := i + 1
			brackets := is(end, symbolToken, "(")
			if brackets {
				end++
			}
			known := end < len(toks) && toks[end].kind == numberToken
			end++
			if brackets {
				known = known && is(end, symbolToken, ")")
				end++
			}
			if known {
				if is(end, wordToken, "percent") {
					end++
				}
				if is(end, wordToken, "with") && is(end+1, wordToken, "ties") {
					end += 2
				}
				i = end - 1
				continue
			}
		}
		out, raw = append(out, toks[i]), append(raw, written[i])
	}
	return out, raw
}

// refusedWords make a statement more than one plain SELECT, wherever they stand.
var refusedWords = strings.Fields("with union intersect except minus over window lateral into qualify pivot unpivot filter within exists values table returning procedure prewhere connect start sample tablesample match_recognize rollup cube grouping sets array struct unnest insert update delete merge create call exec execute natural apply")

// clauseWords end the clause before them, so none is a name or an alias.
var clauseWords = strings.Fields("select from where group having order limit offset fetch for on using join inner left right full outer cross as by all distinct")

// expressionWords may stand beside a value in a condition without an operator between them.
var expressionWords = strings.Fields("and or not in is null like ilike between true false case when then else end as date time timestamp interval escape cast any all some similar to from at zone collate regexp rlike distinct day week month quarter year hour minute second")

// tableRef is one table in FROM and what the statement calls it.
type tableRef struct {
	asset *Asset
	alias string
}

// countReader reads one statement. Each method reads what it is named for and reports false when it is not there or not certain.
type countReader struct {
	toks []token
	// written is each of toks as the statement has it.
	written []string
	pos     int
	assets  []Asset
	refs    []tableRef
}

// onlyCounts reports whether every column a query returned is certain to be a count, a sum or average of a column that is not sensitive, or such a column the rows are grouped by. assets are all the tables the query read. When one of them is marked sensitive as a whole, only counts without a GROUP BY will do.
func onlyCounts(statement string, resultColumns []string, assets []Asset) bool {
	toks, written, ok := tokensOf(divided(statement, assets), true)
	if !ok || len(assets) == 0 {
		return false
	}
	toks, written = withoutTop(toks, written, assets)
	assets = judged(assets)
	if slices.ContainsFunc(assets, func(a Asset) bool {
		return slices.Contains([]string{"mysql", "mariadb", "bigquery", "databricks", "spanner"}, providerOf(a.MRN))
	}) && countsString(toks, written) {
		return false
	}
	selects := 0
	for _, t := range toks {
		if t.kind != wordToken {
			continue
		}
		if t.text == "select" {
			selects++
		}
		if slices.Contains(refusedWords, t.text) {
			return false
		}
	}
	return selects == 1 && (&countReader{toks: toks, written: written, assets: assets}).statement(len(resultColumns))
}

// countsString reports whether a count is of a name in double quotes, which counts every row where that is a string.
func countsString(toks []token, written []string) bool {
	for i := range toks {
		if toks[i] != (token{wordToken, "count"}) || i+2 >= len(toks) || toks[i+1] != (token{symbolToken, "("}) {
			continue
		}
		name := i + 2
		if toks[name] == (token{wordToken, "distinct"}) {
			name++
		}
		if name+1 < len(toks) && written[name][0] == '"' && toks[name+1] == (token{symbolToken, ")"}) {
			return true
		}
	}
	return false
}

func (r *countReader) at(i int) token {
	if i < len(r.toks) {
		return r.toks[i]
	}
	return token{kind: symbolToken}
}

func (r *countReader) done() bool { return r.pos >= len(r.toks) }

// take reads the words or symbols given, in order, or nothing.
func (r *countReader) take(texts ...string) bool {
	for i, text := range texts {
		if t := r.at(r.pos + i); t.text != text || (t.kind != wordToken && t.kind != symbolToken) {
			return false
		}
	}
	r.pos += len(texts)
	return true
}

// name reads a name that is not a clause's word.
func (r *countReader) name() (string, bool) {
	t := r.at(r.pos)
	if t.kind != quotedToken && (t.kind != wordToken || slices.Contains(clauseWords, t.text)) {
		return "", false
	}
	r.pos++
	return t.text, true
}

// tableName is name for a part of a table's path, which can be of any letters because the catalogue says which table it is. written is that part with its capitals when it has other letters than those of ASCII.
func (r *countReader) tableName() (name, written string, ok bool) {
	if t := r.at(r.pos); t.kind == anyLettersToken {
		r.pos++
		return strings.ToLower(t.text), t.text, true
	}
	name, ok = r.name()
	return name, name, ok
}

// path reads a name with those before it, such as shop.public.orders.
func (r *countReader) path() ([]string, bool) {
	var out []string
	for {
		n, ok := r.name()
		if !ok {
			return nil, false
		}
		out = append(out, strings.Split(n, ".")...)
		if !r.take(".") {
			return out, true
		}
	}
}

// resultColumn is one column of the result as the statement writes it. For a sum or an average, and for a column on its own, column is what it is of.
type resultColumn struct {
	function string
	column   []string
	// period is whether it is a week, a month or the like of the column's date.
	period bool
	// anyLetters is the name counted when it is an anyLettersToken.
	anyLetters string
}

func (r *countReader) statement(results int) bool {
	if !r.take("select") {
		return false
	}
	var out []resultColumn
	aliases := map[string]int{}
	for {
		c, ok := r.resultColumn()
		if !ok {
			return false
		}
		out = append(out, c)
		as := r.take("as")
		if alias, ok := r.name(); ok {
			aliases[alias] = len(out) - 1
		} else if as {
			return false
		}
		if !r.take(",") {
			break
		}
	}
	// The result must be the one this statement gives
	if len(out) != results || !r.take("from") || !r.tables() {
		return false
	}
	if r.take("where") && !r.expression("group", "having", "order", "limit", ";") {
		return false
	}
	groups := grouping{}
	hasGroups := r.take("group", "by")
	if hasGroups {
		for {
			if !r.group(&groups, out, aliases) {
				return false
			}
			if !r.take(",") {
				break
			}
		}
	}
	if r.take("having") && !r.expression("order", "limit", ";") {
		return false
	}
	if r.take("order", "by") && !r.order(aliases, groups) {
		return false
	}
	if r.take("limit") && !r.number() || r.take("offset") && !r.number() {
		return false
	}
	r.take(";")
	return r.done() && r.allowed(out, hasGroups, groups)
}

// grouping is what the rows are grouped by: columns, and those of which it is a period of the date.
type grouping struct {
	columns, periods []groupedBy
}

type groupedBy struct {
	column *Column
	of     *Asset
}

// group reads one thing of GROUP BY: a column, a period of one, the alias of a period, or the place in the result of either where the result has a period.
func (r *countReader) group(groups *grouping, out []resultColumn, aliases map[string]int) bool {
	var (
		path   []string
		period bool
		ok     bool
	)
	if t := r.at(r.pos); t.kind == numberToken {
		place, err := strconv.Atoi(t.text)
		if err != nil || place < 1 || place > len(out) || !slices.ContainsFunc(out, func(c resultColumn) bool { return c.period }) || out[place-1].function != "" {
			return false
		}
		r.pos++
		path, period = out[place-1].column, out[place-1].period
	} else if path, period = r.period(); !period {
		if path, ok = r.path(); !ok {
			return false
		}
		if c, _ := r.resolve(path); c == nil && len(path) == 1 {
			at, given := aliases[path[0]]
			if !given || !out[at].period {
				return false
			}
			path, period = out[at].column, true
		}
	}
	c, of := r.resolve(path)
	if c == nil {
		return false
	}
	if period {
		groups.periods = append(groups.periods, groupedBy{c, of})
	} else {
		groups.columns = append(groups.columns, groupedBy{c, of})
	}
	return true
}

// allowed judges the result's columns once the statement is known to be one the grammar covers.
func (r *countReader) allowed(out []resultColumn, hasGroups bool, groups grouping) bool {
	marked := slices.ContainsFunc(r.assets, markedWhole)
	if marked && hasGroups {
		return false
	}
	// A group is a row whether or not the result shows what it is of, and says nothing where that is only counts
	if slices.ContainsFunc(out, func(c resultColumn) bool { return c.function != "count" }) &&
		(slices.ContainsFunc(groups.columns, func(g groupedBy) bool { return !harmless(*g.of, g.column.Name) || g.of.tellsOnePerson(*g.column) }) ||
			slices.ContainsFunc(groups.periods, func(g groupedBy) bool { return !hasPeriods(*g.of, *g.column) })) {
		return false
	}
	aggregates := 0
	for _, c := range out {
		if c.function != "" {
			aggregates++
		}
		if c.function == "count" {
			if c.anyLetters != "" && !r.isOneColumn(c.anyLetters) {
				return false
			}
			continue
		}
		col, of := r.resolve(c.column)
		if marked || col == nil || !harmless(*of, col.Name) {
			return false
		}
		if c.period {
			if !slices.Contains(groups.periods, groupedBy{col, of}) {
				return false
			}
			continue
		}
		if c.function == "" && !slices.Contains(groups.columns, groupedBy{col, of}) {
			return false
		}
	}
	// Without one the result is the table's own values, listed once each
	return aggregates > 0
}

// onePerson are words in the name of a people table's column that tells one person from the next or holds what was written about them, so a group of it is a row about someone.
var onePerson = wordLists("name", "names", "username", "nickname", "login", "handle", "id", "ids", "uuid", "guid", "number", "note", "notes", "comment", "comments", "bio")

// harmless reports whether nothing the catalogue says of the asset's column called name, in its schema or as people marked it, makes it sensitive, and it holds no nested fields.
func harmless(a Asset, name string) bool {
	for _, c := range slices.Concat(a.Columns, a.Marked) {
		if strings.HasPrefix(strings.ToLower(c.Name), strings.ToLower(name)+".") {
			return false
		}
		if strings.EqualFold(c.Name, name) && (sensitiveColumnName(c.Name) || slices.ContainsFunc(c.Labels, sensitiveLabel) || sensitiveText(c.Description)) {
			return false
		}
	}
	return true
}

// resultColumn reads count(anything), sum(column), avg(column), a period of a column or a column.
func (r *countReader) resultColumn() (resultColumn, bool) {
	if path, ok := r.period(); ok {
		return resultColumn{column: path, period: true}, true
	}
	fn := r.at(r.pos).text
	if r.at(r.pos).kind != wordToken || r.at(r.pos+1) != (token{symbolToken, "("}) {
		path, ok := r.path()
		return resultColumn{column: path}, ok
	}
	r.pos += 2
	switch fn {
	case "count":
		if r.take("*", ")") {
			return resultColumn{function: fn}, true
		}
		r.take("distinct")
		if t := r.at(r.pos); t.kind == anyLettersToken {
			r.pos++
			return resultColumn{function: fn, anyLetters: t.text}, r.take(")")
		}
		return resultColumn{function: fn}, r.expression(")") && r.take(")")
	case "sum", "avg":
		path, ok := r.path()
		return resultColumn{function: fn, column: path}, ok && r.take(")")
	}
	return resultColumn{}, false
}

// expression reads a condition or a count's argument up to one of ends outside brackets, or to the end of the statement. What it says does not matter, only that nothing else hides in it, so two values must have an operator or a word of expressionWords between them.
func (r *countReader) expression(ends ...string) bool {
	depth, start := 0, r.pos
	afterValue := false
	for ; !r.done(); r.pos++ {
		t := r.at(r.pos)
		if depth == 0 && t.kind != quotedToken && t.kind != stringToken && slices.Contains(ends, t.text) {
			break
		}
		if t.kind == anyLettersToken {
			return false
		}
		joins := t.kind == wordToken && slices.Contains(expressionWords, t.text)
		switch {
		case t.kind == symbolToken:
			switch t.text {
			case "(":
				depth++
			case ")":
				if depth--; depth < 0 {
					return false
				}
			case ";":
				return false
			}
			afterValue = t.text == ")"
			continue
		case joins:
			// FROM belongs to a function here, as in extract(year FROM at)
			if t.text == "from" && depth == 0 {
				return false
			}
			afterValue = false
			continue
		case t.kind == wordToken && slices.Contains(clauseWords, t.text), afterValue:
			return false
		}
		afterValue = true
	}
	return depth == 0 && r.pos > start
}

// tables reads FROM: tables joined with ON or USING. Each must be one of the assets, and each asset must be there, or the query reached it through something the statement does not show, such as a view.
func (r *countReader) tables() bool {
	if !r.table() {
		return false
	}
	for {
		cross := r.take("cross", "join")
		if !cross {
			side := r.take("left") || r.take("right") || r.take("full")
			if side {
				r.take("outer")
			} else {
				side = r.take("inner")
			}
			if !r.take("join") {
				if side {
					return false
				}
				break
			}
		}
		if !r.table() {
			return false
		}
		if cross {
			continue
		}
		switch {
		case r.take("on"):
			if !r.expression("join", "inner", "left", "right", "full", "cross", "where", "group", "having", "order", "limit", ";") {
				return false
			}
		case r.take("using", "("):
			if !r.expression(")") || !r.take(")") {
				return false
			}
		default:
			return false
		}
	}
	for i := range r.assets {
		if !slices.ContainsFunc(r.refs, func(ref tableRef) bool { return ref.asset == &r.assets[i] }) {
			return false
		}
	}
	return true
}

func (r *countReader) table() bool {
	var path, written []string
	for {
		n, w, ok := r.tableName()
		if !ok {
			return false
		}
		path, written = append(path, strings.Split(n, ".")...), append(written, strings.Split(w, ".")...)
		if !r.take(".") {
			break
		}
	}
	ref := tableRef{alias: path[len(path)-1]}
	for i := range r.assets {
		if !namedBy(r.assets[i], path) {
			continue
		}
		if ref.asset != nil {
			return false
		}
		ref.asset = &r.assets[i]
	}
	if ref.asset == nil || !isWritten(*ref.asset, written) {
		return false
	}
	as := r.take("as")
	if alias, ok := r.name(); ok {
		ref.alias = alias
	} else if as {
		return false
	}
	if slices.ContainsFunc(r.refs, func(other tableRef) bool { return other.alias == ref.alias }) {
		return false
	}
	r.refs = append(r.refs, ref)
	return true
}

// namedBy reports whether path is the end of the asset's MRN, part for part, so crm.orders is not taken for shop.orders.
func namedBy(a Asset, path []string) bool {
	parts := mrnPath(a)
	return len(path) <= len(parts) && slices.Equal(parts[len(parts)-len(path):], path)
}

func mrnPath(a Asset) []string {
	name := strings.ToLower(a.MRN)
	return strings.Split(name[strings.LastIndex(name, "/")+1:], ".")
}

// isWritten reports whether each part of a path that namedBy accepts and that has letters outside ASCII is the asset's to the letter. An MRN has only small letters, and Größe and größe are two tables, or two schemas.
func isWritten(a Asset, path []string) bool {
	parts := mrnPath(a)
	for i, n := range path {
		if !otherLetters(n) {
			continue
		}
		of, at := []string{a.Name[strings.LastIndex(a.Name, ".")+1:]}, len(parts)-len(path)+i
		if i < len(path)-1 {
			of = []string{a.Schema, a.Database}
			if len(parts) > 2 {
				of = of[min(1, len(parts)-2-at):][:1]
			}
			of = slices.DeleteFunc(of, func(s string) bool { return strings.ToLower(s) != parts[at] })
		}
		// What the catalogue does not know as it is written is only known by the MRN
		if len(of) == 0 {
			of = parts[at : at+1]
		}
		if !slices.Contains(of, n) {
			return false
		}
	}
	return true
}

// otherLetters reports whether a name has a character outside ASCII.
func otherLetters(name string) bool {
	return strings.ContainsFunc(name, func(r rune) bool { return r > unicode.MaxASCII })
}

// resolve finds the one catalogued column a path names, with its table, or nil when there is none or more than one.
func (r *countReader) resolve(path []string) (*Column, *Asset) {
	if len(path) == 0 || len(path) > 2 {
		return nil, nil
	}
	var (
		found *Column
		of    *Asset
	)
	for _, ref := range r.refs {
		if len(path) == 2 && path[0] != ref.alias {
			continue
		}
		for i := range ref.asset.Columns {
			c := &ref.asset.Columns[i]
			if !strings.EqualFold(c.Name, path[len(path)-1]) {
				continue
			}
			if found != nil {
				return nil, nil
			}
			found, of = c, ref.asset
		}
	}
	return found, of
}

// isOneColumn reports whether name is that of one catalogued column of the tables read, and of no other that differs in capitals alone.
func (r *countReader) isOneColumn(name string) bool {
	var found []string
	for _, ref := range r.refs {
		for _, c := range ref.asset.Columns {
			if strings.EqualFold(c.Name, name) {
				found = append(found, c.Name)
			}
		}
	}
	return len(found) == 1 && found[0] == name
}

// order reads ORDER BY over what the result shows already: a grouped column or period, an alias, a position or a count.
func (r *countReader) order(aliases map[string]int, groups grouping) bool {
	for {
		switch t := r.at(r.pos); {
		case t.kind == numberToken:
			r.pos++
		case t.text == "count" && r.at(r.pos+1) == (token{symbolToken, "("}):
			if c, ok := r.resultColumn(); !ok || c.anyLetters != "" {
				return false
			}
		default:
			from := groups.periods
			path, ok := r.period()
			if !ok {
				from = groups.columns
				path, ok = r.path()
			}
			if !ok {
				return false
			}
			c, of := r.resolve(path)
			_, given := aliases[path[0]]
			if !(len(path) == 1 && given) && (c == nil || !slices.Contains(from, groupedBy{c, of})) {
				return false
			}
		}
		if !r.take("asc") {
			r.take("desc")
		}
		if r.take("nulls") && !r.take("first") && !r.take("last") {
			return false
		}
		if !r.take(",") {
			return true
		}
	}
}

func (r *countReader) number() bool {
	if r.at(r.pos).kind != numberToken {
		return false
	}
	r.pos++
	return true
}
