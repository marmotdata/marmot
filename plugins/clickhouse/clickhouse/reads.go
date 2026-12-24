package clickhouse

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// Which tables a statement reads has to be known before anyone decides whether it may run, so nothing of it may run to find out. EXPLAIN PLAN and EXPLAIN QUERY TREE both run a subquery that gives one value and then say nothing of its table. EXPLAIN AST only parses. This file reads the names out of it and looks each up in system.tables. It knows what a syntax tree is made of, and whatever it does not know makes the plan incomplete. To allow more, teach it the word and never skip one it does not know.

// relation is a table as system.tables names it. view is set for one the catalogue lists as a view.
type relation struct {
	database string
	table    string
	view     bool
}

// maxViewDepth is how many views one above the other are followed.
const maxViewDepth = 16

// tableReader collects the tables a statement reads.
type tableReader struct {
	conn *cachedConn
	// found are the tables, in the order they were met.
	found []relation
	views map[relation]bool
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
	if err := r.functions(ctx, names.functions); err != nil {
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

// functions doubts a statement that calls anything but ClickHouse's own functions, because one somebody made can hold a query.
func (r *tableReader) functions(ctx context.Context, called []string) error {
	if len(called) == 0 {
		return nil
	}
	asked := slices.Clone(called)
	for _, name := range called {
		asked = append(asked, withoutCombinators(name)...)
	}
	rows, err := r.conn.conn.Query(r.conn.allow.apply(ctx, true, 0), "SELECT lower(name), toString(origin), is_aggregate FROM system.functions WHERE lower(name) IN (?)", asked)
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
	for _, name := range called {
		if f, ok := known[name]; ok {
			if !f.system {
				r.doubt("it calls a function somebody made")
			}
			continue
		}
		if !slices.ContainsFunc(withoutCombinators(name), func(base string) bool { return known[base].system && known[base].aggregate }) {
			r.doubt("it calls a function that is not known")
		}
	}
	return nil
}

// combinators are the endings that make another aggregate function of one, as in sumIf.
var combinators = []string{"if", "array", "map", "simplestate", "state", "merge", "mergestate", "foreach", "distinct", "ordefault", "ornull", "resample", "argmin", "argmax"}

// withoutCombinators are the functions a name can be made of, by taking endings off it.
func withoutCombinators(name string) []string {
	var out []string
	for _, c := range combinators {
		if base, ok := strings.CutSuffix(name, c); ok && base != "" {
			out = append(append(out, base), withoutCombinators(base)...)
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
	var wanted []string
	for _, n := range names.tables {
		wanted = append(wanted, n.name)
		for i := range len(n.name) {
			if n.name[i] == '.' {
				wanted = append(wanted, n.name[i+1:])
			}
		}
	}
	current, rows, err := r.lookUpTables(ctx, wanted)
	if err != nil {
		return r.lookup(ctx, err)
	}
	for _, n := range names.tables {
		var fits []tableRow
		for _, t := range rows {
			if n.name == t.database+"."+t.table || n.name == t.table && (t.database == current || t.temporary || view) {
				fits = append(fits, t)
			}
		}
		switch {
		case len(fits) == 0 && n.given:
			// It is what the statement calls something whose tables are in the tree
			continue
		case len(fits) == 0 && n.maybe && !view:
			// A column or a name for one stands after IN here. A table the user cannot see is one the user cannot read.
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
		return r.own(ctx, t.relation)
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
		return r.materialized(ctx, t.relation)
	}
	if t.asSelect == "" {
		r.doubt("what a view reads is not known")
		return nil
	}
	return r.lookup(ctx, r.read(ctx, t.asSelect, true, depth+1))
}

// materialized adds what a materialized view reads its rows from: the table it writes to, or itself where it keeps them.
func (r *tableReader) materialized(ctx context.Context, view relation) error {
	to, err := r.strings(ctx, "SELECT arrayJoin([target_database, target_table, toString(uuid)]) FROM system.tables WHERE database = ? AND name = ?", view.database, view.table)
	if err != nil {
		return r.lookup(ctx, err)
	}
	if len(to) != 3 || to[0] == "" || to[1] == "" {
		r.doubt("what a materialized view reads is not known")
		return nil
	}
	if to[0] == view.database && (to[1] == ".inner_id."+to[2] || to[1] == ".inner."+view.table) {
		view.view = true
		r.add(view)
		return nil
	}
	_, rows, err := r.lookUpTables(ctx, to[1:2])
	if err != nil {
		return r.lookup(ctx, err)
	}
	for _, t := range rows {
		if t.database == to[0] && t.table == to[1] && slices.Contains(ownDatabases, t.kind) && holdsItsRows(t.engine) {
			return r.own(ctx, t.relation)
		}
	}
	r.doubt("what a materialized view reads is not known")
	return nil
}

// own adds a table with rows of its own. A column that is worked out when it is read can look something up elsewhere.
func (r *tableReader) own(ctx context.Context, t relation) error {
	r.add(t)
	elsewhere, err := r.strings(ctx, `SELECT name FROM system.columns WHERE database = ? AND table = ? AND default_kind = 'ALIAS' AND match(default_expression, '(?i)\\bdict|\\bjoinget|\\bselect\\b|\\b(?:global|not|null)*in(?:ignoreset)?\\b') LIMIT 1`, t.database, t.table)
	if len(elsewhere) > 0 {
		r.doubt("a column of a table is worked out from another")
	}
	return r.lookup(ctx, err)
}

// tableName is a name in a statement that can be a table's.
type tableName struct {
	name string
	// given is set when the statement may have given the name to something else, such as a query after WITH, and maybe when it can be a column's as well.
	given, maybe bool
}

type statementNames struct {
	tables []tableName
	// functions are those called, in lower case.
	functions []string
}

// syntaxNode is one line of EXPLAIN AST with those below it.
type syntaxNode struct {
	kind, text, alias string
	children          []*syntaxNode
}

var (
	// syntaxLine is a line of the tree, such as "TableIdentifier shop.orders (alias o)". A name comes as it is, so readableNames has to hold for the statement.
	syntaxLine   = regexp.MustCompile(`^( *)([A-Za-z:]+)(?: (.*?))??(?: \(alias ([^()]*)\))?(?: \(children (\d+)\))?$`)
	readableName = regexp.MustCompile(`^[\pL\pM\pN_ .,:;#$%@/+*&|=<>?!~^-]+$`)
	// plainNodes are the parts of a tree that name no table and hide nothing. ColumnsApplyTransformer is not one, as it does not say what it applies, and neither is Set, as a setting can hold a query.
	plainNodes = strings.Fields(`SelectWithUnionQuery SelectIntersectExceptQuery SelectQuery ExpressionList Identifier Literal Asterisk QualifiedAsterisk
		ColumnsRegexpMatcher ColumnsListMatcher QualifiedColumnsRegexpMatcher QualifiedColumnsListMatcher ColumnsTransformerList ColumnsExceptTransformer ColumnsReplaceTransformer ColumnsReplaceTransformer::Replacement
		TablesInSelectQuery TablesInSelectQueryElement TableJoin ArrayJoin Subquery WithElement SampleRatio OrderByElement InterpolateElement WindowListElement WindowDefinition`)
	// inFunctions compare with a list, a query or the rows of a table that is only named.
	inFunctions = regexp.MustCompile(`^(?:global)?(?:not)?(?:null)?in(?:ignoreset)?$`)
	// readsByName are functions that read what an argument names.
	readsByName = regexp.MustCompile(`^(?:dict|joinget|file$|hascolumnintable$|catboost|evalml|model|predictxgboost$|__)`)
	// syntaxWords are what the tree calls a function and system.functions does not list.
	syntaxWords = []string{"lambda", "exists"}
	// ownRows are the table functions that make their rows themselves or of a query that is in the tree.
	ownRows = []string{"numbers", "numbers_mt", "zeros", "zeros_mt", "generateseries", "generate_series", "generaterandom", "values", "sqlstandardvalues", "null", "view"}
	// givenName is a name before AS and a bracket, which is how WITH names a query. Others stand there too, which does no harm.
	givenName = regexp.MustCompile(`(?i)([\w$]+)\s*(?:\([^()]*\)\s*)?\bas\s+(?:(?:not\s+)?materialized\s*)?\(`)
)

// namesIn takes the names of tables and functions out of a statement's syntax tree. It is false when some part is not known.
func namesIn(lines []string, statement string) (statementNames, bool) {
	var names statementNames
	code, whole := sqlText(statement, func(name string) bool { return readableName.MatchString(name) })
	root := parseSyntax(lines)
	if root == nil || !whole {
		return names, false
	}
	var given []string
	for _, m := range givenName.FindAllStringSubmatch(code, -1) {
		given = append(given, m[1])
	}
	withs, known := 0, true
	// An alias comes before a table of its name, one of a table after FROM and any after IN
	ofTables, aliases := map[string]bool{}, map[string]bool{}
	add := func(name string, maybe bool) {
		// sqlText writes a name that is no plain word as x
		isGiven := slices.Contains(given, name) || !plainName.MatchString(name) && slices.Contains(given, "x")
		names.tables = append(names.tables, tableName{name: name, given: isGiven, maybe: maybe})
	}
	var walk func(n *syntaxNode)
	walk = func(n *syntaxNode) {
		below := n.children
		if n.alias != "" {
			aliases[n.alias] = true
		}
		switch {
		case n.kind == "WithElement":
			withs++
		case n.kind == "TableExpression":
			if len(below) == 0 {
				known = false
				return
			}
			switch from := below[0]; from.kind {
			case "TableIdentifier":
				if from.text == "" || len(from.children) > 0 {
					known = false
				}
				add(from.text, false)
				if from.alias != "" && from.alias != from.text[strings.LastIndexByte(from.text, '.')+1:] {
					ofTables[from.alias], aliases[from.alias] = true, true
				}
				below = below[1:]
			case "Subquery":
			case "Function":
				if !slices.Contains(ownRows, strings.ToLower(from.text)) {
					known = false
				}
				below = append(slices.Clone(from.children), below[1:]...)
			default:
				known = false
			}
		case n.kind == "Function":
			name := strings.ToLower(n.text)
			if readsByName.MatchString(name) || name == "" {
				known = false
			}
			if !slices.Contains(syntaxWords, name) && !slices.Contains(names.functions, name) {
				names.functions = append(names.functions, name)
			}
			if inFunctions.MatchString(name) {
				if len(below) == 0 || len(below[0].children) != 2 {
					known = false
				} else if in := below[0].children[1]; in.kind == "Identifier" {
					add(in.text, true)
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
	for i, t := range names.tables {
		names.tables[i].given = t.given || ofTables[t.name] || t.maybe && aliases[t.name]
	}
	return names, known && len(given) >= withs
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
