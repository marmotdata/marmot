package clickhouse

import (
	"context"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Which tables a statement reads has to be known before anyone decides whether it may run, so nothing of it may run to find out. EXPLAIN PLAN and EXPLAIN QUERY TREE both run a subquery that gives one value and then say nothing of its table. EXPLAIN AST only parses. This file reads the names out of it and looks each up in system.tables. A plan is complete only when every part of the tree is of a kind that is known here and every name that can be a table's or a function's has its place. Whatever is left over makes it incomplete. To allow more, teach it the word and never skip one it does not know.

// relation is a table as system.tables names it. view is set for one the catalogue lists as a view.
type relation struct {
	database string
	table    string
	view     bool
}

// maxGiven is how many names a statement may give to its own queries before they are too many to look up.
const maxGiven = 100

// maxViewDepth is how many views one above the other are followed.
const maxViewDepth = 16

// tableReader collects the tables a statement reads.
type tableReader struct {
	conn *cachedConn
	// found are the tables, in the order they were met.
	found []relation
	views map[relation]bool
	// looked is how many names were looked up one by one.
	looked int
	// unsure is why the tables found may not be all, or empty.
	unsure string
}

func (r *tableReader) doubt(why string) {
	if r.unsure == "" {
		r.unsure = why
	}
}

func (r *tableReader) add(t relation) {
	if !slices.Contains(r.found, t) {
		r.found = append(r.found, t)
	}
}

// plan says what a statement reads. Its error is the server's when that cannot parse the statement.
func (r *tableReader) plan(ctx context.Context, config *Config, statement string) (*pluginsdk.QueryPlan, error) {
	if err := r.read(ctx, statement, false, 0); err != nil {
		return nil, err
	}
	if r.unsure != "" {
		log.Info().Str("reason", r.unsure).Msg("Cannot name every table a statement reads; it needs access to the whole source")
	}
	plan := &pluginsdk.QueryPlan{Incomplete: r.unsure != ""}
	for _, t := range r.found {
		plan.ReferencedMRNs = append(plan.ReferencedMRNs, relationMRN(config, t))
	}
	return plan, nil
}

// read adds the tables of one statement, or of a view's.
func (r *tableReader) read(ctx context.Context, statement string, view bool, depth int) error {
	lines, err := r.syntax(ctx, statement)
	if err != nil {
		return err
	}
	names, ok := namesIn(lines, statement)
	if !ok {
		r.doubt("its syntax tree has a part that is not known")
	}
	if err := r.functions(ctx, names); err != nil {
		return err
	}
	return r.tables(ctx, names, view, depth)
}

func (r *tableReader) syntax(ctx context.Context, statement string) ([]string, error) {
	return r.strings(ctx, "EXPLAIN AST "+statement)
}

// strings runs a statement that gives one column of text.
func (r *tableReader) strings(ctx context.Context, statement string, args ...any) ([]string, error) {
	rows, err := r.conn.conn.Query(r.conn.allow.apply(ctx, true, 0), statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// lookup turns the error of a look into the system tables into a doubt, unless the time is over.
func (r *tableReader) lookup(ctx context.Context, err error) error {
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		return errors.Join(ctx.Err(), err)
	}
	log.Debug().Err(err).Msg("Could not read ClickHouse's system tables to name what a statement reads")
	r.doubt("the system tables could not be read")
	return nil
}

// functions doubts a statement that calls anything but ClickHouse's own functions, because one somebody made can hold a query, or that hands one of them or one that reads something to another function by its name.
func (r *tableReader) functions(ctx context.Context, names statementNames) error {
	asked := map[string]bool{}
	for name := range names.functions {
		if len(name) > maxFunctionName {
			r.doubt("it calls a function that is not known")
			return nil
		}
		asked[name] = true
		for base := range withoutCombinators(name) {
			asked[base] = true
		}
	}
	for name := range names.passed {
		asked[name] = true
	}
	if len(asked) == 0 {
		return nil
	}
	rows, err := r.conn.conn.Query(r.conn.allow.apply(ctx, true, 0), "SELECT lower(name), toString(origin), is_aggregate FROM system.functions WHERE lower(name) IN (?)", slices.Collect(maps.Keys(asked)))
	if err != nil {
		return r.lookup(ctx, err)
	}
	defer rows.Close()
	type function struct{ system, aggregate bool }
	known := map[string]function{}
	for rows.Next() {
		var name, origin string
		var aggregate uint8
		if err := rows.Scan(&name, &origin, &aggregate); err != nil {
			return r.lookup(ctx, err)
		}
		f := function{system: origin == "System", aggregate: aggregate == 1}
		if before, ok := known[name]; ok {
			f.system, f.aggregate = f.system && before.system, f.aggregate || before.aggregate
		}
		known[name] = f
	}
	if err := rows.Err(); err != nil {
		return r.lookup(ctx, err)
	}
	for name := range names.functions {
		f, ok := known[name]
		if ok && !f.system {
			r.doubt("it calls a function somebody made")
		}
		if ok || slices.Contains(syntaxWords, name) {
			continue
		}
		made := false
		for base := range withoutCombinators(name) {
			made = made || known[base].system && known[base].aggregate
		}
		if !made {
			r.doubt("it calls a function that is not known")
		}
	}
	for name := range names.passed {
		if f, ok := known[name]; ok && (!f.system || readsByName.MatchString(name)) {
			r.doubt("a name it hands to a function can be that of another function")
		}
	}
	return nil
}

// combinators are the endings that make another aggregate function of one, as in sumIf.
var combinators = []string{"if", "array", "map", "simplestate", "state", "merge", "mergestate", "foreach", "distinct", "ordefault", "ornull", "resample", "argmin", "argmax"}

// maxFunctionName is longer than any function's name with the endings anyone gives it.
const maxFunctionName = 128

// withoutCombinators are the functions a name can be made of, by taking endings off it.
func withoutCombinators(name string) map[string]bool {
	out := map[string]bool{}
	for left := []string{name}; len(left) > 0; left = left[1:] {
		for _, c := range combinators {
			if base, ok := strings.CutSuffix(left[0], c); ok && base != "" && !out[base] {
				out[base] = true
				left = append(left, base)
			}
		}
	}
	return out
}

// tableRow is a table as system.tables has it.
type tableRow struct {
	relation
	engine, kind, asSelect string
	temporary              bool
}

// tables looks up each name. In a view an unqualified name says nothing of its database, and one that is not found may be out of the user's sight and read all the same.
func (r *tableReader) tables(ctx context.Context, names statementNames, view bool, depth int) error {
	if len(names.tables) == 0 {
		return nil
	}
	wanted := map[string]bool{}
	for _, n := range names.tables {
		wanted[n.name] = true
		for i := range len(n.name) {
			if n.name[i] == '.' {
				wanted[n.name[i+1:]] = true
			}
		}
	}
	current, rows, err := r.lookUpTables(ctx, slices.Collect(maps.Keys(wanted)))
	if err != nil {
		return r.lookup(ctx, err)
	}
	byName := map[string][]tableRow{}
	for _, t := range rows {
		byName[t.database+"."+t.table] = append(byName[t.database+"."+t.table], t)
		if t.database == current || t.temporary || view {
			byName[t.table] = append(byName[t.table], t)
		}
	}
	for _, n := range names.tables {
		fits := byName[n.name]
		switch {
		case len(fits) == 0 && n.given:
			// It is what the statement calls something whose tables are in the tree, unless there is a table of that name that system.tables keeps to itself
			if err := r.absent(ctx, n.name, view); err != nil {
				return err
			}
			continue
		case len(fits) == 0:
			r.doubt("a table it names was not found")
			continue
		case len(fits) > 1, n.given, fits[0].temporary, view && !strings.Contains(n.name, "."):
			r.doubt("a name in it can mean more than one table")
			continue
		}
		if err := r.table(ctx, fits[0], depth); err != nil {
			return err
		}
	}
	return nil
}

// absent doubts a name the statement gave to something else when it is that of a table too. A view names its tables with their database, so none of its own names can be one.
func (r *tableReader) absent(ctx context.Context, name string, view bool) error {
	switch {
	case view:
		return nil
	case strings.Contains(name, "."), r.looked == maxGiven:
		r.doubt("a name in it can mean more than one table")
		return nil
	}
	r.looked++
	var exists uint8
	if err := r.conn.conn.QueryRow(r.conn.allow.apply(ctx, true, 0), `EXISTS TABLE "`+name+`"`).Scan(&exists); err != nil {
		return r.lookup(ctx, err)
	}
	if exists != 0 {
		r.doubt("a name in it can mean more than one table")
	}
	return nil
}

func (r *tableReader) lookUpTables(ctx context.Context, names []string) (current string, tables []tableRow, err error) {
	rows, err := r.conn.conn.Query(r.conn.allow.apply(ctx, true, 0), `
		SELECT currentDatabase(), t.database, t.name, t.engine, d.engine, t.as_select, t.is_temporary
		FROM (SELECT database, name, engine, as_select, is_temporary FROM system.tables WHERE name IN (?)) AS t
		LEFT JOIN (SELECT name, engine FROM system.databases) AS d ON d.name = t.database`, names)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var t tableRow
		var temporary uint8
		if err := rows.Scan(&current, &t.database, &t.table, &t.engine, &t.kind, &t.asSelect, &temporary); err != nil {
			return "", nil, err
		}
		t.temporary = temporary == 1
		tables = append(tables, t)
	}
	return current, tables, rows.Err()
}

// ownDatabases are the kinds of database whose tables are their own. One of another kind can show a table that is elsewhere.
var ownDatabases = []string{"Atomic", "Ordinary", "Replicated", "Shared", "Memory"}

// holdsItsRows reports whether a table of that engine has rows of its own and reads them from nowhere else, as Merge, Distributed and Buffer do.
func holdsItsRows(engine string) bool {
	return strings.HasSuffix(engine, "MergeTree") || slices.Contains([]string{"Memory", "Log", "TinyLog", "StripeLog"}, engine)
}

// table adds a table, or those a view reads.
func (r *tableReader) table(ctx context.Context, t tableRow, depth int) error {
	if !slices.Contains(ownDatabases, t.kind) {
		r.doubt("a table is in a database of a kind that may show those of another")
		return nil
	}
	switch {
	case holdsItsRows(t.engine):
		return r.own(ctx, t.relation, depth)
	case t.engine != "View" && t.engine != "MaterializedView":
		r.doubt("a table's engine may read others")
		return nil
	case r.views[t.relation]:
		return nil
	case depth == maxViewDepth:
		r.doubt("a view is made of too many others")
		return nil
	}
	if r.views == nil {
		r.views = map[relation]bool{}
	}
	r.views[t.relation] = true
	if t.engine == "MaterializedView" {
		return r.materialized(ctx, t.relation, depth)
	}
	if t.asSelect == "" {
		r.doubt("what a view reads is not known")
		return nil
	}
	return r.lookup(ctx, r.read(ctx, t.asSelect, true, depth+1))
}

// materialized adds what a materialized view reads its rows from: the table it writes to, or itself where it keeps them.
func (r *tableReader) materialized(ctx context.Context, view relation, depth int) error {
	to, err := r.strings(ctx, "SELECT arrayJoin([target_database, target_table, toString(uuid)]) FROM system.tables WHERE database = ? AND name = ?", view.database, view.table)
	if err != nil {
		return r.lookup(ctx, err)
	}
	if len(to) != 3 || to[0] == "" || to[1] == "" {
		r.doubt("what a materialized view reads is not known")
		return nil
	}
	own := false
	if to[0] == view.database && (to[1] == ".inner_id."+to[2] || to[1] == ".inner."+view.table) {
		// Its rows are in a table of its own, which can read others like any table
		own = true
	}
	_, rows, err := r.lookUpTables(ctx, to[1:2])
	if err != nil {
		return r.lookup(ctx, err)
	}
	for _, t := range rows {
		if t.database == to[0] && t.table == to[1] && slices.Contains(ownDatabases, t.kind) && holdsItsRows(t.engine) {
			if own {
				view.view = true
				r.add(view)
				return r.columns(ctx, t.relation, depth)
			}
			return r.own(ctx, t.relation, depth)
		}
	}
	r.doubt("what a materialized view reads is not known")
	return nil
}

// own adds a table with rows of its own.
func (r *tableReader) own(ctx context.Context, t relation, depth int) error {
	if slices.Contains(r.found, t) {
		return nil
	}
	r.add(t)
	return r.columns(ctx, t, depth)
}

// columns reads what a table's columns are worked out from as a statement of its own. That can look something up elsewhere, and is done as rows are read: always for an ALIAS, and for a column added later for the rows from before.
func (r *tableReader) columns(ctx context.Context, t relation, depth int) error {
	workedOut, err := r.strings(ctx, "SELECT default_expression FROM system.columns WHERE database = ? AND table = ? AND default_expression != ''", t.database, t.table)
	if err != nil || len(workedOut) == 0 {
		return r.lookup(ctx, err)
	}
	if depth == maxViewDepth {
		r.doubt("a view is made of too many others")
		return nil
	}
	return r.lookup(ctx, r.read(ctx, "SELECT "+strings.Join(workedOut, ", "), true, depth+1))
}

// tableName is a name in a statement that can be a table's. given is set when the statement gave the name to something else, such as a query after WITH.
type tableName struct {
	name  string
	given bool
}

type statementNames struct {
	tables []tableName
	// functions are those called and passed the names that stand alone as an argument of one that takes a function, in lower case.
	functions, passed map[string]bool
}

// syntaxNode is one line of EXPLAIN AST with those below it.
type syntaxNode struct {
	kind, text, alias string
	children          []*syntaxNode
}

var (
	// syntaxLine is a line of the tree, such as "TableIdentifier shop.orders (alias o)". A name comes as it is, so readable has to hold for the statement.
	syntaxLine   = regexp.MustCompile(`^( *)([A-Za-z:]+)(?: (.*?))??(?: \(alias (.*?)\))?(?: \(children (\d+)\))?$`)
	readableName = regexp.MustCompile("^[^\"'`\\\\\\pC\\p{Zl}\\p{Zp}]+$")
	// plainNodes are the parts of a tree that name no table and hide nothing. ColumnsApplyTransformer is not one, as it does not say what it applies, and neither is Set, as a setting can hold a query.
	plainNodes = strings.Fields(`SelectWithUnionQuery SelectIntersectExceptQuery SelectQuery ExpressionList Identifier Literal Asterisk QualifiedAsterisk
		ColumnsRegexpMatcher ColumnsListMatcher QualifiedColumnsRegexpMatcher QualifiedColumnsListMatcher ColumnsTransformerList ColumnsExceptTransformer ColumnsReplaceTransformer ColumnsReplaceTransformer::Replacement
		TablesInSelectQuery TablesInSelectQueryElement TableJoin ArrayJoin Subquery WithElement SampleRatio OrderByElement InterpolateElement WindowListElement WindowDefinition`)
	// inFunctions compare with a list, a query or the rows of a table that is only named.
	inFunctions = regexp.MustCompile(`^(?:global)?(?:not)?(?:null)?in(?:ignoreset)?$`)
	// takesFunction are the functions an argument can hand another function by its name. To all others such a name is that of a column.
	takesFunction = regexp.MustCompile(`^(?:array|map).`)
	// readsByName are functions that read what an argument names.
	readsByName = regexp.MustCompile(`^(?:dict|joinget|file$|hascolumnintable$|catboost|evalml|model|predictxgboost$|__)`)
	// syntaxWords are what the tree calls a function and system.functions does not list, unless somebody made one of that name.
	syntaxWords = []string{"lambda", "exists"}
	// ownRows are the table functions that make their rows themselves or of a query that is in the tree.
	// Their names tell capitals apart, and Numbers can be a view that takes parameters.
	ownRows = []string{"numbers", "numbers_mt", "zeros", "zeros_mt", "generateSeries", "generate_series", "generateRandom", "values", "VALUES", "SQLStandardValues", "null", "view"}
)

const (
	maxTableName = 512
	maxDots      = 8
)

// readable reports whether a statement can be read from its tree, and gives its words. The tree has names and strings as they are, so none may look like the rest of a line. A string given by the codes of its characters can spell what is looked for here.
func readable(statement string) (sqlWords, bool) {
	words, err := syntax.read(statement)
	if err != nil || strings.Contains(statement, "(alias") || strings.Contains(statement, "(children") || strings.Contains(statement, `\x`) {
		return nil, false
	}
	for i, w := range words {
		if w.kind == kindName && !readableName.MatchString(w.name(statement)) || w.kind == kindWord && !w.exact || w.kind == kindText && words.at(i-1).is("x", "b") && words[i-1].to == w.from {
			return nil, false
		}
	}
	return words, true
}

// name is a word of the statement as it is written there, without quotes.
func (w sqlWord) name(statement string) string {
	return strings.Trim(statement[w.from:w.to], "\"`“”")
}

// given counts the names before AS and a bracket, which is how WITH names a query. Others stand there too, which does no harm.
func (words sqlWords) given(statement string) map[string]int {
	names := map[string]int{}
	for i := range words {
		if !words[i].is("as") {
			continue
		}
		next := i + 1
		if words.at(next).is("not") {
			next++
		}
		if words.at(next).is("materialized") {
			next++
		}
		if !words.at(next).sign("(") {
			continue
		}
		at := i - 1
		if words.at(at).sign(")") {
			for at--; at >= 0 && !words[at].sign("(") && !words[at].sign(")"); at-- {
			}
			at--
		}
		if w := words.at(at); w.kind == kindWord || w.kind == kindName {
			names[w.name(statement)]++
		}
	}
	return names
}

// namesIn takes the names of tables and functions out of a statement's syntax tree. It is false when some part is not known.
func namesIn(lines []string, statement string) (statementNames, bool) {
	names := statementNames{functions: map[string]bool{}, passed: map[string]bool{}}
	words, known := readable(statement)
	root := parseSyntax(lines)
	if root == nil || !known {
		return names, false
	}
	given, withs := words.given(statement), 0
	for _, times := range given {
		withs -= times
	}
	// ofTables are the aliases of tables, ofValues those of values and queries, and ofNames those of anything else, such as another name, which after IN can be a table's
	ofTables, ofValues, ofNames := map[string]bool{}, map[string]bool{}, map[string]bool{}
	from, in := map[string]bool{}, map[string]bool{}
	add := func(to map[string]bool, name string) {
		if name == "" || len(name) > maxTableName || strings.Count(name, ".") > maxDots {
			known = false
			return
		}
		to[name] = true
	}
	var walk func(n *syntaxNode)
	walk = func(n *syntaxNode) {
		below := n.children
		switch {
		case n.alias == "":
		case slices.Contains([]string{"Literal", "Function", "Subquery"}, n.kind):
			ofValues[n.alias] = true
		default:
			ofNames[n.alias] = true
		}
		switch {
		case n.kind == "WithElement":
			withs++
		case n.kind == "TableExpression":
			if len(below) == 0 {
				known = false
				return
			}
			switch t := below[0]; t.kind {
			case "TableIdentifier":
				if len(t.children) > 0 {
					known = false
				}
				add(from, t.text)
				if t.alias != "" && t.alias != t.text[strings.LastIndexByte(t.text, '.')+1:] {
					ofTables[t.alias] = true
				}
				below = below[1:]
			case "Subquery":
			case "Function":
				if !slices.Contains(ownRows, t.text) {
					known = false
				}
				below = append(slices.Clone(t.children), below[1:]...)
			default:
				known = false
			}
		case n.kind == "Function":
			name := strings.ToLower(n.text)
			if readsByName.MatchString(name) || name == "" {
				known = false
			}
			names.functions[name] = true
			compares := inFunctions.MatchString(name)
			if compares && (len(below) == 0 || len(below[0].children) != 2) {
				known = false
			}
			for _, list := range below {
				for i, c := range list.children {
					switch {
					case c.kind != "Identifier":
					case compares && i == 1:
						add(in, c.text)
					case takesFunction.MatchString(name):
						names.passed[strings.ToLower(c.text)] = true
					}
				}
			}
		case !slices.Contains(plainNodes, n.kind):
			known = false
		}
		for _, c := range below {
			walk(c)
		}
	}
	walk(root)
	for name := range from {
		names.tables = append(names.tables, tableName{name: name, given: given[name] > 0 || ofTables[name] || in[name] && ofValues[name]})
	}
	for name := range in {
		if ofNames[name] {
			known = false
		}
		if !from[name] {
			names.tables = append(names.tables, tableName{name: name, given: given[name] > 0 || ofTables[name] || ofValues[name]})
		}
	}
	slices.SortFunc(names.tables, func(a, b tableName) int { return strings.Compare(a.name, b.name) })
	return names, known && withs <= 0
}

// parseSyntax builds the tree from its lines, or gives nil when they do not add up to one.
func parseSyntax(lines []string) *syntaxNode {
	type open struct {
		node *syntaxNode
		left int
	}
	var path []open
	var root *syntaxNode
	for _, line := range lines {
		m := syntaxLine.FindStringSubmatch(line)
		if m == nil {
			return nil
		}
		depth := len(m[1])
		if (root == nil) != (depth == 0) || depth > len(path) {
			return nil
		}
		for _, done := range path[depth:] {
			if done.left != 0 {
				return nil
			}
		}
		path = path[:depth]
		n := &syntaxNode{kind: m[2], text: m[3], alias: m[4]}
		if root == nil {
			root = n
		} else {
			parent := &path[depth-1]
			parent.node.children = append(parent.node.children, n)
			parent.left--
		}
		children, err := strconv.Atoi("0" + m[5])
		if err != nil {
			return nil
		}
		path = append(path, open{n, children})
	}
	for _, done := range path {
		if done.left != 0 {
			return nil
		}
	}
	return root
}
