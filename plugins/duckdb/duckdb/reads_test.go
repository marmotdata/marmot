package duckdb

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPlanNamesEveryTableOrSaysItCannot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.duckdb")
	db, err := sql.Open("duckdb", path)
	require.NoError(t, err)
	_, err = db.Exec(`
		CREATE TABLE orders (id INT PRIMARY KEY, note VARCHAR); INSERT INTO orders VALUES (1, 'x'), (2, 'y');
		CREATE TABLE payroll (id INT PRIMARY KEY, name VARCHAR); INSERT INTO payroll VALUES (1, 'secret-1'), (3, 'secret-3');
		CREATE TABLE "a.b" (id INT); CREATE SCHEMA hr; CREATE TABLE hr.payroll (id INT); CREATE TABLE hr.only_here (id INT); CREATE SCHEMA "s.t"; CREATE TABLE "s.t".c (id INT);
		CREATE VIEW view_scalar AS SELECT id, (SELECT max(id) FROM payroll) AS m FROM orders;
		CREATE VIEW "view (odd) as" (one, "t""wo") AS SELECT id, m FROM view_scalar;
		CREATE VIEW hr.view_there AS SELECT id FROM hr.only_here;
		CREATE MACRO top() AS (SELECT max(id) FROM payroll);
		CREATE MACRO all_pay() AS TABLE SELECT * FROM payroll;
		CREATE VIEW view_macro AS SELECT top() AS m;`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	s, raw := &Source{}, pluginsdk.RawConfig{"path": path}

	for statement, want := range map[string]string{
		"SELECT id FROM orders":                                                                                 "main.orders",
		"SELECT (SELECT max(id) FROM payroll), id FROM Orders o":                                                "main.orders main.payroll",
		"SELECT id FROM orders WHERE id IN (SELECT id FROM payroll)":                                            "main.orders main.payroll",
		"SELECT id FROM orders WHERE 1 = 0 AND EXISTS (FROM payroll)":                                           "main.orders main.payroll",
		"SELECT count(*) FROM payroll":                                                                          "main.payroll",
		"SELECT max(m) FROM (SELECT max(id) AS m FROM payroll) z":                                               "main.payroll",
		"SELECT id FROM orders ORDER BY (SELECT max(id) FROM payroll)":                                          "main.orders main.payroll",
		"SELECT id FROM orders LIMIT (SELECT max(id) FROM payroll)":                                             "main.orders main.payroll",
		"SELECT count(*) OVER (ORDER BY (SELECT max(id) FROM payroll)) FROM orders":                             "main.orders main.payroll",
		"SELECT m FROM view_scalar":                                                                             "main.orders main.payroll",
		"SELECT one FROM \"view (odd) as\"":                                                                     "main.orders main.payroll",
		"SELECT id FROM hr.view_there":                                                                          "hr.only_here",
		"SELECT * FROM hr.payroll":                                                                              "hr.payroll",
		"SELECT * FROM shop.hr.payroll, shop.orders, shop.main.payroll":                                         "hr.payroll main.orders main.payroll",
		`SELECT * FROM "a.b", "s.t".c`:                                                                          `main."a.b" "s.t".c`,
		"WITH t AS (SELECT * FROM payroll) SELECT id FROM t JOIN orders USING (id)":                             "main.orders main.payroll",
		"WITH t AS (SELECT * FROM payroll) SELECT id FROM orders":                                               "main.orders main.payroll",
		"WITH RECURSIVE t AS (SELECT 1 AS n UNION ALL SELECT n + 1 FROM t WHERE n < 3) SELECT * FROM t, orders": "main.orders",
		"SELECT id FROM orders UNION ALL (SELECT id FROM payroll LIMIT 1)":                                      "main.orders main.payroll",
		"FROM payroll":                           "main.payroll",
		"TABLE payroll":                          "main.payroll",
		"VALUES ((SELECT max(id) FROM payroll))": "main.payroll",
		"SELECT * FROM payroll PIVOT (max(id) FOR name IN ('x'))":          "main.payroll",
		"SELECT * FROM orders, range(3), unnest([1, 2]) u":                 "main.orders",
		"SELECT id FROM orders WHERE note = 'all_pay()' -- FROM payroll\n": "main.orders",
	} {
		plan, err := s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: statement})
		if !assert.NoError(t, err, statement) {
			continue
		}
		var mrns []string
		for _, name := range strings.Fields(want) {
			mrns = append(mrns, "mrn://asset/table/duckdb/shop."+name)
		}
		assert.ElementsMatch(t, mrns, plan.ReferencedMRNs, statement)
		assert.False(t, plan.Incomplete, statement)
	}

	for _, statement := range []string{
		"SELECT top(), id FROM orders",
		"SELECT * FROM all_pay()",
		"SELECT m FROM view_macro",
		"SELECT * FROM query_table('payroll')",
		"SELECT * FROM query('SELECT name FROM payroll')",
		"SELECT * FROM (PIVOT payroll ON name USING max(id))",
		"SELECT * FROM (SUMMARIZE payroll)",
		"SELECT * FROM duckdb_tables()",
		"SELECT * FROM information_schema.tables",
		"SELECT * FROM only_here",
		"SELECT * FROM 'payroll.csv'",
	} {
		plan, err := s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: statement})
		if assert.NoError(t, err, statement) {
			assert.True(t, plan.Incomplete, statement)
		}
	}

	_, err = s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: "SELECT id FRO orders WHERE"})
	assert.Error(t, err, "what cannot be parsed is an error")
}

func TestOrdinaryStatementsHaveACompletePlan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.duckdb")
	db, err := sql.Open("duckdb", path)
	require.NoError(t, err)
	_, err = db.Exec(`CREATE TABLE orders (id INT, customer_id INT, amount DECIMAL(10, 2), status VARCHAR, tags VARCHAR[], extra STRUCT(city VARCHAR), made TIMESTAMP); CREATE TABLE customers (id INT, name VARCHAR);`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	s, raw := &Source{}, pluginsdk.RawConfig{"path": path}

	for _, statement := range []string{
		"SELECT DISTINCT status FROM orders ORDER BY status DESC NULLS LAST LIMIT 10 OFFSET 5",
		"SELECT DISTINCT ON (customer_id) * FROM orders ORDER BY customer_id, made DESC",
		"SELECT * FROM orders LIMIT 10%",
		"SELECT CASE WHEN amount > 10 THEN 'big' ELSE 'small' END AS size, count(*) FILTER (WHERE status = 'paid') FROM orders GROUP BY ALL HAVING count(*) > 1",
		"SELECT CAST(id AS VARCHAR), id::BIGINT, TRY_CAST(status AS INT), CAST(NULL AS DECIMAL(10, 2)), 1.5, 1e3, DATE '2026-01-01', INTERVAL 3 DAY, [1, 2], {'a': 1}, true FROM orders",
		"SELECT * FROM orders WHERE amount BETWEEN 1 AND 5 AND status IN ('a', 'b') AND NOT status LIKE 'x%' AND status IS NOT NULL OR id = ANY (SELECT id FROM customers)",
		"SELECT status COLLATE NOCASE, status ILIKE '%a%', extra.city, tags[1], tags[1:2], extra['city'], list_transform(tags, x -> upper(x)), [y FOR y IN tags IF y <> ''] FROM orders",
		"SELECT date_trunc('month', made) AS month, sum(amount) AS total, sum(sum(amount)) OVER (ORDER BY date_trunc('month', made) ROWS BETWEEN 6 PRECEDING AND CURRENT ROW) FROM orders GROUP BY 1 ORDER BY month",
		"SELECT *, row_number() OVER w, lag(amount, 1, 0) OVER w FROM orders WINDOW w AS (PARTITION BY customer_id ORDER BY made) QUALIFY row_number() OVER w = 1",
		"SELECT * EXCLUDE (tags) REPLACE (upper(status) AS status), COLUMNS('a.*') FROM orders",
		"SELECT c.name, sum(o.amount) AS \"SUM(amount)\" FROM orders o LEFT JOIN customers c ON o.customer_id = c.id GROUP BY GROUPING SETS ((c.name), ())",
		"SELECT name FROM customers c WHERE NOT EXISTS (SELECT 1 FROM orders o WHERE o.customer_id = c.id)",
		"SELECT * FROM orders SEMI JOIN customers USING (id)",
		"SELECT * FROM customers, LATERAL (SELECT count(*) FROM orders WHERE customer_id = customers.id) l",
		"SELECT * FROM orders USING SAMPLE 10 ROWS",
		"SELECT * FROM orders TABLESAMPLE 10 PERCENT",
		"SELECT string_agg(name, ', ' ORDER BY name), quantile_cont(id, 0.5), count(DISTINCT id) FROM customers",
		"SELECT id FROM orders EXCEPT SELECT id FROM customers ORDER BY 1",
		"WITH m AS MATERIALIZED (SELECT id FROM orders) SELECT * FROM m JOIN m AS n USING (id)",
		"SELECT current_date, now(), extract(year FROM made), coalesce(status, '-') || 'x', -amount, amount % 2 FROM orders",
		"SELECT * FROM (VALUES (1, 'a')) v(i, s), orders",
		"SELECT unnest(tags), #1 FROM orders",
	} {
		plan, err := s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: statement})
		if assert.NoError(t, err, statement) {
			assert.False(t, plan.Incomplete, statement)
		}
	}
}

// Each statement names orders alone and reads something of what it does not name.
func TestFunctionsThatReadWhatATextSays(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.duckdb")
	db, err := sql.Open("duckdb", path)
	require.NoError(t, err)
	_, err = db.Exec("CREATE TABLE orders (id INT); CREATE TABLE payroll (id INT, salary INT); INSERT INTO payroll VALUES (1, 31337); CREATE SEQUENCE seq; CREATE VIEW v AS SELECT 1 AS a")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	s, raw := &Source{}, pluginsdk.RawConfig{"path": path}
	plan := func(statement string) (*pluginsdk.QueryPlan, error) {
		return s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: statement})
	}

	for _, call := range []string{
		"json_serialize_plan('SELECT max(salary) FROM payroll', optimize := true)",
		"JSON_Serialize_Plan('FROM payroll')",
		`"json_serialize_plan"('FROM payroll')`,
		"system.main.json_serialize_plan('FROM payroll')",
		"'FROM payroll'.json_serialize_plan(optimize := true)",
		"list_transform(['FROM payroll'], lambda q: json_serialize_plan(q))",
		"[json_serialize_plan(q) FOR q IN ['FROM payroll']]",
		"max(json_serialize_plan('FROM payroll')) OVER ()",
		"(WITH t AS (SELECT json_serialize_plan('FROM payroll') AS p) SELECT p FROM t)",
	} {
		_, err := plan("SELECT " + call + " FROM orders")
		assert.ErrorContains(t, err, "json_serialize_plan", call)
	}
	for _, name := range []string{"columns", "tables", "views"} {
		got, err := plan("WITH " + name + " AS (SELECT id FROM orders) SELECT id FROM " + name)
		if assert.NoError(t, err, name) {
			assert.False(t, got.Incomplete, name)
		}
	}
	for _, statement := range []string{
		"SELECT max(pg_get_viewdef(n)) FROM range(0, 100) r(n)",
		"SELECT pg_get_constraintdef(1), id FROM orders",
		"SELECT pg_get_constraintdef(1, true), id FROM orders",
		"SELECT format_type(1, 1), id FROM orders",
		"SELECT currval('seq'), id FROM orders",
		"SELECT index_key('payroll', 'salary', 0), id FROM orders",
		"SELECT * FROM histogram_values(payroll, salary)",
		"SELECT t FROM (WITH duckdb_views AS (SELECT 1 AS x) SELECT * FROM duckdb_views), (SELECT sql AS t FROM duckdb_views), orders",
		"SELECT * FROM (WITH Sqlite_Master AS (SELECT 1 AS x) SELECT * FROM sqlite_master) a, sqlite_master, orders",
	} {
		got, err := plan(statement)
		if assert.NoError(t, err, statement) {
			assert.True(t, got.Incomplete, statement)
		}
	}
}

// A new version of DuckDB can bring a function that reads what the statement does not name. When this fails, read what each new function does, put it in runsText or readsCatalog if it is one of those, and then add it to the file. Table functions need no place in them, since every one outside safeTableFunctions makes a plan incomplete.
func TestFunctionsOfDuckDB(t *testing.T) {
	known, err := os.ReadFile("testdata/functions.txt")
	require.NoError(t, err)
	db, err := sql.Open("duckdb", "")
	require.NoError(t, err)
	defer db.Close()
	rows, err := db.Query("SELECT DISTINCT function_type || ' ' || function_name, function_name, coalesce(macro_definition, '') FROM duckdb_functions() WHERE internal ORDER BY ALL")
	require.NoError(t, err)
	defer rows.Close()
	listed := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(known)), "\n") {
		listed[line] = true
	}
	for rows.Next() {
		var function, name, definition string
		require.NoError(t, rows.Scan(&function, &name, &definition))
		assert.True(t, listed[function], "%s is new", function)
		if strings.HasPrefix(function, "macro ") && strings.Contains(strings.ToLower(definition), "select") {
			assert.True(t, readsCatalog[name], "%s holds a query: %s", name, definition)
		}
	}
	require.NoError(t, rows.Err())
}

func TestLongStatementsAreRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.duckdb")
	db, err := sql.Open("duckdb", path)
	require.NoError(t, err)
	_, err = db.Exec("CREATE TABLE a (id INT)")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	s, raw := &Source{}, pluginsdk.RawConfig{"path": path}

	long := pluginsdk.QueryRequest{Statement: "SELECT 1 FROM a" + strings.Repeat(",a", 150_000)}
	_, err = s.PlanQuery(t.Context(), raw, long)
	assert.ErrorContains(t, err, "bytes long")
	assert.ErrorContains(t, s.ExecuteQuery(t.Context(), raw, long, nil), "bytes long")

	// As many tables as the length lets in, which must not end the process
	_, _ = s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: "SELECT 1 FROM a" + strings.Repeat(",a", (maxStatement-20)/2)})

	plan, err := s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: "SELECT id FROM a WHERE id IN (1" + strings.Repeat(", 123456", 10_000) + ")"})
	require.NoError(t, err)
	assert.False(t, plan.Incomplete)
}

// DuckDB answers these from a checkpointed table's statistics, and its EXPLAIN then leaves the table out.
func TestPlanNamesATableAnsweredFromStatistics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "shop.duckdb")
	db, err := sql.Open("duckdb", path)
	require.NoError(t, err)
	for _, s := range []string{"CREATE TABLE payroll (id INT, name VARCHAR)", "INSERT INTO payroll SELECT range, 'n' || range FROM range(3000)", "CREATE TABLE orders (id INT, town VARCHAR)", "INSERT INTO orders VALUES (1, 'Leeds'), (2, 'York')", "CHECKPOINT"} {
		_, err = db.Exec(s)
		require.NoError(t, err, s)
	}
	require.NoError(t, db.Close())
	for _, statement := range []string{
		"SELECT town, (SELECT max(name) FROM payroll) FROM orders",
		"SELECT town, (SELECT min(id) FROM payroll) FROM orders",
		"SELECT town, (SELECT count(*) FROM payroll) FROM orders",
		"SELECT count(*) FROM orders WHERE town < (SELECT max(name) FROM payroll)",
	} {
		plan, err := (&Source{}).PlanQuery(t.Context(), pluginsdk.RawConfig{"path": path}, pluginsdk.QueryRequest{Statement: statement})
		require.NoError(t, err, statement)
		assert.ElementsMatch(t, []string{"mrn://asset/table/duckdb/shop.main.orders", "mrn://asset/table/duckdb/shop.main.payroll"}, plan.ReferencedMRNs, statement)
		assert.False(t, plan.Incomplete, statement)
	}
}
