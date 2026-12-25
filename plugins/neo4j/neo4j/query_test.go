package neo4j

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/neo4j/neo4j-go-driver/v5/neo4j/dbtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckStatement(t *testing.T) {
	allowed := map[string]string{
		"MATCH (n:Person) RETURN n":                                          "",
		"MATCH (n:Person) RETURN n;":                                         "",
		"match (n) where n.name = 'CREATE (x)' return n":                     "",
		"MATCH (n:`DELETE`) RETURN n.set, n.remove, $merge":                  "",
		"// DROP everything\nMATCH (n) RETURN count(n)":                      "",
		"MATCH (c:Company) CALL { WITH c MATCH (c)--(p) RETURN p } RETURN p": "",
		"MATCH (c:Company) CALL (c) { MATCH (c)--(p) RETURN p } RETURN p":    "",
		"CALL db.labels() YIELD label RETURN label":                          "",
		"CALL db.schema.visualization()":                                     "",
		"USE movies MATCH (n) RETURN n":                                      "movies",
		"use `my-db` MATCH (n) RETURN n":                                     "my-db",
	}
	for stmt, db := range allowed {
		c, err := checkStatement(stmt)
		if assert.NoError(t, err, stmt) {
			assert.Equal(t, db, c.database, stmt)
		}
	}
	c, err := checkStatement("MATCH (n) RETURN n;  ")
	require.NoError(t, err)
	assert.Equal(t, "MATCH (n) RETURN n", c.cypher)

	refused := []string{
		"CREATE (n:Person)",
		"MATCH (n) DETACH DELETE n",
		"MATCH (n) SET n.x = 1",
		"MATCH (n) REMOVE n:Person",
		"MERGE (n:Person {name: 'a'})",
		"LOAD CSV FROM 'file:///x.csv' AS row RETURN row",
		"MATCH (n) FOREACH (x IN [1] | SET n.y = x)",
		"CALL apoc.create.node(['X'], {})",
		"CALL dbms.killQueries(['1'])",
		"CALL db.createLabel('X')",
		"MATCH (n) CALL { CREATE (m) } RETURN n",
		"MATCH (n) CALL { WITH n DELETE n } IN TRANSACTIONS",
		"SHOW USERS",
		"DROP INDEX x",
		"MATCH (n) RETURN n; MATCH (m) DELETE m",
		"MATCH (n) RETURN n /* unclosed",
		"MATCH (n) WHERE n.x = 'unclosed RETURN n",
		"USE graph.byName('x') MATCH (n) RETURN n",
		"MATCH (n) USE other RETURN n",
		"",
		"  ;",
	}
	for _, stmt := range refused {
		_, err := checkStatement(stmt)
		assert.ErrorIs(t, err, errReadOnly, stmt)
	}
}

func op(name, details string, children ...*planNode) *planNode {
	return &planNode{Operator: name + "@neo4j", Details: details, Children: children}
}

func TestReadsOf(t *testing.T) {
	cases := []struct {
		name     string
		plan     *planNode
		labels   []string
		types    []string
		complete bool
	}{
		{"label scan", op("ProduceResults", "n", op("NodeByLabelScan", "n:Person")), []string{"Person"}, nil, true},
		{"index seek", op("ProduceResults", "n", op("NodeIndexSeek", "RANGE INDEX n:Person(name) WHERE name = $autostring_0, cache[n.name]")), []string{"Person"}, nil, true},
		{"typed expand with both ends labelled", op("ProduceResults", "a",
			op("Filter", "b.name = $autostring_0 AND b:Person AND a:Person", op("DirectedRelationshipTypeScan", "(a)-[r:KNOWS]->(b)"))),
			[]string{"Person"}, []string{"KNOWS"}, true},
		{"unlabelled end", op("ProduceResults", "c, p",
			op("Expand(All)", "(c)-[anon_0:MAKES]->(p)", op("NodeByLabelScan", "c:Company"))),
			[]string{"Company"}, []string{"MAKES"}, false},
		{"type union", op("ProduceResults", "p",
			op("Filter", "p:Product AND x:Person", op("DirectedUnionRelationshipTypesScan", "(x)-[r:BOUGHT|MAKES]->(p)"))),
			[]string{"Person", "Product"}, []string{"BOUGHT", "MAKES"}, true},
		{"label intersection, quoted", op("ProduceResults", "n", op("IntersectionNodeByLabelsScan", "n:Person&`Weird Label`")), []string{"Person", "Weird Label"}, nil, true},
		{"all nodes", op("ProduceResults", "n", op("AllNodesScan", "n")), nil, nil, false},
		{"count of every node", op("ProduceResults", "c", op("NodeCountFromCountStore", "count( () ) AS c")), nil, nil, false},
		{"untyped variable length", op("ProduceResults", "p",
			op("ShortestPath", "p = (a)-[anon_0*]-(b)", op("NodeByLabelScan", "a:Person"), op("NodeByLabelScan", "b:Company"))),
			[]string{"Company", "Person"}, nil, false},
		{"count of a label", op("ProduceResults", "c", op("NodeCountFromCountStore", "count( (:Open) ) AS c")), []string{"Open"}, nil, true},
		{"count of two labels, quoted", op("ProduceResults", "c", op("NodeCountFromCountStore", "count( (:Open), (:`Weird ) AS (:x)`) ) AS c")), []string{"Open", "Weird ) AS (:x)"}, nil, true},
		{"count of a label beside every node", op("ProduceResults", "c", op("NodeCountFromCountStore", "count( (:Open), () ) AS c")), nil, nil, false},
		{"count written in an unknown way", op("ProduceResults", "c", op("NodeCountFromCountStore", "count( (:!Open) ) AS c")), nil, nil, false},
		{"count of a type from a label", op("ProduceResults", "c", op("RelationshipCountFromCountStore", "count( (:Open)-[:KNOWS|LIKES]->() ) AS `count(*)`")), []string{"Open"}, []string{"KNOWS", "LIKES"}, true},
		{"count of a type to a label", op("ProduceResults", "c", op("RelationshipCountFromCountStore", "count( ()-[:KNOWS]->(:Open) ) AS c")), []string{"Open"}, []string{"KNOWS"}, true},
		{"count of a type", op("ProduceResults", "c", op("RelationshipCountFromCountStore", "count( ()-[:KNOWS]->() ) AS c")), nil, []string{"KNOWS"}, true},
		{"count of every type from a label", op("ProduceResults", "c", op("RelationshipCountFromCountStore", "count( (:Open)-[]->() ) AS c")), nil, nil, false},
		{"count of every relationship", op("ProduceResults", "c", op("RelationshipCountFromCountStore", "count( ()-->() ) AS c")), nil, nil, false},
		{"count of a label beside a scan of every node", op("CartesianProduct", "", op("NodeCountFromCountStore", "count( (:Open) ) AS c"), op("AllNodesScan", "n")), []string{"Open"}, nil, false},
		{"node by id", op("ProduceResults", "n", op("NodeByIdSeek", "n WHERE id(n) = $autoint_0")), nil, nil, false},
		{"schema procedure", op("ProduceResults", "label", op("ProcedureCall", "db.labels() :: (label :: STRING)")), nil, nil, true},
		{"no plan", nil, nil, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			labels, types, complete := readsOf(c.plan)
			assert.Equal(t, fmt.Sprint(c.labels), fmt.Sprint(labels))
			assert.Equal(t, fmt.Sprint(c.types), fmt.Sprint(types))
			assert.Equal(t, c.complete, complete)
		})
	}
}

// A node that a relationship brings in counts as labelled only when no row gets into the result without the label.
func TestOnlyALabelThatIsDemandedCounts(t *testing.T) {
	scan := op("DirectedRelationshipTypeScan", "(a)-[:KNOWS]->(b)")
	filtered := func(predicate string) *planNode {
		return op("ProduceResults", "b", op("Filter", predicate, scan))
	}
	open := op("Filter", "a:Open", scan)
	expand := op("Expand(All)", "(a)-[:KNOWS]->(b)", op("Argument", "a"))
	cases := []struct {
		name     string
		plan     *planNode
		complete bool
	}{
		{"alone", filtered("a:Open AND b:Open"), true},
		{"in brackets with other parts", filtered("a.id > $autoint_0 AND (a:Open AND (b:Open AND b.id = $autoint_1))"), true},
		{"beside an OR in brackets", filtered("(a.id = $a OR a.id = $b) AND b:Open|Secret AND a:Open"), true},
		{"quoted label", filtered("a:Open AND b:`An AND label`"), true},
		{"negated", filtered("NOT b:Open AND a:Open"), false},
		{"negated in brackets", filtered("NOT (a.x AND b:Open) AND a:Open"), false},
		{"one side of an OR", filtered("a:Open AND (b:Open OR b.word IS NOT NULL)"), false},
		{"OR without brackets", filtered("a:Open AND a.x OR a.y AND b:Open"), false},
		{"XOR", filtered("a:Open AND b:Open AND a.x XOR a.y"), false},
		{"compared", filtered("b:Open = false AND a:Open"), false},
		{"tested for null", filtered("(b:Open) IS NOT NULL AND a:Open"), false},
		{"within a CASE", filtered("a:Open AND CASE WHEN a.x AND b:Open AND a.y THEN a.z ELSE a.w END"), false},
		{"within a text", filtered(`a:Open AND a.x = "\" AND b:Open AND \""`), false},
		{"within a quoted name", filtered("a:Open AND a.` AND b:Open AND `"), false},
		{"any label", filtered("a:Open AND b:%"), false},
		{"another node", filtered("a:Open AND bb:Open"), false},
		{"projected", op("ProduceResults", "b, o", op("Projection", "b:Open AS o", open)), false},
		{"aggregated", op("ProduceResults", "o, w", op("EagerAggregation", "b:Open AS o, collect(b.word) AS w", open)), false},
		{"in another branch", op("SemiApply", "", open, op("Filter", "b:Open", op("Argument", "b"))), false},
		{"in its own branch", op("SemiApply", "", op("NodeByLabelScan", "a:Open"), op("Filter", "b:Open", expand)), true},
		{"above a join", op("Filter", "b:Open", op("Apply", "", op("NodeByLabelScan", "a:Open"), expand)), true},
		{"of a node scanned under the same name", op("Apply", "", op("EagerAggregation", "collect(b.word) AS w", open), op("NodeByLabelScan", "b:Open")), false},
		{"of another node under the same name", op("Filter", "b:Open", op("Projection", "a AS b, b.word AS w", open)), false},
		{"of another node brought in later", op("Filter", "b:Open", op("Expand(All)", "(a)-[:KNOWS]->(b)", op("Projection", "b.word AS w", open))), false},
		{"of another node in another branch", op("Filter", "c:Open AND b:Open", op("Apply", "",
			op("Projection", "b.word AS w", open), op("DirectedRelationshipTypeScan", "(c)-[:KNOWS]->(b)"))), false},
		{"in an optional expand", op("OptionalExpand(All)", "(a)-[:KNOWS]->(b) WHERE b:Open", op("NodeByLabelScan", "a:Open")), true},
		{"in the name of a node", op("OptionalExpand(All)", "(`x WHERE b:Open AND c`)-[:`K`]->(b) WHERE b.id = $autoint_0", op("NodeByLabelScan", "`x WHERE b:Open AND c`:Open")), false},
		{"nodes with other letters", op("Filter", "a:Open", op("DirectedRelationshipTypeScan", "(a)-[:KNOWS]->(é)")), false},
		{"nodes with quoted names", op("Filter", "a:Open", op("DirectedRelationshipTypeScan", "(a)-[:KNOWS]->(`b:Open`)")), false},
		{"both sides of an undirected scan", op("Filter", "b:Open", op("UndirectedRelationshipTypeScan", "(a)-[:KNOWS]-(b)")), false},
		{"many steps without a name", op("Filter", "a:Open", op("VarLengthExpand(All)", "(b)<-[:KNOWS*..3]-(a)", op("NodeByLabelScan", "b:Open"))), true},
		{"many steps, pruned", op("Filter", "a:Open", op("VarLengthExpand(Pruning,BFS,All)", "(b)<-[:KNOWS*..3]-(a) ", op("NodeByLabelScan", "b:Open"))), true},
		{"many steps with a name", op("Filter", "a:Open", op("VarLengthExpand(All)", "(b)<-[r:KNOWS*..3]-(a)", op("NodeByLabelScan", "b:Open"))), false},
		{"shortest path in an expression", op("Projection", "nodes(shortestPath((a)-[:KNOWS*..5]->(b))) AS w", op("NodeByLabelScan", "a:Open")), false},
		{"path of two relationships", op("Projection", "(a)-[r]->(b)-[s]->(c) AS p", op("Filter", "a:Open AND c:Open",
			op("Expand(All)", "(b)-[s:KNOWS]->(c)", op("Filter", "b:Open", op("DirectedRelationshipTypeScan", "(a)-[r:KNOWS]->(b)"))))), true},
		{"scan that names nothing beside one that does", op("CartesianProduct", "", op("NodeByLabelScan", "a:Open"), op("NodeByLabelScan", "b")), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, complete := readsOf(c.plan)
			assert.Equal(t, c.complete, complete)
		})
	}
}

// The statements ran on Neo4j 2026.11.0 against nodes labelled Open and one labelled Secret, and gives_secret is set for those whose rows held what only the Secret node has.
func TestPlansOfAServer(t *testing.T) {
	file, err := os.ReadFile("testdata/plans_2026.11.jsonl")
	require.NoError(t, err)
	whole := map[string]bool{
		"MATCH p = shortestPath((a:Open {id: 1})-[:KNOWS*..5]->(b:Open {id: 4})) RETURN length(p)": true,
		"MATCH p = (a:Open)-[:KNOWS*1..3]->(b:Open) RETURN length(p)":                              true,
	}
	secret, ordinary := 0, 0
	for line := range strings.Lines(string(file)) {
		var c struct {
			Statement   string
			Ordinary    bool
			GivesSecret bool `json:"gives_secret"`
			Plan        *planNode
		}
		require.NoError(t, json.Unmarshal([]byte(line), &c))
		f := newFake()
		f.plan = &explained{readOnly: true, plan: c.Plan}
		plan, err := sourceWith(f).PlanQuery(context.Background(), baseConfig(), pluginsdk.QueryRequest{Statement: c.Statement})
		require.NoError(t, err, c.Statement)
		if c.GivesSecret {
			secret++
			assert.True(t, plan.Incomplete || slices.Contains(plan.ReferencedMRNs, "mrn://asset/node-label/neo4j@prod/neo4j.secret"), c.Statement)
		}
		if c.Ordinary {
			ordinary++
			assert.Equal(t, whole[c.Statement], plan.Incomplete, c.Statement)
		}
	}
	assert.NotZero(t, secret)
	assert.NotZero(t, ordinary)
}

func TestANameThatAPlanGivesToOthersLeavesItOpen(t *testing.T) {
	for statement, open := range map[string]bool{
		"MATCH (anon_0:Open)-[r:KNOWS]->() RETURN r":             true,
		"MATCH (`anon_12`:Open)-[r:KNOWS]->() RETURN r":          true,
		`MATCH (\u0061non_0:Open)-[r:KNOWS]->() RETURN r`:        true,
		"MATCH (`  b@1`:Open)-[:KNOWS]->(b) RETURN b":            true,
		"MATCH (`a  b@1`:Open)-[:KNOWS]->(ab) RETURN ab":         true,
		"MATCH (`\\u0020 b@1`:Open)-[:KNOWS]->(b) RETURN b":      true,
		"MATCH (anon:Open) RETURN anon.name AS `Name of anon_0`": false,
		"MATCH (n:Open) WHERE n.name = '  b@1' RETURN n":         false,
	} {
		c, err := checkStatement(statement)
		require.NoError(t, err, statement)
		assert.Equal(t, open, c.unplanned, statement)
	}
}

func TestPlanQueryNamesWhatThePlanReads(t *testing.T) {
	f := newFake()
	f.plan = &explained{readOnly: true, plan: op("ProduceResults", "a",
		op("Filter", "a:Person AND b:Company", op("DirectedRelationshipTypeScan", "(a)-[r:WORKS_AT]->(b)")))}
	raw := baseConfig()
	plan, err := sourceWith(f).PlanQuery(context.Background(), raw, pluginsdk.QueryRequest{Statement: "MATCH (a:Person)-[r:WORKS_AT]->(b:Company) RETURN a"})
	require.NoError(t, err)
	assert.False(t, plan.Incomplete)
	assert.Equal(t, []string{
		"mrn://asset/node-label/neo4j@prod/neo4j.company",
		"mrn://asset/node-label/neo4j@prod/neo4j.person",
		"mrn://asset/relationship-type/neo4j@prod/neo4j.works_at",
	}, plan.ReferencedMRNs)

	plan, err = sourceWith(f).PlanQuery(context.Background(), raw, pluginsdk.QueryRequest{Statement: "USE movies MATCH (a:Person) RETURN a"})
	require.NoError(t, err)
	assert.Contains(t, plan.ReferencedMRNs, "mrn://asset/node-label/neo4j@prod/movies.person", "USE decides the database in the MRN")
}

func TestQueriesRefuseWhatIsNotARead(t *testing.T) {
	f := newFake()
	f.plan = &explained{readOnly: false, plan: op("ProduceResults", "n")}
	s := sourceWith(f)
	_, err := s.PlanQuery(context.Background(), baseConfig(), pluginsdk.QueryRequest{Statement: "MATCH (n) RETURN n"})
	assert.ErrorContains(t, err, "plans it as a write")
	err = s.ExecuteQuery(context.Background(), baseConfig(), pluginsdk.QueryRequest{Statement: "MATCH (n) RETURN n"}, func(pluginsdk.QueryResultChunk) error { return nil })
	assert.ErrorContains(t, err, "plans it as a write")
	assert.Empty(t, f.streams, "nothing ran")

	raw := baseConfig()
	raw["databases"] = []any{"neo4j"}
	_, err = sourceWith(newFake()).PlanQuery(context.Background(), raw, pluginsdk.QueryRequest{Statement: "USE system SHOW USERS"})
	assert.ErrorIs(t, err, errReadOnly)
	_, err = sourceWith(newFake()).PlanQuery(context.Background(), raw, pluginsdk.QueryRequest{Statement: "USE other MATCH (n) RETURN n"})
	assert.ErrorContains(t, err, "outside the databases")
}

func TestExecuteQueryStreamsCappedRows(t *testing.T) {
	f := newFake()
	var rows []map[string]any
	for i := range 1200 {
		rows = append(rows, row("n", int64(i)))
	}
	f.rows[key("neo4j", "MATCH (n:Item) RETURN n.i AS n")] = rows
	var got []pluginsdk.QueryResultChunk
	err := sourceWith(f).ExecuteQuery(context.Background(), baseConfig(), pluginsdk.QueryRequest{Statement: "MATCH (n:Item) RETURN n.i AS n", MaxRows: 1001, Identity: "user:ada@example.com"},
		func(c pluginsdk.QueryResultChunk) error { got = append(got, c); return nil })
	require.NoError(t, err)
	total := 0
	for _, c := range got {
		total += len(c.Rows)
	}
	assert.Equal(t, 1001, total)
	assert.Equal(t, []pluginsdk.QueryColumn{{Name: "n"}}, got[0].Columns)
	assert.Equal(t, "user:ada@example.com", f.metas[0]["marmot_identity"])

	got = nil
	f.rows[key("neo4j", "MATCH (n:Empty) RETURN n")] = nil
	err = sourceWith(f).ExecuteQuery(context.Background(), baseConfig(), pluginsdk.QueryRequest{Statement: "MATCH (n:Empty) RETURN n"},
		func(c pluginsdk.QueryResultChunk) error { got = append(got, c); return nil })
	require.NoError(t, err)
	require.Len(t, got, 1, "an empty result still sends its columns")
}

func TestFetchSampleData(t *testing.T) {
	f := newFake()
	f.rows[key("db1", "MATCH (n:`Person`) RETURN properties(n) AS properties LIMIT 10")] = []map[string]any{
		row("properties", map[string]any{"name": "Ada", "born": int64(1815)}),
		row("properties", map[string]any{"name": "Bob", "employee_id": "E1"}),
	}
	asset := &pluginsdk.Asset{Type: typeLabel, Metadata: map[string]any{"database": "db1", "label": "Person"}}
	cols, rows, err := sourceWith(f).FetchSampleData(context.Background(), baseConfig(), asset)
	require.NoError(t, err)
	assert.Equal(t, []string{"born", "employee_id", "name"}, cols)
	assert.Equal(t, [][]any{{int64(1815), nil, "Ada"}, {nil, "E1", "Bob"}}, rows)

	_, _, err = sourceWith(f).FetchSampleData(context.Background(), baseConfig(), &pluginsdk.Asset{Type: typeRelationship})
	assert.Error(t, err)
	raw := baseConfig()
	raw["databases"] = []any{"neo4j"}
	_, _, err = sourceWith(f).FetchSampleData(context.Background(), raw, asset)
	assert.ErrorContains(t, err, "outside the databases")
	_, _, err = sourceWith(f).FetchSampleData(context.Background(), baseConfig(), &pluginsdk.Asset{Type: typeLabel, Metadata: map[string]any{"database": "neo4j", "label": "A`B"}})
	require.NoError(t, err)
	assert.Contains(t, f.streams[len(f.streams)-1], "MATCH (n:`A``B`)", "a backtick in a label cannot leave the quoted name")
}

func TestPlain(t *testing.T) {
	ts := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	assert.Equal(t, "2026-01-02T03:04:05Z", plain(ts))
	assert.Equal(t, "2026-01-02", plain(dbtype.Date(ts)))
	assert.Equal(t, map[string]any{"labels": []string{"Person"}, "properties": map[string]any{"name": "Ada"}},
		plain(dbtype.Node{Labels: []string{"Person"}, Props: map[string]any{"name": "Ada"}}))
	assert.Equal(t, map[string]any{"type": "KNOWS", "properties": map[string]any{}}, plain(dbtype.Relationship{Type: "KNOWS"}))
	assert.Equal(t, map[string]any{"srid": int64(4326), "x": 1.5, "y": 2.5}, plain(dbtype.Point2D{X: 1.5, Y: 2.5, SpatialRefId: 4326}))
	assert.Equal(t, []any{int64(1), "a", nil}, plain([]any{int64(1), "a", nil}))
	assert.Equal(t, "AQI=", plain([]byte{1, 2}))
}

// Text that the server reads as code must not pass for part of a comment, a string or a name.
func TestWhereCommentsAndStringsEnd(t *testing.T) {
	for _, s := range []string{
		"MATCH (n) // a\rDELETE n",
		`MATCH (n) WHERE n.a = '\u0027 DELETE n //' RETURN n`,
		`MATCH (n) \u0044ELETE n`,
		// For Neo4j the string ends at the \u0027
		`MATCH (n) WHERE n.a = 'it\u0027s' RETURN n`,
		`MATCH (n) F\u0131NISH`,
		"MATCH (n) WHERE n.a = 1.5e3DELETE n",
		"MATCH (n) WHERE n.a = 0x1DELETE n",
		"MATCH (n) WHERE n.a = 1.DELETE n",
		"MATCH (n) WHERE n.a = 'x'DELETE n",
		"MATCH (n) WITH n AS `x`DELETE x",
		"MATCH (n)\vDELETE\vn",
		"MATCH (n)\u00a0DELETE\u00a0n",
		"MATCH (n) F\u0131NISH",
		"MATCH (n) DE/* a */TACH DELETE n",
		"MATCH (n) RETURN n UNION USE`other`MATCH (m) RETURN m",
	} {
		_, err := checkStatement(s)
		assert.Error(t, err, s)
	}
	for _, s := range []string{
		`MATCH (n) WHERE n.a CONTAINS '\u00B0' RETURN n`,
		"MATCH (n) // delete\r\nRETURN n",
		"MATCH (n) WHERE n.a1.set > 1.5e3 AND n.delete = $remove RETURN n.create_date, n.settings",
		"MATCH (n:Set1) RETURN n.a = 'DELETE' AS `set`",
		"MATCH (n) RETURN 2 AS offset, n.gr\u00f6\u00dfe",
	} {
		_, err := checkStatement(s)
		assert.NoError(t, err, s)
	}
}

func TestEveryVariationIsRefused(t *testing.T) {
	refused := func(s string) bool {
		_, err := checkStatement(s)
		return err != nil
	}
	refusesEveryVariation(t, syntax, refused, "create ( n )", "match ( n ) detach delete n", "match ( n ) where n . a = # delete n", "match ( n ) set n . a = #", "match ( n ) where n . a = 'it\\'s' remove n . b", "match ( n ) return n ; match ( m ) return m", "call {apoc} . {create} . {node} ( # )", "call db . {createLabel} ( 'a' )", "match ( n ) use other return n", "return {apoc} . {cypher} . {runFirstColumnSingle} ( 'a' )", "show users", "load csv from 'a' as b return b")
	// Cypher has other comments than SQL
	refusesNothingEveryday(t, func(s string) bool { return refused(strings.ReplaceAll(s, "--", "//")) }, "MATCH (a)-[:KNOWS*1..3]->(b) RETURN a.name, b {.name, .age}", "MATCH (n) RETURN [x IN range(1, 10) WHERE x % 2 = 0 | x ^ 2]")
}

func TestDatabaseThatUseNames(t *testing.T) {
	for statement, want := range map[string]string{"USE a RETURN 1": "a", "USE /* b */ a.b-c // d\nRETURN 1": "a.b-c", "USE `a``b` RETURN 1": "a`b", "USE a": "a"} {
		c, err := checkStatement(statement)
		if assert.NoError(t, err, statement) {
			assert.Equal(t, want, c.database, statement)
		}
	}
	for _, statement := range []string{"USE", "USE 1 RETURN 1", "USE m\u00fcnchen RETURN 1", `USE ne\u006f4j RETURN 1`, "USE graph.byName ('x') RETURN 1", "USE graph . byName('x') RETURN 1"} {
		_, err := checkStatement(statement)
		assert.ErrorIs(t, err, errReadOnly, statement)
	}
}

func TestWhatFunctionsMayDo(t *testing.T) {
	const passes, unplanned, refused = "passes", "unplanned", "refused"
	for want, calls := range map[string][]string{
		passes: {
			"count(n)", "date.truncate('month', n.at)", "datetime.fromEpochMillis(1)", "Point.Distance(a, b)", "duration.between(a, b)", "vector.similarity.cosine(a, b)", "coll.sort(a)", "string.join(a, ',')",
			"apoc.text.join(a, ',')", "apoc.coll.toSet(a)", "apoc.map.merge(a, b)", "apoc.date.format(1)", "apoc.convert.toJson(n)", "apoc.number.exact.add('1', '2')", "apoc.meta.cypher.type(a)", "apoc.version()", "apoc.xml.parse(a)", "apoc.create.uuid()", "apoc . text . join(a, ',')",
			"\u00a0apoc.text.join(a, ',')", "[1, 2][0..size(a)]", "a[b..size(a)]", "n.kind IN (['a'])", "n.a1.b + (1)", "gds.similarity.cosine(a, b)", "gds.util.isFinite(a)", "gds.util.NaN()",
		},
		unplanned: {
			"gds.util.asNode(1)", "gds.util.asNodes([1])", "gds.util.nodeProperty('g', 1, 'a')", "apoc.map.fromNodes('A', 'b')", "apoc.hashing.fingerprintGraph()", "apoc.meta.nodes.count(['A'])", "apoc.something.new(1)", "apoc.trigger.nodesByLabel(a, 'b')", "apoc.ttl.config()",
			"custom.mine('a')", "date.truncate(shop.other(1))", "`shop`.`other`(1)", "`shop.other`(1)", "apoc.te\u017ft(1)", "apoc.te\u017ft.join(1)", "apoc.versions(1)", "shop.m\u00fcnchen(1)",
		},
		refused: {
			"apoc.cypher.runFirstColumnSingle('LOAD CSV FROM \"file:///a\" AS l RETURN l', {})", "apoc.cypher.runFirstColumnMany('RETURN 1', {})", "APOC . `cypher` /* a */ . runFirstColumnSingle ('RETURN 1', {})",
			"`apoc.cypher`.runFirstColumnSingle('RETURN 1', {})", "`apoc.cypher.runFirstColumnSingle`('RETURN 1', {})", "[1..apoc.cypher.runFirstColumnSingle('RETURN 1', {})]", "shop.other(apoc.cypher.runFirstColumnSingle('RETURN 1', {}))",
			`apoc.\u0063ypher.runFirstColumnSingle('RETURN 1', {})`, `sh\u006fp.other(1)`, "apoc.agg.row(a, 'b')", "apoc.load.json('a')", "apoc.static.get('a')", "genai.vector.encode('a', 'b', {})", "ai.text.embed('a', 'b', {})",
		},
	} {
		for _, call := range calls {
			c, err := checkStatement("MATCH (n) RETURN " + call)
			got := passes
			if err != nil {
				assert.ErrorIs(t, err, errReadOnly, call)
				assert.ErrorContains(t, err, "the function ", call)
				got = refused
			} else if c.unplanned {
				got = unplanned
			}
			assert.Equal(t, want, got, call)
		}
	}
}

func TestAPlanIsIncompleteWhereAFunctionMayReadMore(t *testing.T) {
	f := newFake()
	f.plan = &explained{readOnly: true, plan: op("ProduceResults", "a", op("NodeByLabelScan", "a:Person"))}
	for statement, want := range map[string]bool{"MATCH (a:Person) RETURN gds.similarity.cosine(a.x, a.y)": false, "MATCH (a:Person) RETURN gds.util.asNode(a.id)": true, "MATCH (a:Person) RETURN shop.other(a)": true} {
		plan, err := sourceWith(f).PlanQuery(t.Context(), baseConfig(), pluginsdk.QueryRequest{Statement: statement})
		require.NoError(t, err, statement)
		assert.Equal(t, want, plan.Incomplete, statement)
		assert.Equal(t, []string{"mrn://asset/node-label/neo4j@prod/neo4j.person"}, plan.ReferencedMRNs, statement)
	}
}

// Neo4j shows a node that the pattern does not name as (), so its plan does not tell the label of what these give.
func TestAPlanIsIncompleteWhereAFunctionGivesANamelessNode(t *testing.T) {
	for _, c := range []struct {
		details, returns string
		incomplete       bool
	}{
		{"(a)-[r:KNOWS]->()", "endNode(r).word", true}, {"(a)<-[r:KNOWS]-()", "`startNode` (r).word", true}, {"()-[r:KNOWS]->(a)", "apoc.rel.startNode(r).word", true}, {"()<-[r:KNOWS]-(a)", "ENDNODE(r)", true},
		{"(a)-[r:KNOWS]->()", "apoc.convert.toJson(r)", true}, {"(a)-[r:KNOWS]->()", "e\\u006edNode(r)", true},
		{"(a)-[r:KNOWS]->()", "r.since", false}, {"(a)-[r:KNOWS]->()", "r.endNode", false}, {"(a)-[r:KNOWS]->()", "apoc.text.join(r.a, ',')", false}, {"(a)-[r:KNOWS]->(b)", "endNode(r).word", false},
	} {
		f := newFake()
		f.plan = &explained{readOnly: true, plan: op("ProduceResults", "a", op("Filter", "a:Person AND b:Person", op("Expand(All)", c.details, op("NodeByLabelScan", "a:Person"))))}
		plan, err := sourceWith(f).PlanQuery(t.Context(), baseConfig(), pluginsdk.QueryRequest{Statement: "MATCH (a:Person)-[r:KNOWS]-() RETURN " + c.returns})
		require.NoError(t, err, c.returns)
		assert.Equal(t, c.incomplete, plan.Incomplete, "%s %s", c.details, c.returns)
	}
}

func TestALongStatementIsRefused(t *testing.T) {
	_, err := checkStatement("RETURN '" + strings.Repeat("a", maxStatement-9) + "'")
	assert.NoError(t, err)
	_, err = checkStatement("RETURN '" + strings.Repeat("a", maxStatement) + "'")
	assert.ErrorContains(t, err, "none longer than")
}
