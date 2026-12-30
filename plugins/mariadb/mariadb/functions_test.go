package mariadb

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
	"json_value":             "JSON_VALUE(j, '$.a')",
	"st_relate":              "ST_RELATE(g, g, 'T********')",
	"to_date":                "TO_DATE('2026', 'YYYY')",
	"vec_distance":           "VEC_DISTANCE(v, VEC_FROMTEXT('[1]'))",
	"vec_distance_cosine":    "VEC_DISTANCE_COSINE(VEC_FROMTEXT('[1]'), VEC_FROMTEXT('[1]'))",
	"vec_distance_euclidean": "VEC_DISTANCE_EUCLIDEAN(VEC_FROMTEXT('[1]'), VEC_FROMTEXT('[1]'))",
	"vec_totext":             "VEC_TOTEXT(VEC_FROMTEXT('[1]'))",
	"cast":                   "CAST(a AS CHAR(5))",
	"convert":                "CONVERT(id, DECIMAL(10, 2))",
	"extract":                "EXTRACT(YEAR FROM a)",
	"position":               "POSITION('a' IN a)",
	"date_add":               "DATE_ADD(a, INTERVAL 1 DAY)",
	"date_sub":               "DATE_SUB(a, INTERVAL 1 DAY)",
	"adddate":                "ADDDATE(a, 1)",
	"subdate":                "SUBDATE(a, 1)",
	"timestampdiff":          "TIMESTAMPDIFF(DAY, a, a)",
	"timestampadd":           "TIMESTAMPADD(DAY, 1, a)",
	"get_format":             "GET_FORMAT(DATE, 'EUR')",
	"row":                    "ROW(id, 1) = ROW(1, 1)",
	"insert":                 "INSERT(a, 1, 1, 'b')",
	"row_number":             "ROW_NUMBER() OVER (ORDER BY id)",
	"rank":                   "RANK() OVER (ORDER BY id)",
	"dense_rank":             "DENSE_RANK() OVER (ORDER BY id)",
	"percent_rank":           "PERCENT_RANK() OVER (ORDER BY id)",
	"cume_dist":              "CUME_DIST() OVER (ORDER BY id)",
	"ntile":                  "NTILE(2) OVER (ORDER BY id)",
	"lag":                    "LAG(id) OVER (ORDER BY id)",
	"lead":                   "LEAD(id) OVER (ORDER BY id)",
	"first_value":            "FIRST_VALUE(id) OVER (ORDER BY id)",
	"last_value":             "LAST_VALUE(id) OVER (ORDER BY id)",
	"nth_value":              "NTH_VALUE(id, 1) OVER (ORDER BY id)",
	"json_arrayagg":          "JSON_ARRAYAGG(id)",
	"json_objectagg":         "JSON_OBJECTAGG(id, a)",
	"extractvalue":           "EXTRACTVALUE('<a/>', '/a')",
	"updatexml":              "UPDATEXML('<a/>', '/a', 'b')",
	"name_const":             "NAME_CONST('x', 1)",
	"geometrycollection":     "GeometryCollection(POINT(1, 1))",
	"linestring":             "LineString(POINT(1, 1), POINT(2, 2))",
	"multipoint":             "MultiPoint(POINT(1, 1))",
	"multilinestring":        "MultiLineString(LineString(POINT(1, 1), POINT(2, 2)))",
	"point":                  "POINT(1, 1)",
	"polygon":                "Polygon(LineString(POINT(0, 0), POINT(1, 0), POINT(1, 1), POINT(0, 0)))",
	"multipolygon":           "MultiPolygon(Polygon(LineString(POINT(0, 0), POINT(1, 0), POINT(1, 1), POINT(0, 0))))",
	"percentile_cont":        "PERCENTILE_CONT(0.5) WITHIN GROUP (ORDER BY id) OVER ()",
	"percentile_disc":        "PERCENTILE_DISC(0.5) WITHIN GROUP (ORDER BY id) OVER ()",
	"median":                 "MEDIAN(id) OVER ()",
	"column_get":             "COLUMN_GET(a, 'x' AS CHAR)",
	"column_add":             "COLUMN_ADD(a, 'x', 1)",
	"column_create":          "COLUMN_CREATE('x', 1)",
	"column_delete":          "COLUMN_DELETE(a, 'x')",
	"json_table":             "(SELECT max(x) FROM JSON_TABLE('[]', '$[*]' COLUMNS (x INT PATH '$', y VARCHAR(5) PATH '$')) AS k)",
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
	dsn := os.Getenv("MARMOT_TEST_MARIADB_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MARIADB_DSN to run this test against a real MariaDB server")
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
	for _, s := range []string{"DROP DATABASE IF EXISTS marmot_functions", "CREATE DATABASE marmot_functions", "CREATE TABLE marmot_functions.t (id INT, a VARCHAR(20), j JSON, g GEOMETRY, v VECTOR(1) NOT NULL, VECTOR INDEX (v))"} {
		_, err := db.ExecContext(t.Context(), s)
		require.NoError(t, err, s)
	}
	raw := pluginsdk.RawConfig{"host": host, "port": port, "user": parsed.User, "password": parsed.Passwd, "database": "marmot_functions"}
	s := &Source{}
	plan := func(call string) (*pluginsdk.QueryPlan, error) {
		return s.PlanQuery(t.Context(), raw, pluginsdk.QueryRequest{Statement: "SELECT " + call + " FROM t"})
	}
	for _, name := range slices.Sorted(maps.Keys(safeFunctions)) {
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
	// MariaDB reads ſ as s and ı as i in the names of its functions
	for _, call := range []string{"LOAD_FILE('/etc/passwd')", "load_file /* a */ ('/etc/passwd')", "`load_file`('/etc/passwd')", "(SELECT load_file('/etc/passwd'))", "SLEEP(0)", "BENCHMARK(1, 1)", "GET_LOCK('marmot', 0)", "RELEASE_LOCK('marmot')", "RELEASE_ALL_LOCKS()", "MASTER_POS_WAIT('a', 1, 0)", "ſleep(0)", "`ſleep`(0)", "load_fıle('/etc/passwd')", "releaſe_lock('marmot')", "releaſe_all_locks()", "maſter_pos_wait('a', 1, 0)", "master_pos_waıt('a', 1, 0)"} {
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

	conn, err := db.Conn(t.Context())
	require.NoError(t, err)
	defer func() { _ = conn.Close() }()
	_, err = conn.ExecContext(t.Context(), "USE marmot_functions")
	require.NoError(t, err)
	// What can stand before a bracket without being called is no name for a function
	for _, name := range slices.Sorted(maps.Keys(beforeBrackets)) {
		if safeFunctions[name] {
			continue
		}
		_, err := conn.ExecContext(t.Context(), "CREATE FUNCTION "+name+" (x INT) RETURNS INT DETERMINISTIC RETURN 4711")
		assert.Error(t, err, name)
	}
}
