package mysql

import (
	"context"
	"database/sql"
	"maps"
	"net"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/go-sql-driver/mysql"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// functionCalls are calls of the functions that take more than a number or a text.
var functionCalls = map[string]string{
	"json_value":         "JSON_VALUE(j, '$.a')",
	"cast":               "CAST(a AS CHAR(5))",
	"convert":            "CONVERT(id, DECIMAL(10, 2))",
	"extract":            "EXTRACT(YEAR FROM a)",
	"position":           "POSITION('a' IN a)",
	"date_add":           "DATE_ADD(a, INTERVAL 1 DAY)",
	"date_sub":           "DATE_SUB(a, INTERVAL 1 DAY)",
	"adddate":            "ADDDATE(a, 1)",
	"subdate":            "SUBDATE(a, 1)",
	"timestampdiff":      "TIMESTAMPDIFF(DAY, a, a)",
	"timestampadd":       "TIMESTAMPADD(DAY, 1, a)",
	"get_format":         "GET_FORMAT(DATE, 'EUR')",
	"row":                "ROW(id, 1) = ROW(1, 1)",
	"insert":             "INSERT(a, 1, 1, 'b')",
	"row_number":         "ROW_NUMBER() OVER (ORDER BY id)",
	"rank":               "RANK() OVER (ORDER BY id)",
	"dense_rank":         "DENSE_RANK() OVER (ORDER BY id)",
	"percent_rank":       "PERCENT_RANK() OVER (ORDER BY id)",
	"cume_dist":          "CUME_DIST() OVER (ORDER BY id)",
	"ntile":              "NTILE(2) OVER (ORDER BY id)",
	"lag":                "LAG(id) OVER (ORDER BY id)",
	"lead":               "LEAD(id) OVER (ORDER BY id)",
	"first_value":        "FIRST_VALUE(id) OVER (ORDER BY id)",
	"last_value":         "LAST_VALUE(id) OVER (ORDER BY id)",
	"nth_value":          "NTH_VALUE(id, 1) OVER (ORDER BY id)",
	"json_arrayagg":      "JSON_ARRAYAGG(id)",
	"json_objectagg":     "JSON_OBJECTAGG(id, a)",
	"extractvalue":       "EXTRACTVALUE('<a/>', '/a')",
	"updatexml":          "UPDATEXML('<a/>', '/a', 'b')",
	"name_const":         "NAME_CONST('x', 1)",
	"geomcollection":     "GeomCollection(POINT(1, 1))",
	"geometrycollection": "GeometryCollection(POINT(1, 1))",
	"linestring":         "LineString(POINT(1, 1), POINT(2, 2))",
	"multipoint":         "MultiPoint(POINT(1, 1))",
	"multilinestring":    "MultiLineString(LineString(POINT(1, 1), POINT(2, 2)))",
	"point":              "POINT(1, 1)",
	"polygon":            "Polygon(LineString(POINT(0, 0), POINT(1, 0), POINT(1, 1), POINT(0, 0)))",
	"multipolygon":       "MultiPolygon(Polygon(LineString(POINT(0, 0), POINT(1, 0), POINT(1, 1), POINT(0, 0))))",
	"grouping":           "1 FROM t GROUP BY id WITH ROLLUP HAVING GROUPING(id) = 1 UNION SELECT 1",
}

func TestRefusedFunctions(t *testing.T) {
	refused := func(statement string) bool {
		words, err := syntax.read(statement)
		return err != nil || words.callsRefused()
	}
	refusesEveryVariation(t, syntax, refused, "select {load_file} ( '/p' ) from t", "select a from t where # = {sleep} ( # )", "select {shop} . {get_lock} ( 'a' , # )")
	refusesNothingEveryday(t, refused, "SELECT sleep, benchmark FROM nights WHERE load_file IN (1)", "SELECT 'sleep(1)' AS s FROM t", "SELECT a AS sleep FROM t -- sleep(1)",
		"WITH sleep (day, minutes) AS (SELECT 1, 2) SELECT * FROM sleep", "WITH a AS (SELECT 1), sleep (day) AS (SELECT 1) SELECT * FROM sleep", "SELECT * FROM (SELECT 1) AS benchmark (a)", "SELECT * FROM (SELECT 1) benchmark (a)", "SELECT DES_DECRYPT(card, 'key') FROM t")
	for _, statement := range []string{"SELECT (1) + sleep(1)", "SELECT 1, sleep(1) AS a", "WITH a AS (SELECT sleep(1)) SELECT * FROM a", "WITH a (b) AS (SELECT 1) SELECT sleep(b) FROM a"} {
		assert.True(t, refused(statement), statement)
	}
}

// Each function on the list is one of the server's own, and a plan that calls it is complete.
func TestHarmlessFunctions(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MYSQL_DSN to run this test against a real MySQL server")
	}
	parsed, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)
	host, portText, err := net.SplitHostPort(parsed.Addr)
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, err := db.ExecContext(context.Background(), "DROP DATABASE IF EXISTS marmot_functions")
		assert.NoError(t, err)
		_ = db.Close()
	})
	for _, s := range []string{"DROP DATABASE IF EXISTS marmot_functions", "CREATE DATABASE marmot_functions", "CREATE TABLE marmot_functions.t (id INT, a VARCHAR(20), j JSON, g GEOMETRY)"} {
		_, err := db.ExecContext(t.Context(), s)
		require.NoError(t, err, s)
	}
	raw := pluginsdk.RawConfig{"host": host, "port": port, "user": parsed.User, "password": parsed.Passwd, "database": "marmot_functions"}
	s := &Source{}
	plan := func(call string) (*pluginsdk.QueryPlan, error) {
		return s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: "SELECT " + call + " FROM t"})
	}
	// MySQL 26.10 dropped some of the built-ins, so it calls a stored function that has the name of one
	gone := map[string]bool{}
	for _, name := range []string{"md5", "sha", "sha1"} {
		if _, err := db.ExecContext(t.Context(), "DO "+name+"(1)"); err != nil {
			gone[name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(safeFunctions)) {
		if gone[name] {
			continue
		}
		calls := []string{name + "()", name + "(1)", name + "('a', 1)", name + "('a')", name + "(g)", name + "(g, g)", name + "(g, 1)", name + "(j, j)", name + "('a', 1, 1)", name + "('a', 1, 1, 1)"}
		if call := functionCalls[name]; call != "" {
			calls = []string{call}
		}
		var p *pluginsdk.QueryPlan
		var err error
		for _, call := range calls {
			if p, err = plan(call); err == nil {
				break
			}
		}
		if assert.NoError(t, err, name) {
			assert.False(t, p.Incomplete, "%s: %v", name, calls)
			assert.Len(t, p.ReferencedMRNs, 1, name)
		}
	}
	// These tell of other sessions and of earlier statements, or count something up
	for _, call := range []string{"FOUND_ROWS()", "ROW_COUNT()", "LAST_INSERT_ID()", "UUID_SHORT()", "IS_FREE_LOCK('marmot')", "IS_USED_LOCK('marmot')"} {
		p, err := plan(call)
		if assert.NoError(t, err, call) {
			assert.True(t, p.Incomplete, call)
		}
	}
	for _, call := range []string{"LOAD_FILE('/etc/passwd')", "load_file /* a */ ('/etc/passwd')", "`load_file`('/etc/passwd')", "(SELECT load_file('/etc/passwd'))", "SLEEP(0)", "BENCHMARK(1, 1)", "GET_LOCK('marmot', 0)", "RELEASE_LOCK('marmot')", "RELEASE_ALL_LOCKS()", "MASTER_POS_WAIT('a', 1, 0)"} {
		_, err := plan(call)
		assert.ErrorIs(t, err, errReadOnly, call)
		err = s.ExecuteQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: "SELECT " + call}, func(pluginsdk.QueryResultChunk) error {
			t.Error("rows came back from " + call)
			return nil
		})
		assert.ErrorIs(t, err, errReadOnly, call)
	}
	named := pluginsdk.QueryRequest{Statement: "WITH sleep (day, minutes) AS (SELECT 1, 2) SELECT * FROM sleep"}
	_, err = s.PlanQuery(t.Context(), raw, named)
	assert.NoError(t, err)
	assert.NoError(t, s.ExecuteQuery(t.Context(), raw, named, func(pluginsdk.QueryResultChunk) error { return nil }))

	// A stored function is called in place of a built-in only where the list says so
	conn, err := db.Conn(t.Context())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = conn.ExecContext(t.Context(), "USE marmot_functions")
	require.NoError(t, err)
	for _, name := range slices.Sorted(maps.Keys(safeFunctions)) {
		_, err := conn.ExecContext(t.Context(), "CREATE FUNCTION `"+name+"`(x INT) RETURNS INT DETERMINISTIC RETURN 4711")
		require.NoError(t, err, name)
		for _, blank := range []string{"", " "} {
			var got string
			taken := conn.QueryRowContext(t.Context(), "SELECT "+name+blank+"(1)").Scan(&got) == nil && got == "4711"
			assert.Equal(t, gone[name] || blank != "" && needBracket[name], taken, "%s%s(1) calls the stored function", name, blank)
			if !taken {
				continue
			}
			p, err := plan(name + blank + "(1)")
			if assert.NoError(t, err, name) {
				assert.True(t, p.Incomplete, "%s%s(1) calls the stored function", name, blank)
			}
		}
	}

	// A login that may only call the function sees that it is there
	for _, s := range []string{"DROP USER IF EXISTS marmot_caller", "CREATE USER marmot_caller IDENTIFIED BY 'caller'", "GRANT SELECT ON marmot_functions.t TO marmot_caller", "GRANT EXECUTE ON FUNCTION marmot_functions.md5 TO marmot_caller"} {
		_, err := conn.ExecContext(t.Context(), s)
		require.NoError(t, err, s)
	}
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DROP USER IF EXISTS marmot_caller") })
	caller := pluginsdk.RawConfig{"host": host, "port": port, "user": "marmot_caller", "password": "caller", "database": "marmot_functions"}
	p, err := s.PlanQuery(t.Context(), caller, pluginsdk.QueryRequest{Statement: "SELECT md5(1) FROM t"})
	if assert.NoError(t, err) {
		assert.True(t, p.Incomplete)
	}

	// What can stand before a bracket without being called is no name for a function
	for _, name := range slices.Sorted(maps.Keys(beforeBrackets)) {
		if safeFunctions[name] {
			continue
		}
		_, err := conn.ExecContext(t.Context(), "CREATE FUNCTION "+name+" (x INT) RETURNS INT DETERMINISTIC RETURN 4711")
		assert.Error(t, err, name)
	}
}
