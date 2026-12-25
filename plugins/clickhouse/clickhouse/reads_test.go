package clickhouse

import (
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

func TestParseSyntaxTakesOnlyAWholeTree(t *testing.T) {
	whole := []string{"SelectWithUnionQuery (children 1)", " ExpressionList (children 2)", "  Literal 'a (children 3)' (alias x)", "  Function f (children 1)", "   ExpressionList"}
	root := parseSyntax(whole)
	require.NotNil(t, root)
	assert.Equal(t, "x", root.children[0].children[0].alias)
	assert.Equal(t, "f", root.children[0].children[1].text)
	for name, lines := range map[string][]string{
		"empty":             nil,
		"one is missing":    whole[:4],
		"one is too many":   append(append([]string{}, whole...), "   ExpressionList"),
		"two trees":         append(append([]string{}, whole...), "Literal 1"),
		"one level skipped": {"SelectQuery (children 1)", "  Literal 1"},
		"not a line of it":  {"SelectQuery (children 1)", " Literal 'a", "b'"},
	} {
		assert.Nil(t, parseSyntax(lines), name)
	}
}

func TestNamesInDoubtsWhatItDoesNotKnow(t *testing.T) {
	tree := func(from string) []string {
		return []string{"SelectQuery (children 1)", " TablesInSelectQuery (children 1)", "  TablesInSelectQueryElement (children 1)", "   TableExpression (children 1)", "    " + from}
	}
	names, ok := namesIn(tree("TableIdentifier shop.orders (alias o)"), "SELECT 1 FROM shop.orders o")
	assert.True(t, ok)
	assert.Equal(t, []tableName{{name: "shop.orders"}}, names.tables)
	for statement, from := range map[string]string{
		"SELECT 1 FROM something new":              "TableSomething orders",
		"SELECT 1 FROM merge('shop', '.*')":        "Function merge",
		"SELECT 1 FROM \"orders (alias payroll)\"": "TableIdentifier orders (alias payroll)",
		"SELECT 1 FROM `orders (children 0)`":      "TableIdentifier orders (children 0)",
		"SELECT 1 FROM \"orders (alias\" o":        "TableIdentifier orders (alias (alias o)",
		"SELECT 1 FROM \"orders (children\"":       "TableIdentifier orders (children",
		"SELECT 1 FROM \"a\nb\"":                   "TableIdentifier a",
	} {
		_, ok := namesIn(tree(from), statement)
		assert.False(t, ok, statement)
	}
}

func TestWithoutCombinators(t *testing.T) {
	assert.Contains(t, withoutCombinators("sumif"), "sum")
	assert.Len(t, withoutCombinators("x"+strings.Repeat("mergestate", 12)), 24)
	assert.Contains(t, withoutCombinators("uniqarraydistinctif"), "uniq")
	assert.Empty(t, withoutCombinators("if"))
	assert.Empty(t, withoutCombinators("lower"))
}

var readsSeed = []string{
	`DROP DATABASE IF EXISTS reads`, `DROP DATABASE IF EXISTS "reads.b"`, `DROP FUNCTION IF EXISTS reads_salary`, `DROP FUNCTION IF EXISTS reads_plus`, `DROP USER IF EXISTS reads_only`,
	`CREATE DATABASE reads`, `CREATE DATABASE "reads.b"`,
	`CREATE TABLE reads.orders (id Int64, status Nullable(String), big Nullable(Int32)) ENGINE = MergeTree ORDER BY id`,
	`CREATE TABLE reads.payroll (id Int64, salary Int64, name String, PROJECTION "reads.orders" (SELECT name, count() GROUP BY name)) ENGINE = MergeTree ORDER BY id`,
	`INSERT INTO reads.orders SELECT number, if(number % 3 = 0, NULL, 'x'), number FROM numbers(1000)`,
	`INSERT INTO reads.payroll SELECT number, 1000 + number, 'name ' || toString(number % 5) FROM numbers(50000)`,
	`CREATE TABLE reads."a.b" (id Int64) ENGINE = MergeTree ORDER BY id`,
	`CREATE TABLE reads."b.c" (id Int64) ENGINE = MergeTree ORDER BY id`,
	`CREATE TABLE "reads.b".c (id Int64) ENGINE = MergeTree ORDER BY id`,
	`CREATE TABLE reads."état" (id Int64) ENGINE = MergeTree ORDER BY id`,
	`CREATE TABLE reads."orders (alias payroll)" (id Int64) ENGINE = MergeTree ORDER BY id`,
	`CREATE TABLE reads."orders (alias" (id Int64) ENGINE = MergeTree ORDER BY id`,
	`CREATE TABLE reads."orders (children" (id Int64) ENGINE = MergeTree ORDER BY id`,
	`CREATE TABLE reads.files (file String, id Int64) ENGINE = MergeTree ORDER BY id`,
	`CREATE TABLE reads.held (id Int64) ENGINE = Memory`,
	`CREATE TABLE reads.logged (id Int64) ENGINE = Log`,
	`CREATE TABLE reads.many (id Int64) ENGINE = Merge('reads', '^(orders|payroll)$')`,
	`CREATE TABLE reads.buffered (id Int64) ENGINE = Buffer('reads', 'orders', 1, 10, 100, 10, 100, 10, 100)`,
	`CREATE TABLE reads.joined (id Int64, name String) ENGINE = Join(ANY, LEFT, id)`,
	`CREATE DICTIONARY reads.names (id UInt64, name String) PRIMARY KEY id SOURCE(CLICKHOUSE(DB 'reads' TABLE 'payroll')) LAYOUT(FLAT()) LIFETIME(0)`,
	`CREATE TABLE reads.worked_out (id UInt64, name String ALIAS dictGet('reads.names', 'name', id)) ENGINE = MergeTree ORDER BY id`,
	`CREATE FUNCTION reads_salary AS x -> (SELECT max(salary) FROM reads.payroll)`,
	`CREATE FUNCTION reads_plus AS x -> x + 1`,
	`CREATE VIEW reads.view_orders AS SELECT id FROM reads.orders`,
	`CREATE VIEW reads.view_two AS SELECT id FROM reads.view_orders WHERE id IN (SELECT id FROM reads.held)`,
	`CREATE VIEW reads.view_scalar AS SELECT id, (SELECT max(salary) FROM reads.payroll) AS top FROM reads.orders`,
	`CREATE VIEW reads.view_with AS WITH some AS (SELECT id FROM reads.payroll) SELECT id FROM some`,
	`CREATE VIEW reads.view_named AS SELECT id FROM reads.orders WHERE id IN reads.held`,
	`CREATE VIEW reads.view_many AS SELECT id FROM reads.many`,
	`CREATE VIEW reads.view_salary AS SELECT reads_salary(id) AS s FROM reads.orders`,
	`CREATE VIEW reads.view_any AS SELECT id FROM reads.orders WHERE id > {least:Int64}`,
	`CREATE TABLE reads.target (id Int64) ENGINE = MergeTree ORDER BY id`,
	`CREATE MATERIALIZED VIEW reads.made_to TO reads.target AS SELECT id FROM reads.payroll`,
	`CREATE MATERIALIZED VIEW reads.made_own ENGINE = MergeTree ORDER BY id AS SELECT id FROM reads.payroll`,
	`CREATE VIEW reads.Numbers AS SELECT id, salary FROM reads.payroll WHERE id > {least:Int64}`,
	`CREATE TABLE reads.added (id UInt64) ENGINE = MergeTree ORDER BY id`,
	`ALTER TABLE reads.added ADD COLUMN name String DEFAULT dictGet('reads.names', 'name', id)`,
	`CREATE TABLE reads.usual (id UInt64, day Date DEFAULT toDate(now()), twice UInt64 MATERIALIZED id * 2, small Bool ALIAS id IN (1, 2)) ENGINE = MergeTree ORDER BY id`,
	`CREATE MATERIALIZED VIEW reads.made_merge (id Int64) ENGINE = Merge('reads', '^payroll$') AS SELECT id FROM reads.orders`,
	`CREATE MATERIALIZED VIEW reads.made_column (id UInt64, name String ALIAS dictGet('reads.names', 'name', id)) ENGINE = MergeTree ORDER BY id AS SELECT toUInt64(id) AS id FROM reads.orders`,
	`CREATE USER reads_only SETTINGS PROFILE 'readonly'`, `GRANT SELECT ON reads.* TO reads_only`, `GRANT SELECT ON "reads.b".* TO reads_only`, `GRANT dictGet ON *.* TO reads_only`,
}

// Against a real server, as a user who may change nothing: a plan is complete only when it names every table under its own name, and nothing of the statement runs.
func TestPlanNamesEveryTableOrSaysItCannot(t *testing.T) {
	host := os.Getenv("MARMOT_TEST_CLICKHOUSE_HOST")
	if host == "" {
		t.Skip("MARMOT_TEST_CLICKHOUSE_HOST is not set")
	}
	port, err := strconv.Atoi(os.Getenv("MARMOT_TEST_CLICKHOUSE_PORT"))
	require.NoError(t, err)
	admin := &Config{}
	admin.Host, admin.Port, admin.User, admin.Password, admin.Database, admin.Protocol = host, port, os.Getenv("MARMOT_TEST_CLICKHOUSE_USER"), os.Getenv("MARMOT_TEST_CLICKHOUSE_PASSWORD"), "default", protocolNative
	conn, _, err := openConn(t.Context(), admin)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	for _, s := range readsSeed {
		require.NoError(t, conn.Exec(t.Context(), s), s)
	}
	t.Cleanup(func() {
		for _, s := range readsSeed[:5] {
			assert.NoError(t, conn.Exec(context.Background(), s), s)
		}
	})
	var others uint64
	if err := conn.QueryRow(t.Context(), "SELECT count() FROM system.functions WHERE higher_order = 1 AND NOT match(lower(name), ?)", takesFunction.String()).Scan(&others); err == nil {
		assert.Zero(t, others, "every function that takes one is known by its name")
	}
	s := &Source{}
	raw := pluginsdk.RawConfig{"host": host, "port": port, "user": "reads_only", "password": "", "database": "reads", "secure": false}
	plan := func(statement string) *pluginsdk.QueryPlan {
		p, err := s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: statement})
		require.NoError(t, err, statement)
		return p
	}

	for statement, tables := range map[string]string{
		`SELECT id FROM orders`: "orders",
		`SELECT count(*), count(status), count(big) FROM reads."orders"`:                                            "orders",
		`SELECT count(*) FROM orders`:                                                                               "orders",
		`SELECT (SELECT max(salary) FROM payroll), id FROM orders`:                                                  "orders payroll",
		`SELECT id FROM orders WHERE id IN (SELECT id FROM payroll)`:                                                "orders payroll",
		`SELECT id FROM orders WHERE id IN payroll`:                                                                 "orders payroll",
		`SELECT id FROM orders WHERE id GLOBAL NOT IN reads.payroll`:                                                "orders payroll",
		`SELECT id FROM orders WHERE in(id, payroll)`:                                                               "orders payroll",
		`SELECT id FROM orders WHERE id IN (1, 2) AND status IN 'x' AND id NOT IN tuple(1, 2)`:                      "orders",
		`SELECT id FROM orders WHERE exists(SELECT 1 FROM payroll)`:                                                 "orders payroll",
		`SELECT id FROM orders WHERE id = ANY (SELECT id FROM payroll)`:                                             "orders payroll",
		`SELECT name, count() FROM payroll GROUP BY name`:                                                           "payroll",
		`SELECT 1 FROM orders UNION ALL SELECT 2 FROM payroll INTERSECT SELECT 3 FROM held`:                         "orders payroll held",
		`SELECT * EXCEPT (id), o.* REPLACE (o.id + 1 AS id) FROM orders AS o FINAL SAMPLE 1`:                        "orders",
		`SELECT * FROM orders o JOIN payroll p USING (id) LEFT ARRAY JOIN [1] AS z`:                                 "orders payroll",
		`SELECT * FROM orders o JOIN (SELECT id FROM payroll) p ON o.id = p.id`:                                     "orders payroll",
		`WITH some AS (SELECT id FROM payroll) SELECT * FROM some`:                                                  "payroll",
		`WITH some AS (SELECT id FROM payroll) SELECT count(*) FROM orders JOIN some USING (id)`:                    "payroll orders",
		`WITH (SELECT max(salary) FROM payroll) AS most SELECT most, id FROM orders`:                                "payroll orders",
		`WITH "my own" AS (SELECT id FROM payroll) SELECT * FROM "my own"`:                                          "payroll",
		`WITH RECURSIVE t AS (SELECT 1 AS n UNION ALL SELECT n + 1 FROM t WHERE n < 3) SELECT n, id FROM t, orders`: "orders",
		`SELECT lower(file), count(file), max(length(file)) FROM files WHERE file IN ('a') GROUP BY file`:           "files",
		`SELECT arrayMap(x -> x, [file]), arrayJoin(splitByChar('/', file)) FROM files`:                             "files",
		`SELECT id FROM "a.b"`:                                           "a.b",
		`SELECT id FROM reads."a.b"`:                                     "a.b",
		`SELECT id FROM "état"`:                                          "état",
		`SELECT id FROM usual`:                                           "usual",
		`SELECT id FROM logged`:                                          "logged",
		`SELECT s FROM view_salary`:                                      "payroll orders",
		`SELECT id FROM view_orders`:                                     "orders",
		`SELECT id FROM view_two`:                                        "orders held",
		`SELECT id FROM view_scalar`:                                     "payroll orders",
		`SELECT id FROM view_with`:                                       "payroll",
		`SELECT id FROM view_named`:                                      "orders held",
		`SELECT id FROM made_to`:                                         "target",
		`SELECT id FROM made_own`:                                        "view:made_own",
		`SELECT id FROM numbers(3), orders`:                              "orders",
		`SELECT id FROM orders WHERE status = 'dictGet(x)'`:              "orders",
		`SELECT id FROM (VALUES (1), (2)) AS v, orders`:                  "orders",
		`SELECT id FROM view(SELECT id FROM payroll)`:                    "payroll",
		`SELECT count(*) AS orders FROM orders`:                          "orders",
		`SELECT sum(id) AS "SUM(id)" FROM orders ORDER BY "SUM(id)"`:     "orders",
		`WITH [1, 2] AS wanted SELECT id FROM orders WHERE id IN wanted`: "orders",
		`SELECT sumIf(big, id > 1), quantiles(0.5)(big), uniqExactIf(id, id > 1), row_number() OVER w FROM orders WINDOW w AS (ORDER BY id)`:                                      "orders",
		`SELECT CASE WHEN id = 1 THEN 'a (b)' ELSE 'b' END, id::String, arrayMap(x -> x + 1, [1]), now() - INTERVAL 1 DAY FROM orders GROUP BY ALL ORDER BY id WITH FILL LIMIT 1`: "orders",
	} {
		p := plan(statement)
		var want []string
		for _, n := range strings.Fields(tables) {
			kind := "Table"
			if of, view := strings.CutPrefix(n, "view:"); view {
				kind, n = "View", of
			}
			want = append(want, assetMRN(&Config{}, kind, "reads", n))
		}
		assert.False(t, p.Incomplete, statement)
		assert.ElementsMatch(t, want, p.ReferencedMRNs, statement)
	}

	for _, statement := range []string{
		`SELECT reads_salary(1), id FROM orders`,
		`SELECT reads_plus(1), id FROM orders`,
		`SELECT * APPLY (reads_salary) FROM orders`,
		`SELECT dictGet('reads.names', 'name', 1), id FROM orders`,
		`SELECT dictGetOrDefault('reads.names', 'name', 1, ''), id FROM orders`,
		`SELECT joinGet('reads.joined', 'name', 1), id FROM orders`,
		`SELECT * FROM names, orders`,
		`SELECT id FROM worked_out`,
		`SELECT id FROM many`,
		`SELECT id FROM buffered`,
		`SELECT id FROM joined`,
		`SELECT id FROM merge('reads', '^payroll$'), orders`,
		`SELECT * FROM viewExplain('EXPLAIN', '', (SELECT 1 FROM payroll)), orders`,
		`SELECT id FROM orders WHERE id IN numbers(3)`,
		`SELECT id FROM view_many`,
		`SELECT id FROM view_any(least = 3)`,
		`SELECT id FROM nowhere`,
		`SELECT id FROM reads.b.c`,
		`SELECT id FROM "orders (alias payroll)"`,
		`SELECT id FROM "orders (alias"`,
		`SELECT id FROM "orders (alias" AS o`,
		`SELECT id FROM "orders (children"`,
		`SELECT arrayMap((reads_plus), [id]) FROM orders`,
		`SELECT name FROM system.tables`,
		`WITH payroll AS t SELECT id FROM orders WHERE id IN t`,
		`WITH reads.payroll AS t, t AS u SELECT id FROM orders WHERE id IN u`,
		`SELECT arrayMap(reads_salary, [id]) FROM orders`,
		`SELECT salary FROM Numbers(least = 3), orders`,
		`SELECT id FROM added`,
		`SELECT id FROM made_merge`,
		`SELECT id FROM made_column`,
		`WITH payroll AS (SELECT 1 AS id) SELECT id FROM payroll`,
		`SELECT (WITH payroll AS (SELECT 1 AS id) SELECT max(id) FROM payroll), id FROM payroll`,
		`SELECT count() FROM orders AS payroll, payroll`,
		`SELECT id FROM orders WHERE id IN payroll AND (SELECT [1] AS payroll) = [1]`,
		`SELECT id, 'a (alias payroll)' FROM orders`,
		`SELECT id, x'28616c69617320' FROM orders`,
		"SELECT id\u00a0FROM orders",
		`SELECT id FROM orders WHERE id IN big`,
		`SELECT id FROM orders WHERE id IN (payroll AS t) OR id IN t`,
		`SELECT id FROM orders GROUP BY id WITH ROLLUP WINDOW w AS (ORDER BY id), payroll AS (w) UNION ALL SELECT id FROM payroll`,
		`SELECT salary FROM payroll WINDOW payroll AS (ORDER BY id)`,
		`SELECT sum(salary) OVER payroll FROM payroll WINDOW payroll AS (ORDER BY id)`,
		`SELECT id FROM orders WHERE id IN (SELECT id FROM payroll WINDOW payroll AS (ORDER BY id))`,
		`SELECT id FROM orders WINDOW w AS (ORDER BY id), payroll AS (w) UNION ALL SELECT id FROM payroll`,
		`SELECT id FROM (WITH payroll AS (SELECT 1 AS id) SELECT id FROM payroll) AS x UNION ALL SELECT id FROM payroll`,
	} {
		assert.True(t, plan(statement).Incomplete, statement)
	}

	// The first would stop with an error and the second take three seconds
	for _, statement := range []string{
		`SELECT toInt32(assumeNotNull((SELECT name FROM payroll LIMIT 1))), throwIf((SELECT max(salary) FROM payroll) > 1) FROM orders`,
		`SELECT (SELECT sleep(3)), id FROM orders`,
		`SELECT sleep(3), id FROM orders WHERE id IN (SELECT id FROM payroll WHERE sleep(3) = 0 LIMIT 1)`,
	} {
		p := plan(statement)
		assert.False(t, p.Incomplete, statement)
	}
	require.NoError(t, conn.Exec(t.Context(), "SYSTEM FLUSH LOGS"))
	var ran uint64
	require.NoError(t, conn.QueryRow(t.Context(), "SELECT count() FROM system.query_log WHERE user = 'reads_only' AND (hasAny(tables, ['reads.orders', 'reads.payroll']) OR ProfileEvents['SleepFunctionCalls'] > 0)").Scan(&ran))
	assert.Zero(t, ran, "a plan reads no table of the statement and calls none of its functions")

	_, err = s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: `SELECT id FROM`})
	var parse *clickhouse.Exception
	assert.ErrorAs(t, err, &parse, "what cannot be parsed is an error")
}
