package clickhouse

import (
	"testing"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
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
		// Two minus signs, which begin no comment
		"SELECT 1 −−1, * FROM url('http://x', CSV)":                            true,
		"SELECT 1 -−1, * FROM remote('x', 'a', 'b')":                           true,
		"SELECT 5 −url('http://x') FROM orders":                                true,
		"SELECT 1$a$ // $a$, * FROM url('http://x', CSV)":                      true,
		"SELECT a1$a$ // $a$, * FROM url('http://x', CSV)":                     false,
		"SELECT 1e--x, * FROM url('http://x', CSV)":                            true,
		"SELECT 1e-5--x, * FROM url('http://x', CSV)":                          false,
		"SELECT 1e5-1.5e+3-col1e-x FROM orders":                                false,
		"SELECT $a$x$a$$b$ // $b$, * FROM url('x', CSV)":                       true,
		"SELECT arrayMap(file, ['x.csv']) FROM orders":                         true,
		"SELECT count(file), arrayMap(x -> x, file) FROM a":                    false,
		"SELECT 1 −−1, file('x.csv') FROM orders":                              true,
		"SELECT 1 −− '\n FROM file(' || '/x' FROM orders":                      false,
		"SELECT * FROM file\v('/x', CSV, 'a String')":                          true,
		"SELECT * FROM file\u00a0('/x', CSV, 'a String')":                      true,
		"SELECT * FROM file\u200b('/x', CSV, 'a String')":                      true,
		"SELECT ‘'’ AS a FROM file('/x', CSV, 'a String') WHERE a != ‘'’":      true,
		"SELECT * FROM “file”('/x', CSV, 'a String')":                          true,
		"SELECT ‘file(’ AS “a b”, 'München' FROM orders -- all\nLIMIT 3":       false,
		"SELECT * FROM `f\\x69le`('/x', CSV, 'a String')":                      true,
		`SELECT * FROM "f\x69le"('/x', CSV, 'a String')`:                       true,
		"SELECT * FROM “f\\x69le”('/x', CSV, 'a String')":                      true,
		"SELECT * FROM orders -- file('/x')":                                   false,
		"SELECT * FROM orders # newest first":                                  false,
		"SELECT * FROM `file`('/x', CSV, 'a String')":                          true,
		`SELECT * FROM "file" ('/x', CSV, 'a String')`:                         true,
		`SELECT 1 AS "'" FROM file('/x', CSV, 'a String') WHERE 1 != "'"`:      true,
		`SELECT * FROM s3Cluster('c', 'https://b/x')`:                          true,
		`SELECT * FROM icebergS3('https://b/x')`:                               true,
		`SELECT * FROM mongodb('h', 'd', 'c', 'u', 'p')`:                       true,
		`SELECT * FROM sqlite('/x.db', 't')`:                                   true,
		"SELECT $$ file('/x') $$, a$b FROM `it's` WHERE \"file\" = 1":          false,
		`SELECT profile(1), numbers(3) FROM orders /* a /* nested */ file( */`: false,
		`SELECT * FROM orders /* unterminated`:                                 true,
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
