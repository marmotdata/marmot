package clickhouse

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRelationMRNMatchesDiscovery(t *testing.T) {
	assert.Equal(t, "mrn://asset/table/clickhouse/qtest.orders", relationMRN(&Config{}, relation{database: "qtest", table: "orders"}))
	assert.Equal(t, "mrn://asset/view/clickhouse/qtest.totals", relationMRN(&Config{}, relation{database: "qtest", table: "totals", view: true}))
}

func TestIsReadStatement(t *testing.T) {
	reads := []string{
		"SELECT 1",
		"  select * from qtest.orders",
		"WITH cte AS (SELECT 1) SELECT * FROM cte",
		"(SELECT 1) UNION ALL (SELECT 2)",
		"-- the latest orders\nSELECT * FROM qtest.orders",
		"/* note */ SELECT 1",
		"# shebang-style comment\nSELECT 1",
	}
	for _, s := range reads {
		assert.True(t, isReadStatement(s), s)
	}

	writes := []string{
		"INSERT INTO qtest.orders VALUES (1, 1, 1)",
		"CREATE TABLE qtest.stolen ENGINE = Memory AS SELECT 1",
		"ALTER TABLE qtest.orders DELETE WHERE id = 1",
		"DROP TABLE qtest.orders",
		"SET max_threads = 1",
		"OPTIMIZE TABLE qtest.orders",
		"-- SELECT\nINSERT INTO qtest.orders VALUES (1, 1, 1)",
		"/* unterminated SELECT",
		"",
		"SELECTED",
	}
	for _, s := range writes {
		assert.False(t, isReadStatement(s), s)
	}
}

func TestCallsExternalTableFunction(t *testing.T) {
	for statement, want := range map[string]bool{
		`SELECT * FROM url('http://evil.example/x.csv', CSV, 'a String')`:                 true,
		`SELECT * FROM s3('https://bucket/x.csv', CSV, 'a String')`:                       true,
		`SELECT * FROM file('/etc/passwd', CSV, 'a String')`:                              true,
		`SELECT * FROM remote('127.0.0.1:9000', system.one)`:                              true,
		`SELECT * FROM remoteSecure('127.0.0.1:9440', system.one)`:                        true,
		`SELECT * FROM mysql('host:3306', 'db', 'tbl', 'user', 'pass')`:                   true,
		`SELECT * FROM postgresql('host:5432', 'db', 'tbl', 'user', 'pass')`:              true,
		`SELECT * FROM jdbc('ds', 'q')`:                                                   true,
		`select o.* from orders o, url (   'http://x', CSV, 'a String') u`:                true,
		"SELECT * FROM orders /* hidden */ CROSS JOIN url(\n'http://x', CSV, 'a String')": true,
		`SELECT * FROM orders WHERE note = 'url(http://x)'`:                               false,
		"SELECT * FROM orders -- url(http://x)\nWHERE id = 1":                             false,
		`SELECT * FROM orders`:                                                   false,
		`SELECT * FROM qtest.orders_view`:                                        false,
		`SELECT * FROM orders WHERE note = 'unterminated`:                        true,
		"SELECT $$'$$ AS a FROM file('/x', CSV, 'a String') WHERE a != $$'$$":    true,
		"SELECT $t$'$t$ AS a FROM file('/x', CSV, 'a String') WHERE a != $$'$$":  true,
		"SELECT 1 /* /* */ ' */ FROM file('/x', CSV, 'a String') WHERE 1 != '1'": true,
		"SELECT * FROM--\nfile('/x', CSV, 'a String')":                           true,
		"SELECT * FROM#\nfile('/x', CSV, 'a String')":                            true,
		"SELECT 1 // '\n FROM file('/x', CSV, 'a String') // '":                  true,
		// A typographic minus sign, which is refused outside quotes
		"SELECT 1 −−1, * FROM url('http://x', CSV)":                                              true,
		"SELECT 1 -−1, * FROM remote('x', 'a', 'b')":                                             true,
		"SELECT 5 −url('http://x') FROM orders":                                                  true,
		"SELECT 1$a$ // $a$, * FROM url('http://x', CSV)":                                        true,
		"SELECT a1$a$ // $a$, * FROM url('http://x', CSV)":                                       false,
		"SELECT 1e--x, * FROM url('http://x', CSV)":                                              true,
		"SELECT 1e-5--x, * FROM url('http://x', CSV)":                                            false,
		"SELECT 1e5-1.5e+3-col1e-x FROM orders":                                                  false,
		"SELECT $a$x$a$$b$ // $b$, * FROM url('x', CSV)":                                         true,
		"SELECT arrayMap(file, ['x.csv']) FROM orders":                                           true,
		"SELECT arrayMap(( (file)), ['x.csv']) FROM orders":                                      true,
		"SELECT arrayMap(file AS f, ['x.csv']) FROM orders":                                      true,
		"SELECT arrayMap((`file` AS f), ['x.csv'])":                                              true,
		"SELECT arraySort(file), arrayJoin(file AS f), arrayMap((x, file) -> file, a, b) FROM a": false,
		"SELECT count(file), arrayMap(x -> x, file) FROM a":                                      false,
		"SELECT 1 −−1, file('x.csv') FROM orders":                                                true,
		"SELECT 1 −− '\n FROM file(' || '/x' FROM orders":                                        true,
		"SELECT 5 − id, id−1 FROM orders":                                                        false,
		"SELECT * APPLY(file) FROM orders":                                                       true,
		"SELECT * APPLY file FROM orders":                                                        true,
		"SELECT * APPLY(`file`) FROM orders":                                                     true,
		"SELECT * APPLY((file)) FROM orders":                                                     true,
		"SELECT COLUMNS('a') APPLY(toString) apply /* a */ ( file, 'p_') FROM orders":            true,
		"SELECT * APPLY(toString) APPLY(x -> x || file), file FROM orders":                       false,
		"SELECT '5 − 3' AS \"a − b\" FROM orders -- −":                                           false,
		"SELECT * FROM file\v('/x', CSV, 'a String')":                                            true,
		"SELECT * FROM file\u00a0('/x', CSV, 'a String')":                                        true,
		"SELECT * FROM file\u200b('/x', CSV, 'a String')":                                        true,
		"SELECT ‘'’ AS a FROM file('/x', CSV, 'a String') WHERE a != ‘'’":                        true,
		"SELECT * FROM “file”('/x', CSV, 'a String')":                                            true,
		"SELECT ‘file(’ AS “a b”, 'München' FROM orders -- all\nLIMIT 3":                         false,
		"SELECT * FROM `f\\x69le`('/x', CSV, 'a String')":                                        true,
		`SELECT * FROM "f\x69le"('/x', CSV, 'a String')`:                                         true,
		"SELECT * FROM “f\\x69le”('/x', CSV, 'a String')":                                        true,
		"SELECT * FROM orders -- file('/x')":                                                     false,
		"SELECT * FROM orders # newest first":                                                    false,
		"SELECT * FROM `file`('/x', CSV, 'a String')":                                            true,
		`SELECT * FROM "file" ('/x', CSV, 'a String')`:                                           true,
		`SELECT 1 AS "'" FROM file('/x', CSV, 'a String') WHERE 1 != "'"`:                        true,
		`SELECT * FROM s3Cluster('c', 'https://b/x')`:                                            true,
		`SELECT * FROM icebergS3('https://b/x')`:                                                 true,
		`SELECT * FROM mongodb('h', 'd', 'c', 'u', 'p')`:                                         true,
		`SELECT * FROM sqlite('/x.db', 't')`:                                                     true,
		"SELECT $$ file('/x') $$, a$b FROM `it's` WHERE \"file\" = 1":                            false,
		`SELECT profile(1), numbers(3) FROM orders /* a /* nested */ file( */`:                   false,
		`SELECT * FROM orders /* unterminated`:                                                   true,
		"SELECT aiGenerate(note) FROM orders":                                                    true,
		"SELECT * FROM orders WHERE aiFilter(note, 'a')":                                         true,
		"SELECT ai, aiGenerated FROM orders WHERE lower(aiGenerate) = 'a'":                       false,
	} {
		assert.Equal(t, want, callsExternalTableFunction(statement), statement)
	}
}

func TestQueryConnsKeepOneConnectionPerConfig(t *testing.T) {
	// clickhouse.Open connects lazily, so these never touch the network.
	open := func() *cachedConn {
		conn, err := clickhouse.Open(&clickhouse.Options{Addr: []string{"127.0.0.1:1"}})
		require.NoError(t, err)
		return &cachedConn{conn: conn}
	}
	var q queryConns
	a, b := q.put("a", open()), q.put("b", open())

	assert.Same(t, a, q.get("a"))
	assert.Same(t, b, q.get("b"))
	assert.Same(t, a, q.put("a", open()), "a connection opened concurrently for the same config is discarded")

	q.drop("a", b)
	assert.Same(t, a, q.get("a"), "dropping a stale entry never removes its replacement")
	q.drop("a", a)
	assert.Nil(t, q.get("a"))

	q.conns["b"].lastUsed = time.Now().Add(-connIdleTTL - time.Second)
	assert.Nil(t, q.get("b"), "an idle connection is closed and forgotten")
}

func TestReadsHoweverTheyAreWritten(t *testing.T) {
	refused := func(statement string) bool {
		return !isReadStatement(statement) || callsExternalTableFunction(statement)
	}
	refusesEveryVariation(t, syntax, refused,
		"select * from {url} ( 'http://x' , CSV , 'a String' )", "select # , {file} ( 'x.csv' ) from t", `select 'it\'s' , "x'y" , * from {remote} ( 'x' , a , b )`, "select $a$'$a$ , * from {s3} ( 'x' )", "select # - {file} ( 'x' )",
		"select {arrayMap} ( {file} , [ 'x' ] )", "select {arrayMap} ( ( {file} ) , [ 'x' ] )", "select {arrayMap} ( {file} as f , [ 'x' ] )", "select * apply ( {file} ) from t", "select * apply {file} from t", "select * from t join {mysql} ( 'h' , 'd' , 't' , 'u' , 'p' ) using ( id )",
		"insert into t values ( # )", "drop table t", "alter table t delete where a = #", "system flush logs")
	for _, s := range []string{"SELECT $ ' $ ' $ ' $, file('x.csv') -- '", "SELECT $ x $ FROM t WHERE a = '$ x $'", "SELECT $x a$ , $x a$file('x.csv')", "SELECT $ é $, file('x') -- $ é $"} {
		assert.True(t, refused(s), s)
	}
	refusesNothingEveryday(t, refused, `SELECT 'it\'s', file, url FROM t WHERE length(file) = 1`, "SELECT arrayMap(x -> x + 1, a), arraySort(file), sumIf(b, c > 1), a.1, b::String FROM t FINAL PREWHERE a = 1 SETTINGS max_threads = 1 # it's one", "SELECT $$it's$$, ‘it’, “a b” FROM t", "SELECT '$ 5', 'a$b' FROM t -- $ 5", "SELECT $session_id, $group_0, 1 AS $x FROM events WHERE $session_id = 'a' ORDER BY $group_0", "SELECT $a, $b FROM t GROUP BY $a, $b")
}

// panickingRows is a result whose rows the driver cannot read.
type panickingRows struct{ driver.Rows }

func (panickingRows) ColumnTypes() []driver.ColumnType { return []driver.ColumnType{oddType{}} }
func (panickingRows) Next() bool                       { return true }
func (panickingRows) Scan(...any) error                { panic("value of type big.Int is not assignable") }

type oddType struct{ driver.ColumnType }

func (oddType) Name() string             { return "m" }
func (oddType) DatabaseTypeName() string { return "Map(UInt8, Int256)" }
func (oddType) ScanType() reflect.Type   { return reflect.TypeFor[string]() }

func TestARowTheDriverPanicsForIsAnError(t *testing.T) {
	err := streamRows(panickingRows{}, 0, func(pluginsdk.QueryResultChunk) error { return nil })
	assert.EqualError(t, err, "scanning row: the ClickHouse driver cannot read a row of Map(UInt8, Int256), wrap the maps in it in toString()")
}

// Every table function of ClickHouse 26.12 that reads from outside it, as system.table_functions lists them.
func TestTableFunctionsThatReadOutside(t *testing.T) {
	for _, name := range strings.Fields(`arrowFlight arrowflight azureBlobStorage azureBlobStorageCluster bigquery cluster clusterAllReplicas cosn deltaLake deltaLakeAzure deltaLakeAzureCluster deltaLakeCluster deltaLakeLocal deltaLakeS3 deltaLakeS3Cluster
		elasticsearch eval executable file fileCluster filesystem gcs hdfs hdfsCluster hive hudi hudiCluster iceberg icebergAzure icebergAzureCluster icebergCluster icebergHDFS icebergHDFSCluster icebergLocal icebergLocalCluster icebergS3 icebergS3Cluster input jdbc
		mongodb mssql mysql odbc oracle oss paimon paimonAzure paimonAzureCluster paimonCluster paimonHDFS paimonHDFSCluster paimonLocal paimonS3 paimonS3Cluster postgresql prometheusQuery prometheusQueryRange redis remote remoteSecure s3 s3Cluster sqlite url urlCluster ytsaurus`) {
		assert.True(t, callsExternalTableFunction("SELECT * FROM "+name+"('a', 'b')"), name)
	}
}
