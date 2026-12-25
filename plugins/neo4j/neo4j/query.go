package neo4j

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Data queries are Cypher reads. Three things keep them reads: a lexical gate on the statement with comments, strings and quoted names removed, EXPLAIN, whose plan must say the statement is read-only, and a session opened in read access mode, which the server refuses to write through. The user the source signs in as is still the real boundary: give it read privileges only.

const (
	queryChunkRows = 500
	previewRows    = 10
)

var errReadOnly = errors.New("only a single read-only Cypher query can run through Marmot")

// syntax is how Cypher writes comments, strings and names.
var syntax = sqlSyntax{lineComments: []string{"//"}, returnEnds: true, flat: true, names: "`", texts: `'"`, escapes: `'"`}

// clauses are the words that change data, schema or the server or read outside the graph.
var clauses = strings.Fields("create merge delete detach set remove drop load foreach alter rename grant revoke deny start stop terminate enable show transactions insert finish")

var plainName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]*`)

// readProcedures are the procedures a query may call: they read the graph's schema, never its data.
var readProcedures = map[string]bool{
	"db.labels": true, "db.relationshiptypes": true, "db.propertykeys": true,
	"db.schema.visualization": true, "db.schema.nodetypeproperties": true, "db.schema.reltypeproperties": true,
}

// checked is a statement that passed the lexical gate.
type checked struct {
	cypher string
	// database is the one a leading USE clause names, or "".
	database string
	// unplanned is set when the statement calls a function that may read what no plan names.
	unplanned bool
	// takesEnds is set when it calls a function that gives the nodes at the ends of a relationship.
	takesEnds bool
}

// maxStatement is the longest statement in bytes, far more than people write.
const maxStatement = 100_000

// checkStatement runs the lexical gate and returns the statement without the semicolons after it. Neo4j first replaces every character written by its number, as in \u0027, anywhere in a statement, so the text with those replaced must pass as well, and it is the one that names the database.
func checkStatement(cypher string) (*checked, error) {
	if len(cypher) > maxStatement {
		return nil, fmt.Errorf("the statement is %d bytes long and Marmot runs none longer than %d", len(cypher), maxStatement)
	}
	out, err := checkText(cypher)
	if err != nil {
		return nil, err
	}
	plain := escaped.ReplaceAllStringFunc(cypher, func(m string) string {
		if len(m) < len(`\u0027`) {
			return m
		}
		n, _ := strconv.ParseUint(m[len(m)-4:], 16, 16)
		return string(rune(n))
	})
	if plain == cypher {
		return out, nil
	}
	read, err := checkText(plain)
	if err != nil {
		return nil, err
	}
	out.database, out.unplanned, out.takesEnds = read.database, out.unplanned || read.unplanned, out.takesEnds || read.takesEnds
	return out, nil
}

// escaped is a character by its number, or a backslash with the character it escapes, which begins no number.
var escaped = regexp.MustCompile(`(?s)\\(?:u+[0-9A-Fa-f]{4}|.)`)

func checkText(cypher string) (*checked, error) {
	words, err := syntax.read(cypher)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errReadOnly, err)
	}
	end, single := words.single()
	if !single {
		return nil, fmt.Errorf("%w: the text holds more than one statement", errReadOnly)
	}
	if end == 0 {
		return nil, fmt.Errorf("%w: the statement is empty", errReadOnly)
	}
	uses := 0
	for i, w := range words {
		switch {
		case words.isProperty(i):
		case w.is(clauses...):
			return nil, fmt.Errorf("%w: %s is not allowed", errReadOnly, strings.ToUpper(w.text))
		case w.is("use"):
			uses++
		case w.is("call"):
			// CALL { ... } and CALL (x) { ... } are subqueries, which the rest of the gate already covers
			if next := words.at(i + 1); !next.sign("{") && !next.sign("(") && !readProcedures[words.procedure(i+1)] {
				return nil, fmt.Errorf("%w: only the schema procedures db.labels, db.relationshipTypes, db.propertyKeys and db.schema.* can be called", errReadOnly)
			}
		}
	}

	unplanned := false
	takesEnds := words.called(func(name string) bool { return name == "startnode" || name == "endnode" })
	for _, function := range words.functions() {
		if function.runs() {
			return nil, fmt.Errorf("%w: the function %s is not allowed, it can run a statement of its own or reach outside the graph", errReadOnly, function.text())
		}
		unplanned = unplanned || !function.computes(cypher)
		takesEnds = takesEnds || isOneOf(function.text(), givingEnds)
	}

	out := &checked{cypher: strings.TrimSpace(cypher[:end]), unplanned: unplanned, takesEnds: takesEnds}
	if uses > 0 {
		if uses > 1 || !words.at(0).is("use") {
			return nil, fmt.Errorf("%w: USE may only start the statement", errReadOnly)
		}
		if out.database = words.database(cypher); out.database == "" {
			return nil, fmt.Errorf("%w: USE must name a database", errReadOnly)
		}
	}
	return out, nil
}

// isProperty reports whether the word at i is a property such as n.set or a parameter such as $remove, which is a name and not a clause. After a number a dot is part of it.
func (words sqlWords) isProperty(i int) bool {
	before, number := words.at(i-1), words.at(i-2)
	if before.to != words[i].from {
		return false
	}
	return before.sign("$") || before.sign(".") && (number.to != before.from || number.kind != kindNumber && !number.glued)
}

// computing are the functions, or with a dot at the end the namespaces, that only work with what they are given: Neo4j's own, those of APOC and those of Graph Data Science. readsMore are those among them that read nodes which no plan names.
var (
	computing = strings.Fields(`
coll. date. datetime. db.namefromelementid duration. graph. localdatetime. localtime. point. string. time. uuid. vector.
apoc.agg. apoc.any. apoc.bitwise. apoc.coll. apoc.convert. apoc.data. apoc.date. apoc.diff. apoc.hashing. apoc.json. apoc.label. apoc.map. apoc.math. apoc.node. apoc.nodes. apoc.number.
apoc.path. apoc.rel. apoc.schema. apoc.scoring. apoc.temporal. apoc.text. apoc.util. apoc.version apoc.meta.cypher. apoc.xml.parse
apoc.create.uuid apoc.create.uuidbase64 apoc.create.uuidbase64tohex apoc.create.uuidhextobase64 apoc.create.vnode apoc.create.vrelationship apoc.create.virtual.fromnode
gds.similarity. gds.alpha.similarity. gds.util.nan gds.util.infinity gds.util.isfinite gds.util.isinfinite gds.version`)
	readsMore = []string{"apoc.map.fromnodes", "apoc.hashing.fingerprintgraph"}
	// givingEnds are those that, given a relationship, also give the nodes at its ends, beside every startNode and endNode.
	givingEnds = []string{"apoc.agg.graph", "apoc.convert.tojson", "apoc.convert.tosortedjsonmap", "apoc.path.create", "apoc.text.tocypher"}
)

// running are the functions and namespaces that run a text, read files, addresses or the server's settings, or send data to somebody else.
var running = strings.Fields(`
genai. ai. apoc.cypher. apoc.agg.row apoc.periodic. apoc.load. apoc.import. apoc.export. apoc.static. apoc.ml. apoc.nlp. apoc.model. apoc.bolt. apoc.es. apoc.mongo. apoc.mongodb. apoc.couchbase. apoc.redis. apoc.gephi.`)

func isOneOf(function string, names []string) bool {
	return slices.ContainsFunc(names, func(n string) bool {
		return function == n || strings.HasSuffix(n, ".") && strings.HasPrefix(function, n)
	})
}

// functionName is the name of a function in the statement, a word for each part.
type functionName []sqlWord

// functions gives the functions called by a name with a namespace. One without is Neo4j's own, as nobody else can add one there.
func (words sqlWords) functions() []functionName {
	named := func(w sqlWord) bool { return w.kind == kindWord || w.kind == kindName }
	var out []functionName
	for i := range words {
		if !words[i].sign("(") || !named(words.at(i-1)) {
			continue
		}
		from := i - 1
		for words.at(from-1).sign(".") && named(words.at(from-2)) {
			from -= 2
		}
		var f functionName
		for at := from; at < i; at += 2 {
			f = append(f, words[at])
		}
		// The procedures have a check of their own
		if strings.Contains(f.text(), ".") && !words.at(from-1).is("call") {
			out = append(out, f)
		}
	}
	return out
}

// text is the name in small letters.
func (f functionName) text() string {
	parts := make([]string, len(f))
	for i, w := range f {
		parts[i] = w.text
	}
	return strings.Join(parts, ".")
}

// runs reports whether a function can be one of those in running. One right after a number may have lost its first letters to it.
func (f functionName) runs() bool { return f[0].glued || isOneOf(f.text(), running) }

// computes reports whether a function only works with what it is given. Letters beyond ASCII make it another name than it may look.
func (f functionName) computes(cypher string) bool {
	for _, w := range f {
		if strings.ContainsFunc(cypher[w.from:w.to], func(r rune) bool { return r >= utf8.RuneSelf }) {
			return false
		}
	}
	return isOneOf(f.text(), computing) && !isOneOf(f.text(), readsMore)
}

// procedure is the name of the procedure that begins at i, in small letters, or empty where that is not certain.
func (words sqlWords) procedure(i int) string {
	path := ""
	for ; ; i += 2 {
		w := words.at(i)
		if w.kind != kindWord || !w.exact {
			return ""
		}
		path += w.text
		if !words.at(i + 1).sign(".") {
			return path
		}
		path += "."
	}
}

// database is the one that USE names at the start of a statement, or empty.
func (words sqlWords) database(cypher string) string {
	w := words.at(1)
	if w.kind == kindName {
		return strings.ReplaceAll(cypher[w.from+1:w.to-1], "``", "`")
	}
	if w.kind != kindWord {
		return ""
	}
	name := plainName.FindString(cypher[w.from:])
	end := w.from + len(name)
	for _, next := range words[1:] {
		if next.to > end {
			// A name that goes on is another one, and graph.byName('x') is a function
			if next.from <= end || next.sign("(") || next.sign(".") {
				return ""
			}
			break
		}
	}
	return name
}

// prepare checks a statement and works out the database it runs on, which must be one the pipeline catalogues.
func (s *Source) prepare(ctx context.Context, config *Config, c conn, statement string) (*checked, *explained, error) {
	stmt, err := checkStatement(statement)
	if err != nil {
		return nil, nil, err
	}
	if stmt.database == "" {
		stmt.database = config.QueryDatabase
	}
	if stmt.database == "" {
		home, err := c.homeDatabase(ctx)
		if err != nil {
			return nil, nil, err
		}
		stmt.database = home
	}
	if !config.wantDatabase(stmt.database) {
		return nil, nil, fmt.Errorf("database %q is outside the databases this pipeline catalogues", stmt.database)
	}
	ex, err := c.explain(ctx, stmt.database, stmt.cypher)
	if err != nil {
		return nil, nil, fmt.Errorf("planning statement: %w", err)
	}
	if !ex.readOnly {
		return nil, nil, fmt.Errorf("%w: Neo4j plans it as a write", errReadOnly)
	}
	return stmt, ex, nil
}

// PlanQuery asks Neo4j for the statement's plan with EXPLAIN, which compiles it without running it, and names the labels and relationship types the plan reads.
func (s *Source) PlanQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	if _, err := checkStatement(req.Statement); err != nil {
		return nil, err
	}
	config, err := loadConfig(raw)
	if err != nil {
		return nil, err
	}
	c, err := s.open(ctx, config)
	if err != nil {
		return nil, err
	}
	defer c.close(ctx)
	stmt, ex, err := s.prepare(ctx, config, c, req.Statement)
	if err != nil {
		return nil, err
	}
	labels, types, complete := readsOf(ex.plan)
	plan := &pluginsdk.QueryPlan{Incomplete: !complete || stmt.unplanned || stmt.takesEnds && hasNamelessEnd(ex.plan)}
	for _, l := range labels {
		plan.ReferencedMRNs = append(plan.ReferencedMRNs, config.assetMRN(typeLabel, stmt.database, l))
	}
	for _, t := range types {
		plan.ReferencedMRNs = append(plan.ReferencedMRNs, config.assetMRN(typeRelationship, stmt.database, t))
	}
	return plan, nil
}

// namelessEnd is a node at the end of a relationship that the plan gives neither a name nor a label, because the pattern has none.
var namelessEnd = regexp.MustCompile(`\(\)<?-\[|\]->?\(\)`)

func hasNamelessEnd(n *planNode) bool {
	return n != nil && (namelessEnd.MatchString(n.Details) || slices.ContainsFunc(n.Children, hasNamelessEnd))
}

// planOperators are the operators whose reads the plugin understands. Any other operator marks the plan incomplete, since it may read what the plan does not name.
var planOperators = map[string]bool{}

func init() {
	for _, op := range strings.Fields(`
ProduceResults Projection Filter Limit ExhaustiveLimit Skip Sort PartialSort Top PartialTop Distinct OrderedDistinct
Aggregation EagerAggregation OrderedAggregation Eager Apply SemiApply AntiSemiApply SelectOrSemiApply SelectOrAntiSemiApply
LetSemiApply LetAntiSemiApply LetSelectOrSemiApply LetSelectOrAntiSemiApply RollUpApply ConditionalApply AntiConditionalApply
Optional Anti Argument ArgumentTracker CartesianProduct NodeHashJoin ValueHashJoin NodeLeftOuterHashJoin NodeRightOuterHashJoin
Union OrderedUnion Unwind CacheProperties EmptyResult EmptyRow ProjectEndpoints NullifyMetadata AssertSameNode AssertSameRelationship
TriadicSelection TriadicBuild TriadicFilter ProcedureCall
NodeByLabelScan IntersectionNodeByLabelsScan UnionNodeByLabelsScan
NodeIndexSeek NodeUniqueIndexSeek NodeIndexScan NodeIndexContainsScan NodeIndexEndsWithScan NodeIndexSeekByRange NodeUniqueIndexSeekByRange
MultiNodeIndexSeek AssertingMultiNodeIndexSeek
DirectedRelationshipTypeScan UndirectedRelationshipTypeScan DirectedUnionRelationshipTypesScan UndirectedUnionRelationshipTypesScan
DirectedRelationshipIndexSeek UndirectedRelationshipIndexSeek DirectedRelationshipIndexScan UndirectedRelationshipIndexScan
DirectedRelationshipIndexContainsScan UndirectedRelationshipIndexContainsScan DirectedRelationshipIndexEndsWithScan UndirectedRelationshipIndexEndsWithScan
DirectedRelationshipIndexSeekByRange UndirectedRelationshipIndexSeekByRange
NodeCountFromCountStore RelationshipCountFromCountStore
Expand(All) Expand(Into) OptionalExpand(All) OptionalExpand(Into) VarLengthExpand(All) VarLengthExpand(Into) VarLengthExpand(Pruning)
BFSPruningVarExpand ShortestPath`) {
		planOperators[op] = true
	}
}

var (
	// relPattern finds a relationship in a plan's details, such as -[r:KNOWS|LIKES]-> or -[anon_0*]-.
	relPattern = regexp.MustCompile(`-\[([^\]]*)\]-`)
	// nodeEnd finds the variable at each end of a relationship pattern.
	nodeEnd = regexp.MustCompile(`\(([A-Za-z_][A-Za-z0-9_]*)\)-\[|\]->?\(([A-Za-z_][A-Za-z0-9_]*)\)`)
	// labelPredicate finds var:Label, var:A&B or var:A|B, written without a space after the colon, unlike a map entry.
	labelPredicate = regexp.MustCompile("([A-Za-z_][A-Za-z0-9_]*):(" + name + `(?:[&|]` + name + `)*)`)
	typeList       = regexp.MustCompile(`:(` + name + `(?:\|` + name + `)*)`)
)

const name = "(?:`(?:[^`]|``)+`|[A-Za-z_][A-Za-z0-9_]*)"

// readsOf walks a plan and returns the labels and relationship types it reads, and whether those are everything it reads. Every node at either end of a relationship it expands must carry a label somewhere in the plan, or the statement could read nodes of any label.
func readsOf(root *planNode) (labels, types []string, complete bool) {
	if root == nil {
		return nil, nil, false
	}
	complete = true
	labelSet, typeSet, labelled := map[string]bool{}, map[string]bool{}, map[string]bool{}
	var ends []string
	var walk func(n *planNode)
	walk = func(n *planNode) {
		op := n.Operator
		if i := strings.IndexByte(op, '@'); i >= 0 {
			op = op[:i]
		}
		op = strings.TrimPrefix(op, "Partitioned")
		if !planOperators[op] {
			complete = false
		}
		details := n.Details
		if op == "ProcedureCall" {
			// The gate lets only schema procedures through; their arguments name nothing.
			details = ""
		}
		var rest strings.Builder
		last := 0
		for _, m := range relPattern.FindAllStringSubmatchIndex(details, -1) {
			rest.WriteString(details[last:m[0]])
			last = m[1]
			inner := details[m[2]:m[3]]
			t := typeList.FindStringSubmatch(inner)
			if t == nil {
				complete = false
				continue
			}
			for _, name := range splitNames(t[1]) {
				typeSet[name] = true
			}
		}
		rest.WriteString(details[last:])
		for _, m := range nodeEnd.FindAllStringSubmatch(details, -1) {
			for _, v := range m[1:] {
				if v != "" {
					ends = append(ends, v)
				}
			}
		}
		// Scans, seeks and count lookups must name what they read.
		leafReads := strings.Contains(op, "Scan") || strings.Contains(op, "Seek") || strings.Contains(op, "CountStore")
		found := false
		for _, m := range labelPredicate.FindAllStringSubmatch(rest.String(), -1) {
			expr := m[2]
			for _, l := range splitNames(expr) {
				labelSet[l] = true
			}
			labelled[m[1]] = true
			found = true
		}
		if leafReads && !found && len(typeSet) == 0 {
			complete = false
		}
		if op == "NodeCountFromCountStore" && !found {
			complete = false
		}
		for _, c := range n.Children {
			walk(c)
		}
	}
	walk(root)
	for _, v := range ends {
		if !labelled[v] {
			complete = false
		}
	}
	return sortedKeys(labelSet), sortedKeys(typeSet), complete
}

var namePattern = regexp.MustCompile(name)

// splitNames splits a label or type expression on & or | and unquotes each name.
func splitNames(expr string) []string {
	var out []string
	for _, part := range namePattern.FindAllString(expr, -1) {
		if strings.HasPrefix(part, "`") {
			part = strings.ReplaceAll(part[1:len(part)-1], "``", "`")
		}
		out = append(out, part)
	}
	return out
}

// stampPattern keeps only characters safe to show in Neo4j's transaction listing.
var stampPattern = regexp.MustCompile(`[^A-Za-z0-9@._:+-]`)

// ExecuteQuery runs the statement in a read transaction and streams its rows back in chunks, the first carrying the columns. The transaction's metadata names the caller, so SHOW TRANSACTIONS and the query log show who asked.
func (s *Source) ExecuteQuery(ctx context.Context, raw pluginsdk.RawConfig, req pluginsdk.QueryRequest, emit func(pluginsdk.QueryResultChunk) error) error {
	if _, err := checkStatement(req.Statement); err != nil {
		return err
	}
	config, err := loadConfig(raw)
	if err != nil {
		return err
	}
	c, err := s.open(ctx, config)
	if err != nil {
		return err
	}
	defer c.close(ctx)
	stmt, _, err := s.prepare(ctx, config, c, req.Statement)
	if err != nil {
		return err
	}
	meta := map[string]any{"app": "marmot", "marmot_identity": stampPattern.ReplaceAllString(req.Identity, "_")}

	var sent int64
	first := true
	chunk := pluginsdk.QueryResultChunk{}
	err = c.stream(ctx, stmt.database, stmt.cypher, nil, meta, func(keys []string, values []any) (bool, error) {
		if first {
			first = false
			chunk.Columns = make([]pluginsdk.QueryColumn, len(keys))
			for i, k := range keys {
				chunk.Columns[i] = pluginsdk.QueryColumn{Name: k}
			}
		}
		if values == nil {
			return false, nil
		}
		if req.MaxRows > 0 && sent >= req.MaxRows {
			return false, nil
		}
		row := make([]any, len(values))
		for i, v := range values {
			row[i] = plain(v)
		}
		chunk.Rows = append(chunk.Rows, row)
		sent++
		if len(chunk.Rows) >= queryChunkRows {
			if err := emit(chunk); err != nil {
				return false, err
			}
			chunk = pluginsdk.QueryResultChunk{}
		}
		return req.MaxRows <= 0 || sent < req.MaxRows, nil
	})
	if err != nil {
		return err
	}
	// The first chunk is always sent, even empty, so the columns reach the host for a result with no rows.
	if len(chunk.Rows) > 0 || chunk.Columns != nil {
		return emit(chunk)
	}
	return nil
}

// FetchSampleData returns the properties of up to ten nodes of a label. The values are whatever people wrote into the graph.
func (s *Source) FetchSampleData(ctx context.Context, raw pluginsdk.RawConfig, a *pluginsdk.Asset) ([]string, [][]any, error) {
	if a == nil || a.Type != typeLabel {
		return nil, nil, errors.New("only node labels can be previewed")
	}
	database, _ := a.Metadata["database"].(string)
	label, _ := a.Metadata["label"].(string)
	if database == "" || label == "" {
		return nil, nil, errors.New("the asset does not say which database and label it is")
	}
	config, err := loadConfig(raw)
	if err != nil {
		return nil, nil, err
	}
	if !config.wantDatabase(database) {
		return nil, nil, fmt.Errorf("database %q is outside the databases this pipeline catalogues", database)
	}
	c, err := s.open(ctx, config)
	if err != nil {
		return nil, nil, err
	}
	defer c.close(ctx)

	cypher := fmt.Sprintf("MATCH (n:%s) RETURN properties(n) AS properties LIMIT %d", quoteName(label), previewRows)
	var nodes []map[string]any
	err = c.stream(ctx, database, cypher, nil, map[string]any{"app": "marmot", "marmot": "preview"}, func(_ []string, values []any) (bool, error) {
		if values == nil {
			return false, nil
		}
		if props, ok := values[0].(map[string]any); ok {
			nodes = append(nodes, props)
		}
		return true, nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("previewing %s in %s: %w", label, database, err)
	}
	keys := map[string]bool{}
	for _, n := range nodes {
		for k := range n {
			keys[k] = true
		}
	}
	columns := sortedKeys(keys)
	rows := make([][]any, 0, len(nodes))
	for _, n := range nodes {
		row := make([]any, len(columns))
		for i, k := range columns {
			row[i] = plain(n[k])
		}
		rows = append(rows, row)
	}
	return columns, rows, nil
}

// quoteName backtick-quotes a label, relationship type or property name, doubling any backtick in it.
func quoteName(s string) string {
	return "`" + strings.ReplaceAll(s, "`", "``") + "`"
}
