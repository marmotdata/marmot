package neo4j

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Data queries are Cypher reads. Three things keep them reads: a lexical gate on the statement with comments, strings and quoted names removed, EXPLAIN, whose plan must say the statement is read-only, and a session opened in read access mode, which the server refuses to write through. The user the source signs in as is still the real boundary: give it read privileges only.

const (
	queryChunkRows = 500
	previewRows    = 10
)

var errReadOnly = errors.New("only a single read-only Cypher query can run through Marmot")

var (
	// gateWord is a word the gate looks for: a clause that changes data, schema or the server or reads outside the graph, CALL or USE.
	gateWord = regexp.MustCompile(`^(?:CREATE|MERGE|DELETE|DETACH|SET|REMOVE|DROP|LOAD|FOREACH|ALTER|RENAME|GRANT|REVOKE|DENY|START|STOP|TERMINATE|ENABLE|SHOW|TRANSACTIONS|INSERT|FINISH|CALL|USE)$`)
	// afterNumber is a number that runs into one, as in 1.5e3DELETE.
	afterNumber = regexp.MustCompile(`^[0-9][0-9A-Z_]*?(CREATE|MERGE|DELETE|DETACH|SET|REMOVE|DROP|LOAD|FOREACH|ALTER|RENAME|GRANT|REVOKE|DENY|START|STOP|TERMINATE|ENABLE|SHOW|TRANSACTIONS|INSERT|FINISH|CALL|USE)$`)
	leadingUse  = regexp.MustCompile(`(?i)^\s*USE\s+`)
	plainName   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9._-]*`)
	procName    = regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_.]*)`)
)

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
}

// checkStatement runs the lexical gate and returns the statement without a trailing semicolon. A character may be written as \u0027 anywhere in a statement, so one that stands for a character the gate looks at must pass that way too, unless it then leaves something open.
func checkStatement(cypher string) (*checked, error) {
	out, err := checkText(cypher)
	if err != nil {
		return nil, err
	}
	if plain := escaped.ReplaceAllStringFunc(cypher, func(m string) string {
		n, _ := strconv.ParseUint(m[len(m)-4:], 16, 16)
		return string(rune(n))
	}); plain != cypher {
		if _, err := checkText(plain); err != nil && !errors.Is(err, errOpen) {
			return nil, err
		}
	}
	return out, nil
}

var (
	// escaped is a character by its number.
	escaped = regexp.MustCompile(`\\u+[0-9A-Fa-f]{4}`)
	errOpen = fmt.Errorf("%w", errReadOnly)
)

// span is a word the gate looks for and where it stands.
type span struct {
	word       string
	start, end int
}

// gateWords finds the words the gate looks for in what codeOf left. A word ends where a character stands that is no letter, mark, digit or underscore, whatever blank that is.
func gateWords(code string) []span {
	var out []span
	inWord := func(r rune) bool { return r == '_' || unicode.In(r, unicode.L, unicode.M, unicode.N) }
	for i := 0; i < len(code); {
		if r, size := utf8.DecodeRuneInString(code[i:]); !inWord(r) {
			i += size
			continue
		}
		end := strings.IndexFunc(code[i:], func(r rune) bool { return !inWord(r) })
		if end < 0 {
			end = len(code) - i
		}
		// Some letters outside ASCII become one inside it in capitals
		word := strings.ToUpper(strings.ToLower(code[i : i+end]))
		start := i
		i += end
		if m := afterNumber.FindStringSubmatch(word); m != nil {
			out = append(out, span{m[1], start, i})
			continue
		}
		// A property such as n.set or a parameter such as $remove is a name, not a clause. After a number a dot is part of it.
		if gateWord.MatchString(word) && (start == 0 || code[start-1] != '$' && (code[start-1] != '.' || afterDigits(code[:start-1]))) {
			out = append(out, span{word, start, i})
		}
	}
	return out
}

// afterDigits reports whether code ends in a number, and not in a name with a digit at its end.
func afterDigits(code string) bool {
	word := code[strings.LastIndexFunc(code, func(r rune) bool { return r != '_' && !unicode.In(r, unicode.L, unicode.M, unicode.N) })+1:]
	return word != "" && word[0] >= '0' && word[0] <= '9'
}

func checkText(cypher string) (*checked, error) {
	code, err := codeOf(cypher)
	if err != nil {
		return nil, err
	}
	trimmed := strings.TrimRight(code, " \t\r\n")
	if strings.HasSuffix(trimmed, ";") {
		trimmed = strings.TrimRight(strings.TrimSuffix(trimmed, ";"), " \t\r\n")
	}
	if strings.TrimSpace(trimmed) == "" {
		return nil, fmt.Errorf("%w: the statement is empty", errReadOnly)
	}
	if strings.Contains(trimmed, ";") {
		return nil, fmt.Errorf("%w: the text holds more than one statement", errReadOnly)
	}
	uses := 0
	for _, found := range gateWords(trimmed) {
		if found.word == "USE" {
			uses++
			continue
		}
		if found.word != "CALL" {
			return nil, fmt.Errorf("%w: %s is not allowed", errReadOnly, found.word)
		}
		rest := strings.TrimLeft(trimmed[found.end:], " \t\r\n")
		// CALL { ... } and CALL (x) { ... } are subqueries, which the rest of the gate already covers.
		if strings.HasPrefix(rest, "{") || strings.HasPrefix(rest, "(") {
			continue
		}
		m := procName.FindStringSubmatch(rest)
		if m == nil || !readProcedures[strings.ToLower(m[1])] {
			return nil, fmt.Errorf("%w: only the schema procedures db.labels, db.relationshipTypes, db.propertyKeys and db.schema.* can be called", errReadOnly)
		}
	}

	out := &checked{cypher: strings.TrimSpace(cypher[:len(trimmed)])}
	if uses > 0 {
		lead := leadingUse.FindStringIndex(trimmed)
		if lead == nil || uses > 1 {
			return nil, fmt.Errorf("%w: USE may only start the statement", errReadOnly)
		}
		rest := cypher[lead[1]:]
		switch {
		case strings.HasPrefix(rest, "`"):
			end := strings.Index(rest[1:], "`")
			for end >= 0 && strings.HasPrefix(rest[1+end+1:], "`") {
				next := strings.Index(rest[1+end+2:], "`")
				if next < 0 {
					end = -1
					break
				}
				end += 2 + next
			}
			if end < 0 {
				return nil, fmt.Errorf("%w: a quoted name is not closed", errReadOnly)
			}
			out.database = strings.ReplaceAll(rest[1:1+end], "``", "`")
		default:
			name := plainName.FindString(rest)
			after := strings.TrimLeft(rest[len(name):], " \t")
			if name == "" || strings.HasPrefix(after, "(") {
				return nil, fmt.Errorf("%w: USE must name a database", errReadOnly)
			}
			out.database = name
		}
	}
	return out, nil
}

// codeOf returns a statement with comments, strings and backtick-quoted names overwritten, byte for byte the same length, so what is left is keywords, plain names and punctuation.
func codeOf(cypher string) (string, error) {
	out := []byte(cypher)
	fill := func(from, to int, with byte) {
		for i := from; i < to && i < len(out); i++ {
			if out[i] != '\n' {
				out[i] = with
			}
		}
	}
	for i := 0; i < len(cypher); {
		switch {
		case strings.HasPrefix(cypher[i:], "//"):
			// A carriage return ends the line too
			end := strings.IndexAny(cypher[i:], "\r\n")
			if end < 0 {
				end = len(cypher) - i
			}
			fill(i, i+end, ' ')
			i += end
		case strings.HasPrefix(cypher[i:], "/*"):
			end := strings.Index(cypher[i+2:], "*/")
			if end < 0 {
				return "", fmt.Errorf("%w: a comment is not closed", errOpen)
			}
			fill(i, i+end+4, ' ')
			i += end + 4
		case cypher[i] == '\'' || cypher[i] == '"':
			quote := cypher[i]
			j := i + 1
			for ; j < len(cypher); j++ {
				if cypher[j] == '\\' {
					j++
					continue
				}
				if cypher[j] == quote {
					break
				}
			}
			if j >= len(cypher) {
				return "", fmt.Errorf("%w: a string is not closed", errOpen)
			}
			fill(i, j+1, '\'')
			i = j + 1
		case cypher[i] == '`':
			j := i + 1
			for ; j < len(cypher); j++ {
				if cypher[j] == '`' {
					if j+1 < len(cypher) && cypher[j+1] == '`' {
						j++
						continue
					}
					break
				}
			}
			if j >= len(cypher) {
				return "", fmt.Errorf("%w: a quoted name is not closed", errOpen)
			}
			fill(i, j+1, '`')
			i = j + 1
		default:
			i++
		}
	}
	return string(out), nil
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
	plan := &pluginsdk.QueryPlan{Incomplete: !complete}
	for _, l := range labels {
		plan.ReferencedMRNs = append(plan.ReferencedMRNs, config.assetMRN(typeLabel, stmt.database, l))
	}
	for _, t := range types {
		plan.ReferencedMRNs = append(plan.ReferencedMRNs, config.assetMRN(typeRelationship, stmt.database, t))
	}
	return plan, nil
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
