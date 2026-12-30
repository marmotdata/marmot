package mariadb

import (
	"context"
	"database/sql"
	"maps"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The queries are as MariaDB 12.3 writes them in its optimizer trace.
func TestQueryTables(t *testing.T) {
	for query, want := range map[string]string{
		"/* select#1 */ select (/* select#2 */ select max(q.k) from q) AS `m`,a.`id` AS `id` from a":                    "q a",
		"select x.`id` AS `id`,pr2.b.`id` AS `id` from `we``ird,t` x join a b":                                          "we`ird,t a",
		"select ' from zz' AS `from zz`,a.`id` AS `from yy` from (a left join q on(q.k = a.`id`))":                      "a q",
		"select z.`id` AS `id` from a z USE INDEX (PRIMARY) join q `from` where extract(year from current_timestamp())": "a q",
		"select a.`id` AS `id` from ((a join q) left join b z on(z.`id` = trim(both 'it\\'s' from a.v)))":               "a q b",
		"select a.v AS v,j.x AS x from a join JSON_TABLE('[1]', '$[*]' COLUMNS (x int(11) PATH '$')) j":                 "a",
		"/* select#1 */ select d.n AS n from (/* select#2 */ select count(0) AS n from q) d":                            "q",
		"select `id` AS `id` from dual":  "",
		"select größe.v AS v from größe": "größe",
		"select 1 AS `1` from (a PARTITION (p0) x FORCE INDEX (k) left join q z on(1 = 1))": "a q",
		"select 1 AS `1` from a group by a.k with rollup limit 1":                           "a",
	} {
		names, _, ok := queryTables(query)
		assert.True(t, ok, query)
		assert.Equal(t, strings.Fields(want), append([]string{}, names...), query)
	}
	for _, query := range []string{"select 1 AS `1` from", "select 1 AS `1` from (a", "select 1 AS `1` from f(1)", "select 1 AS `1` from a join lateral (select 1 AS `1`) d", "select 1 AS `1` from pr2.a", "select 'a from a", "select 1 AS `1` from 'a'", "select 1 AS `1` from (a FOR SYSTEM_TIME ALL join q)", "select 1 AS `1` from a for x join q", "select 1 AS `1` from a where 1 join q"} {
		_, _, ok := queryTables(query)
		assert.False(t, ok, query)
	}
	_, calls, _ := queryTables("select pr2.g() AS x,`odd name`() AS y,pr.pk.h() AS z from a")
	assert.Equal(t, []string{"g", "pr2", "odd name", "h", "pk", "pr"}, calls)
}

func TestTracedReadsAreUnsureOfWhatTheyDoNotKnow(t *testing.T) {
	for _, trace := range []string{"", "{}", `{"steps":[]}`, `{"steps":[{"expanded_query":"select 1 from"}]}`, `{"steps":[{"expanded_query":"sel`, `{"steps":[{"expanded_query":"Error: failed to escape query string for JSON output"}]}`} {
		assert.True(t, tracedReads(trace).unsure, trace)
	}
}

var readsSeed = []string{
	"DROP DATABASE IF EXISTS marmot_reads", "DROP DATABASE IF EXISTS marmot_reads_other", "DROP USER IF EXISTS marmot_reads_user",
	"CREATE DATABASE marmot_reads", "CREATE DATABASE marmot_reads_other",
	"CREATE TABLE marmot_reads.orders (id INT PRIMARY KEY, note VARCHAR(50))",
	"CREATE TABLE marmot_reads.payroll (id INT PRIMARY KEY, name VARCHAR(50))",
	"INSERT INTO marmot_reads.orders VALUES (1, 'x'), (2, 'y')", "INSERT INTO marmot_reads.payroll VALUES (1, 'secret-1'), (3, 'secret-3')",
	"CREATE TABLE marmot_reads.twice (id INT)", "CREATE TABLE marmot_reads_other.twice (id INT)", "CREATE TABLE marmot_reads_other.elsewhere (id INT)",
	"CREATE FUNCTION marmot_reads.nap(s INT) RETURNS INT NO SQL RETURN sleep(s)",
	"CREATE FUNCTION marmot_reads.top() RETURNS INT READS SQL DATA RETURN (SELECT max(id) FROM marmot_reads.payroll)",
	"CREATE FUNCTION marmot_reads_other.top_there() RETURNS INT READS SQL DATA RETURN (SELECT max(id) FROM marmot_reads.payroll)",
	"CREATE VIEW marmot_reads.view_scalar AS SELECT id, (SELECT max(id) FROM marmot_reads.payroll) AS m FROM marmot_reads.orders",
	"CREATE VIEW marmot_reads.view_grouped AS SELECT note, count(*) AS n FROM marmot_reads.orders GROUP BY note",
	"CREATE VIEW marmot_reads.view_function AS SELECT marmot_reads.top() AS m",
	"CREATE VIEW marmot_reads.view_twice AS SELECT id FROM marmot_reads_other.twice",
	"CREATE VIEW marmot_reads.view_twice_here AS SELECT id FROM marmot_reads.twice",
	"CREATE TABLE marmot_reads.part (id INT, salary INT) ENGINE = MyISAM", "CREATE TABLE marmot_reads.merged (id INT, salary INT) ENGINE = MERGE UNION = (marmot_reads.part)", "CREATE TABLE marmot_reads.`lateral` (id INT)",
	"CREATE TABLE marmot_reads.kept (id INT) WITH SYSTEM VERSIONING",
	"CREATE USER marmot_reads_user IDENTIFIED BY 'reads'", "GRANT SELECT ON marmot_reads.orders TO marmot_reads_user", "GRANT SELECT ON marmot_reads.view_scalar TO marmot_reads_user",
}

func TestResolve(t *testing.T) {
	here, there := place{"shop", "BASE TABLE", "InnoDB", ""}, place{"stock", "BASE TABLE", "InnoDB", ""}
	for _, c := range []struct {
		name, statement string
		reads           reads
		places          map[string][]place
		mrns            []string
		sure            bool
	}{
		{"a table", "SELECT 1 FROM orders", reads{names: []string{"orders"}}, map[string][]place{"orders": {here}}, []string{"mrn://asset/table/mariadb/shop.orders"}, true},
		{"a sequence", "SELECT 1 FROM ids", reads{names: []string{"ids"}}, map[string][]place{"ids": {{"shop", "SEQUENCE", "InnoDB", ""}}}, []string{"mrn://asset/sequence/mariadb/shop.ids"}, true},
		{"one name in two databases", "SELECT 1 FROM orders", reads{names: []string{"orders"}}, map[string][]place{"orders": {here, there}}, []string{"mrn://asset/table/mariadb/shop.orders"}, true},
		{"another database", "SELECT 1 FROM Stock.orders", reads{names: []string{"orders"}}, map[string][]place{"orders": {there}}, nil, false},
		{"which of two", "SELECT 1 FROM `stock`.orders", reads{names: []string{"orders"}}, map[string][]place{"orders": {here, there}}, []string{"mrn://asset/table/mariadb/shop.orders"}, false},
		{"another database through a view", "SELECT 1 FROM v", reads{names: []string{"orders", "v"}, views: true}, map[string][]place{"orders": {here, there}, "v": {{"shop", "VIEW", "", "select 1 from `stock`.`orders`"}}}, []string{"mrn://asset/table/mariadb/shop.orders"}, false},
		{"a view that cannot be read", "SELECT 1 FROM v", reads{names: []string{"v"}, views: true}, map[string][]place{"v": {{"shop", "VIEW", "", ""}}}, nil, false},
		{"a name nobody has", "SELECT 1 FROM ghost", reads{names: []string{"ghost"}}, nil, nil, false},
		{"a name given by WITH", "WITH t AS (SELECT 1) SELECT 1 FROM t", reads{names: []string{"t"}, given: true}, nil, nil, true},
		{"rows of another table", "SELECT 1 FROM m", reads{names: []string{"m"}}, map[string][]place{"m": {{"shop", "BASE TABLE", "MRG_MyISAM", ""}}}, []string{"mrn://asset/table/mariadb/shop.m"}, false},
		{"an unknown kind", "SELECT 1 FROM x", reads{names: []string{"x"}}, map[string][]place{"x": {{"shop", "SYSTEM VIEW", "Aria", ""}}}, nil, false},
	} {
		mrns, sure := c.reads.resolve(&Config{QueryDatabase: "shop"}, c.statement, c.places)
		assert.Equal(t, c.mrns, mrns, c.name)
		assert.Equal(t, c.sure, sure, c.name)
	}
}

func TestPlanNamesEveryTableOrSaysItCannot(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MARIADB_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MARIADB_DSN, such as root:root@tcp(127.0.0.1:3306)/shop, to run this test against a real MariaDB server")
	}
	parsed, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)
	host, portText, err := net.SplitHostPort(parsed.Addr)
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)
	raw := pluginsdk.RawConfig{"host": host, "port": port, "user": parsed.User, "password": parsed.Passwd, "database": "marmot_reads"}
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	t.Cleanup(func() {
		for _, s := range readsSeed[:3] {
			_, err := db.ExecContext(context.Background(), s)
			assert.NoError(t, err, s)
		}
		_ = db.Close()
	})
	for _, s := range readsSeed {
		_, err := db.ExecContext(t.Context(), s)
		require.NoError(t, err, s)
	}
	s := &Source{}

	for statement, want := range map[string]string{
		"SELECT id FROM orders":                                "orders",
		"SELECT (SELECT max(id) FROM payroll), id FROM orders": "orders payroll",
		"SELECT o.id FROM orders o USE INDEX FOR ORDER BY (PRIMARY) JOIN payroll ORDER BY o.id":                "orders payroll",
		"WITH c AS (SELECT 1 AS n) SELECT p.id FROM `lateral` AS p, c, orders":                                 "lateral orders",
		"SELECT id FROM orders WHERE id IN (SELECT id FROM payroll)":                                           "orders payroll",
		"SELECT id FROM orders WHERE 1 = 0 AND EXISTS (SELECT 1 FROM payroll)":                                 "orders payroll",
		"SELECT o.id FROM orders o LEFT JOIN payroll p ON p.id = o.id":                                         "orders payroll",
		"SELECT id FROM orders ORDER BY (SELECT max(id) FROM payroll)":                                         "orders payroll",
		"SELECT id FROM orders WHERE id = (SELECT exp(max(id) * 1000) FROM payroll)":                           "orders payroll",
		"SELECT note FROM orders WHERE id = 1 AND note = (SELECT CAST(name AS INT) FROM payroll WHERE id = 1)": "orders payroll",
		"SELECT m FROM view_scalar v":                                                                                              "orders payroll",
		"SELECT * FROM view_grouped":                                                                                               "orders",
		"WITH t AS (SELECT count(*) AS n FROM payroll) SELECT * FROM t x, t":                                                       "payroll",
		"WITH elsewhere AS (SELECT id FROM payroll) SELECT * FROM elsewhere":                                                       "payroll",
		"WITH RECURSIVE t AS (SELECT 1 AS n UNION ALL SELECT n + 1 FROM t WHERE n < 3) SELECT * FROM t, orders":                    "orders",
		"(SELECT id FROM orders) UNION (SELECT id FROM payroll LIMIT 1)":                                                           "orders payroll",
		"VALUES ((SELECT max(id) FROM payroll))":                                                                                   "payroll",
		"SELECT id FROM twice":                                                                                                     "twice",
		"SELECT id FROM view_twice_here":                                                                                           "twice",
		"SELECT id AS ` from payroll `, ' from payroll' FROM orders /* payroll */":                                                 "orders",
		"SELECT id FROM orders /* 😀 it's € and 日本 */ -- 🎉":                                                                         "orders",
		"SELECT id FROM orders GROUP BY id WITH ROLLUP WINDOW w AS (ORDER BY id), payroll AS (w) UNION ALL SELECT id FROM payroll": "orders payroll",
		"SELECT id FROM payroll WINDOW payroll AS (ORDER BY id)":                                                                   "payroll",
		"SELECT sum(id) OVER payroll FROM payroll WINDOW payroll AS (ORDER BY id)":                                                 "payroll",
		"SELECT id FROM orders WHERE id IN (SELECT id FROM payroll WINDOW payroll AS (ORDER BY id))":                               "orders payroll",
		"SELECT id FROM orders WINDOW w AS (ORDER BY id), payroll AS (w) UNION ALL SELECT id FROM payroll":                         "orders payroll",
		"SELECT (WITH payroll AS (SELECT 1 AS id) SELECT max(id) FROM payroll), id FROM payroll":                                   "payroll",
	} {
		plan, err := s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: statement})
		if !assert.NoError(t, err, statement) {
			continue
		}
		var mrns []string
		for _, name := range strings.Fields(want) {
			mrns = append(mrns, "mrn://asset/table/mariadb/marmot_reads."+name)
		}
		assert.ElementsMatch(t, mrns, plan.ReferencedMRNs, statement)
		assert.False(t, plan.Incomplete, statement)
	}

	for _, statement := range []string{
		"SELECT id FROM marmot_reads_other.twice",
		"SELECT id FROM merged",
		"SELECT o.id FROM kept FOR SYSTEM_TIME ALL JOIN payroll o",
		"SELECT id FROM `marmot_reads_other`.elsewhere",
		"SELECT id FROM view_twice",
		"SELECT top(), id FROM orders",
		"SELECT `top`(), id FROM orders",
		"SELECT marmot_reads_other.top_there(), id FROM orders",
		"SELECT m FROM view_function",
		"VALUES (`top`())",
		"SELECT id FROM orders WHERE id = (SELECT count(*) FROM information_schema.TABLES)",
	} {
		plan, err := s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: statement})
		if assert.NoError(t, err, statement) {
			assert.True(t, plan.Incomplete, statement)
		}
	}

	// Before 13.1 MariaDB leaves the query out of its trace here. It either names the table or isn't sure
	emoji, err := s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: "SELECT id FROM payroll WHERE name = '😀'"})
	if assert.NoError(t, err) && !emoji.Incomplete {
		assert.Equal(t, []string{"mrn://asset/table/mariadb/marmot_reads.payroll"}, emoji.ReferencedMRNs)
	}

	// Whether or not it is sure of the rest, a table outside the reach of a WITH that has its name is named
	plan, err := s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: "SELECT id FROM (WITH payroll AS (SELECT 1 AS id) SELECT id FROM payroll) x UNION ALL SELECT id FROM payroll"})
	require.NoError(t, err)
	assert.Contains(t, plan.ReferencedMRNs, "mrn://asset/table/mariadb/marmot_reads.payroll")

	began := time.Now()
	for _, statement := range []string{
		"SELECT id FROM orders WHERE id = (SELECT nap(3))",
		"SELECT id FROM orders WHERE id = 1 AND note = (SELECT id + nap(3) FROM payroll WHERE id = 1)",
		"SELECT * FROM (SELECT nap(3)) z",
	} {
		_, err := s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: statement})
		assert.NoError(t, err, statement)
	}
	assert.Less(t, time.Since(began), 3*time.Second, "planning runs no part of the statement")

	_, err = s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: "SELECT nothing FROM orders"})
	assert.ErrorContains(t, err, "Unknown column")

	as := maps.Clone(raw)
	as["user"], as["password"] = "marmot_reads_user", "reads"
	plan, err = s.PlanQuery(t.Context(), as, pluginsdk.QueryRequest{Statement: "SELECT m FROM view_scalar"})
	require.NoError(t, err)
	assert.True(t, plan.Incomplete, "the account may not read what the view is made of")
	plan, err = s.PlanQuery(t.Context(), as, pluginsdk.QueryRequest{Statement: "SELECT id FROM orders"})
	require.NoError(t, err)
	assert.False(t, plan.Incomplete)
}

func TestAServerThatTakesABackslashAsItIs(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MARIADB_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MARIADB_DSN to run this test against a real server")
	}
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	defer db.Close()
	for _, c := range []struct {
		mode, statement string
		plain           bool
		refused         bool
	}{
		{"", `SELECT 'it\'s'`, false, false},
		{"ANSI_QUOTES", `SELECT 1`, false, false},
		{"ANSI_QUOTES", `SELECT 1 AS "\", @a := 5 AS "\"`, false, true},
		{"NO_BACKSLASH_ESCAPES", `SELECT 1`, true, false},
		{"NO_BACKSLASH_ESCAPES", `SELECT '\', @a := 5, '\'`, true, true},
		{"ANSI", `SELECT '\d'`, false, false},
	} {
		tx, err := db.BeginTx(t.Context(), nil)
		require.NoError(t, err)
		_, err = tx.ExecContext(t.Context(), "SET SESSION sql_mode = ?", c.mode)
		require.NoError(t, err)
		plain, err := backslashMode(t.Context(), tx, c.statement)
		assert.Equal(t, c.plain, plain, c.mode)
		assert.Equal(t, c.refused, err != nil, c.mode+" "+c.statement)
		require.NoError(t, tx.Rollback())
	}
}
