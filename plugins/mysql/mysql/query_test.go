package mysql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/go-sql-driver/mysql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClassifyStatement(t *testing.T) {
	reads := map[string]statementKind{
		"SELECT 1":                                   readSelect,
		"  select * from orders":                     readSelect,
		"WITH t AS (SELECT 1) SELECT * FROM t":       readSelect,
		"(SELECT 1) UNION (SELECT 2)":                readSelect,
		"-- the latest orders\nSELECT * FROM orders": readSelect,
		"# a trailing comment style\nSELECT 1":       readSelect,
		"/* note */ VALUES ROW(1)":                   readSelect,
		"TABLE orders":                               readSelect,
		"SHOW TABLES":                                readShow,
		"DESC orders":                                readShow,
		"DESCRIBE orders":                            readShow,
	}
	for statement, want := range reads {
		assert.Equal(t, want, classifyStatement(statement), statement)
	}

	writes := []string{
		"INSERT INTO orders VALUES (1)",
		"UPDATE orders SET amount = 1",
		"DELETE FROM orders",
		"DROP TABLE orders",
		"CALL some_procedure()",
		"-- SELECT\nINSERT INTO t VALUES (1)",
		"/* unterminated SELECT",
		"",
		"SELECTED",
	}
	for _, statement := range writes {
		assert.Equal(t, notARead, classifyStatement(statement), statement)
	}
}

// A WITH clause can precede UPDATE or DELETE in MySQL, not just SELECT, so
// classifyStatement alone must not be trusted to prove a WITH-prefixed
// statement only reads; it is the READ ONLY transaction that actually
// refuses the write, and this documents that gap rather than hiding it.
func TestClassifyStatement_WithCanPrecedeAWrite(t *testing.T) {
	assert.Equal(t, readSelect, classifyStatement("WITH t AS (SELECT id FROM orders) UPDATE customers SET name = 'x'"))
}

func TestHasRefusedClause(t *testing.T) {
	refused := []string{
		"SELECT * FROM orders INTO OUTFILE '/tmp/x.csv'",
		"SELECT * FROM orders INTO DUMPFILE '/tmp/x.csv'",
		"SELECT * FROM orders FOR UPDATE",
		"SELECT * FROM orders LOCK IN SHARE MODE",
		"SELECT * FROM orders FOR SHARE",
		"select * from orders for update",
		"SELECT 1--1 FROM orders FOR SHARE",
		"SELECT 1--1 INTO OUTFILE '/tmp/x'",
		"SELECT id FROM orders /*! FOR SHARE */",
		"SELECT 1 /*!80000 INTO OUTFILE '/tmp/x' */",
		"SELECT 1 /*! , 2 */",
	}
	for _, statement := range refused {
		assert.True(t, hasRefusedClause(statement), statement)
	}

	allowed := []string{
		"SELECT * FROM orders",
		"SELECT 'send this FOR UPDATE later' FROM orders",
		"-- FOR UPDATE\nSELECT * FROM orders",
		"SELECT * FROM orders WHERE note = 'into outfile'",
		"SELECT * FROM `FOR UPDATE` AS t",
		"SELECT * FROM orders -- FOR UPDATE",
		"SELECT * FROM orders --\tFOR UPDATE\nWHERE id = 1--1",
		"SELECT * FROM orders --",
		"SELECT '/*! FOR UPDATE */' FROM orders /* FOR UPDATE */",
	}
	for _, statement := range allowed {
		assert.False(t, hasRefusedClause(statement), statement)
	}
}

func TestReferencesUserVariable(t *testing.T) {
	refused := []string{
		"SELECT @leak := data FROM secret LIMIT 1",
		"SELECT 1--1, @leak := data FROM secret",
		"SELECT @leak",
		"SELECT @leak FROM orders",
		"SELECT @`leak`",
		"select @Leak",
	}
	for _, statement := range refused {
		assert.True(t, referencesUserVariable(statement), statement)
	}

	allowed := []string{
		"SELECT * FROM orders",
		"SELECT @@version",
		"SELECT @@session.sql_mode",
		"SELECT 'user@example.com' FROM orders",
		"SELECT * FROM orders WHERE note = '@leak'",
		"SELECT * FROM `my@column`",
		"-- @leak\nSELECT * FROM orders",
		"/* @leak */ SELECT * FROM orders",
	}
	for _, statement := range allowed {
		assert.False(t, referencesUserVariable(statement), statement)
	}
}

func TestOpaqueCalls(t *testing.T) {
	assert.Empty(t, opaqueCalls("SELECT COUNT(*), UPPER(name) FROM customers", nil))
	assert.Equal(t, []string{"add_one"}, opaqueCalls("SELECT add_one(amount) FROM orders", nil))
	assert.Equal(t, []string{"otherdb.add_one"}, opaqueCalls("SELECT otherdb.add_one(amount) FROM orders", nil))
	assert.Empty(t, opaqueCalls("SELECT 'call add_one(1) in this string' FROM orders", nil), "a call inside a string literal is not a call")
}

// Two sources served by one process must each keep their own connection;
// asking for one never closes the other.
func TestQueryConnsKeepOneConnectionPerConfig(t *testing.T) {
	// sql.Open connects lazily, so these never touch the network.
	open := func() *sql.DB {
		db, err := sql.Open("mysql", "u:p@tcp(127.0.0.1:1)/db")
		require.NoError(t, err)
		return db
	}
	var q queryConns
	a, b := q.put("a", open()), q.put("b", open())

	assert.Same(t, a, q.get("a"))
	assert.Same(t, b, q.get("b"))
	assert.NotSame(t, a, b)

	assert.Same(t, a, q.put("a", open()), "a connection opened concurrently for the same config is discarded")

	q.conns["a"].lastUsed = time.Now().Add(-connIdleTTL - time.Second)
	assert.Nil(t, q.get("a"), "an idle connection is closed and forgotten")
	assert.Same(t, b, q.get("b"))
}

// TestQuery_Integration exercises PlanQuery and ExecuteQuery against a real
// MySQL server. Point MARMOT_TEST_MYSQL_DSN at a throwaway instance with
// enough privilege to create its own database, for example:
//
//	docker run -d --name qtest-mysql -p 55530:3306 -e MYSQL_ROOT_PASSWORD=rootpw mysql:8
//	MARMOT_TEST_MYSQL_DSN="root:rootpw@tcp(127.0.0.1:55530)/" go test ./...
//	docker rm -f qtest-mysql
//
// The test creates and drops its own database, so it is safe to run against
// a persistent instance too. The Source under test connects with the same
// credentials; README.md recommends a SELECT-only account for a real
// deployment, which this test does not need in order to exercise planning.
func TestQuery_Integration(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MYSQL_DSN to run the data query tests against a real MySQL server")
	}

	connConfig, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)

	ctx := context.Background()
	admin, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })
	require.NoError(t, admin.PingContext(ctx))

	const testDB = "marmot_query_test"
	_, err = admin.ExecContext(ctx, "DROP DATABASE IF EXISTS "+testDB)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+testDB)
	})

	for _, stmt := range []string{
		"CREATE DATABASE " + testDB,
		"CREATE TABLE " + testDB + ".orders (id INT PRIMARY KEY, customer_id INT, amount DECIMAL(10,2))",
		"CREATE TABLE " + testDB + ".customers (id INT PRIMARY KEY, name VARCHAR(100))",
		"CREATE VIEW " + testDB + ".order_summary AS SELECT o.id, c.name, o.amount FROM " + testDB + ".orders o JOIN " + testDB + ".customers c ON o.customer_id = c.id",
		"CREATE FUNCTION " + testDB + ".nap(s INT) RETURNS INT NO SQL RETURN sleep(s)",
		"CREATE FUNCTION " + testDB + ".add_one(x INT) RETURNS INT DETERMINISTIC RETURN x + 1",
		"INSERT INTO " + testDB + ".customers VALUES (1, 'Alice'), (2, 'Bob')",
		"INSERT INTO " + testDB + ".orders VALUES (1, 1, 10.50), (2, 2, 20.00), (3, 1, 5.25)",
		"CREATE FUNCTION " + testDB + ".secrets() RETURNS INT READS SQL DATA RETURN (SELECT count(*) FROM " + testDB + ".customers)",
		"CREATE VIEW " + testDB + ".view_function AS SELECT " + testDB + ".secrets() AS s",
		// secret and public_t exist so that a plan which mistook an alias
		// for a real table, the way EXPLAIN's own table_name field does,
		// would name public_t while the statement actually reads secret.
		"CREATE TABLE " + testDB + ".secret (id INT PRIMARY KEY, data VARCHAR(50)) PARTITION BY HASH(id) PARTITIONS 2",
		"CREATE TABLE " + testDB + ".public_t (id INT PRIMARY KEY, data VARCHAR(50))",
		"CREATE VIEW " + testDB + ".view_scalar AS SELECT id, (SELECT max(id) FROM " + testDB + ".secret) AS s FROM " + testDB + ".orders",
		"CREATE VIEW " + testDB + ".view_grouped AS SELECT data, count(*) AS n FROM " + testDB + ".secret GROUP BY data",
		"CREATE VIEW " + testDB + ".view_hinted AS SELECT s.data FROM " + testDB + ".orders o USE INDEX FOR JOIN (PRIMARY) STRAIGHT_JOIN " + testDB + ".secret s",
		"CREATE TABLE " + testDB + ".part (id INT) ENGINE = MyISAM",
		"CREATE TABLE " + testDB + ".merged (id INT) ENGINE = MERGE UNION = (" + testDB + ".part)",
		"INSERT INTO " + testDB + ".secret VALUES (1, 's1'), (2, 's2')",
		"INSERT INTO " + testDB + ".public_t VALUES (1, 'p1')",
	} {
		_, err := admin.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	host, port, err := splitHostPort(connConfig.Addr)
	require.NoError(t, err)
	raw := pluginsdk.RawConfig{
		"host": host, "port": port,
		"user": connConfig.User, "password": connConfig.Passwd,
		"database": testDB,
	}

	s := &Source{}

	t.Run("plain table keeps its own MRN", func(t *testing.T) {
		plan, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT * FROM orders"})
		require.NoError(t, err)
		require.NotNil(t, plan)
		assert.Equal(t, []string{"mrn://asset/table/mysql/" + testDB + ".orders"}, plan.ReferencedMRNs)
		assert.False(t, plan.Incomplete)
	})

	for statement, want := range map[string]string{
		"SELECT (SELECT max(id) FROM secret), id FROM orders":                                                   "orders secret",
		"SELECT id FROM orders WHERE id = (SELECT count(*) FROM secret)":                                        "orders secret",
		"SELECT id FROM orders WHERE id IN (SELECT id FROM secret)":                                             "orders secret",
		"SELECT id FROM orders WHERE 1 = 0 AND EXISTS (SELECT 1 FROM secret)":                                   "orders secret",
		"SELECT id FROM orders ORDER BY (SELECT max(id) FROM secret)":                                           "orders secret",
		"SELECT max(m) FROM (SELECT max(id) AS m FROM secret) z":                                                "secret",
		"SELECT s FROM view_scalar":                                                                             "orders secret",
		"SELECT * FROM view_grouped":                                                                            "secret view:view_grouped",
		"WITH public_t AS (SELECT id FROM secret) SELECT * FROM public_t":                                       "secret",
		"WITH t AS (SELECT count(*) AS n FROM secret) SELECT * FROM t x, t":                                     "secret",
		"WITH RECURSIVE t AS (SELECT 1 AS n UNION ALL SELECT n + 1 FROM t WHERE n < 3) SELECT * FROM t, orders": "orders",
		"SELECT id FROM secret PARTITION (p0) public_t USE INDEX (PRIMARY)":                                     "secret",
		"SELECT ' from `customers` ', id AS ` from ``customers`` ` FROM orders":                                 "orders",
		"SELECT o.id FROM orders o USE INDEX FOR ORDER BY (PRIMARY) JOIN secret ORDER BY o.id":                  "orders secret",
		"SELECT o.id FROM orders o IGNORE INDEX FOR JOIN (PRIMARY) FORCE INDEX FOR GROUP BY (PRIMARY), secret":  "orders secret",
		"SELECT * FROM view_hinted":                                                                             "orders secret",
		"SELECT trim(both ' ' from data) FROM secret":                                                           "secret",
		"(SELECT id FROM orders) UNION (SELECT id FROM secret LIMIT 1)":                                         "orders secret",
		"TABLE secret": "secret",
		"SELECT id FROM secret WHERE data = '😀' /* 🎉 it's € */":                                                                  "secret",
		"SELECT id FROM orders WHERE id = (SELECT exp(max(id) * 1000) FROM secret)":                                              "orders secret",
		"SELECT id FROM orders GROUP BY id WITH ROLLUP WINDOW w AS (ORDER BY id), secret AS (w) UNION ALL SELECT id FROM secret": "orders secret",
		"SELECT id FROM secret WINDOW secret AS (ORDER BY id)":                                                                   "secret",
		"SELECT sum(id) OVER secret FROM secret WINDOW secret AS (ORDER BY id)":                                                  "secret",
		"SELECT id FROM orders WHERE id IN (SELECT id FROM secret WINDOW secret AS (ORDER BY id))":                               "orders secret",
		"SELECT id FROM orders WINDOW w AS (ORDER BY id), secret AS (w) UNION ALL SELECT id FROM secret":                         "orders secret",
		"SELECT (WITH secret AS (SELECT 1 AS id) SELECT max(id) FROM secret), id FROM secret":                                    "secret",
		"SELECT id FROM (WITH secret AS (SELECT 1 AS id) SELECT id FROM secret) x UNION ALL SELECT id FROM secret":               "secret",
	} {
		plan, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement})
		if !assert.NoError(t, err, statement) {
			continue
		}
		var mrns []string
		for _, name := range strings.Fields(want) {
			kind, table, view := strings.Cut(name, ":")
			if !view {
				kind, table = "table", name
			}
			mrns = append(mrns, "mrn://asset/"+kind+"/mysql/"+testDB+"."+table)
		}
		assert.ElementsMatch(t, mrns, plan.ReferencedMRNs, statement)
		assert.False(t, plan.Incomplete, statement)
	}

	t.Run("planning runs no part of the statement", func(t *testing.T) {
		began := time.Now()
		for _, statement := range []string{
			"SELECT id FROM orders WHERE id = (SELECT nap(3))",
			"SELECT id FROM orders WHERE id = 1 AND amount = (SELECT id + nap(3) FROM secret WHERE id = 1)",
			"SELECT * FROM (SELECT nap(3)) z",
			"SELECT id FROM orders WHERE nap(3)",
		} {
			_, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement})
			assert.NoError(t, err, statement)
		}
		assert.Less(t, time.Since(began), 3*time.Second)
	})

	t.Run("a column that does not exist is an error", func(t *testing.T) {
		_, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT nothing FROM orders"})
		assert.ErrorContains(t, err, "Unknown column")
	})

	t.Run("what reads tables out of sight is incomplete", func(t *testing.T) {
		for _, statement := range []string{
			"SELECT s FROM view_function",
			"SELECT id FROM merged",
			"SELECT id FROM orders WHERE id = (SELECT count(*) FROM information_schema.TABLES)",
		} {
			plan, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement})
			if assert.NoError(t, err, statement) {
				assert.True(t, plan.Incomplete, statement)
			}
		}
	})

	t.Run("an account that may not read a view's definition gets an incomplete plan", func(t *testing.T) {
		for _, stmt := range []string{
			"DROP USER IF EXISTS marmot_query_reader", "CREATE USER marmot_query_reader IDENTIFIED BY 'reads'",
			"GRANT SELECT ON " + testDB + ".order_summary TO marmot_query_reader",
		} {
			_, err := admin.ExecContext(ctx, stmt)
			require.NoError(t, err, stmt)
		}
		t.Cleanup(func() { _, _ = admin.ExecContext(context.Background(), "DROP USER marmot_query_reader") })
		as := maps.Clone(raw)
		as["user"], as["password"] = "marmot_query_reader", "reads"
		plan, err := s.PlanQuery(ctx, as, pluginsdk.QueryRequest{Statement: "SELECT * FROM order_summary"})
		require.NoError(t, err)
		assert.True(t, plan.Incomplete)
	})

	t.Run("a joined view expands to both tables it reads, by their real names", func(t *testing.T) {
		plan, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT * FROM order_summary"})
		require.NoError(t, err)
		require.NotNil(t, plan)
		assert.ElementsMatch(t, []string{"mrn://asset/table/mysql/" + testDB + ".orders", "mrn://asset/table/mysql/" + testDB + ".customers"}, plan.ReferencedMRNs)
	})

	t.Run("aliased tables resolve to their real names, not the alias", func(t *testing.T) {
		plan, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT o.id, c.name FROM orders o JOIN customers c ON o.customer_id = c.id"})
		require.NoError(t, err)
		require.NotNil(t, plan)
		assert.ElementsMatch(t, []string{"mrn://asset/table/mysql/" + testDB + ".orders", "mrn://asset/table/mysql/" + testDB + ".customers"}, plan.ReferencedMRNs)
	})

	t.Run("a stored function marks the plan incomplete", func(t *testing.T) {
		plan, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT add_one(amount) FROM orders"})
		require.NoError(t, err)
		require.NotNil(t, plan)
		assert.True(t, plan.Incomplete)
	})

	// A value stashed in a user variable outlives the transaction that set
	// it, for as long as the session does, so one caller's
	// "SELECT @leak := data FROM secret" could otherwise still answer
	// a later, unrelated caller's bare "SELECT @leak" on the same pooled
	// connection. Both the write and the read are refused outright.
	userVariableStatements := []string{
		"SELECT @leak := data FROM secret LIMIT 1",
		"SELECT @leak",
	}
	for _, statement := range userVariableStatements {
		t.Run("PlanQuery refuses a user variable: "+statement, func(t *testing.T) {
			_, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement})
			require.Error(t, err)
		})
		t.Run("ExecuteQuery refuses a user variable: "+statement, func(t *testing.T) {
			err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement}, func(pluginsdk.QueryResultChunk) error { return nil })
			require.Error(t, err)
		})
	}

	// Belt and braces, independent of the refusal above: even a form of
	// session state this plugin has not thought to refuse must not survive
	// from one call to the next on a pooled connection. This bypasses
	// ExecuteQuery and sets a user variable directly through the same pool
	// s.connect hands out, to prove the pool itself, not the statement
	// check, is what stops it from being seen again.
	t.Run("the connection pool never lets session state outlive the call that set it", func(t *testing.T) {
		db, _, _, err := s.connect(ctx, raw)
		require.NoError(t, err)

		_, err = db.ExecContext(ctx, "SET @leak = 'top-secret'")
		require.NoError(t, err)

		var leak sql.NullString
		require.NoError(t, db.QueryRowContext(ctx, "SELECT @leak").Scan(&leak))
		assert.False(t, leak.Valid, "a fresh connection must not see a variable set on a previous one")
	})

	// public_t is a real table distinct from secret. Each of these statements
	// aliases secret as public_t, so a plan that mistook EXPLAIN's own
	// table_name field, which holds the alias, for the real table would wrongly
	// name public_t; a grant limited to public_t must never cover secret. Each
	// construct here is something that sits between the real table name and
	// the alias in the statement, confirmed against the plugin's own parsing
	// rather than assumed: a PARTITION clause, an index hint, redundant
	// parentheses, explicit backtick quoting, a comment, and a derived table
	// that happens to reuse the same alias.
	adversarialAliases := map[string]string{
		"plain alias collision":        "SELECT * FROM secret AS public_t WHERE id = 1",
		"partition clause":             "SELECT * FROM secret PARTITION (p0) AS public_t",
		"index hint":                   "SELECT * FROM secret AS public_t USE INDEX (PRIMARY) WHERE public_t.id = 1",
		"redundant parentheses":        "SELECT * FROM (secret AS public_t JOIN customers ON 1 = 1) LIMIT 1",
		"explicit backtick quoting":    "SELECT * FROM `secret` AS `public_t`",
		"a comment before the alias":   "SELECT * FROM secret /* hide */ AS public_t",
		"a derived table as the alias": "SELECT * FROM (SELECT id, data FROM secret) AS public_t",
	}
	for name, statement := range adversarialAliases {
		t.Run("alias collision ("+name+") names the real table, not the alias", func(t *testing.T) {
			plan, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement})
			require.NoError(t, err)
			require.NotNil(t, plan)
			if plan.Incomplete {
				return
			}
			assert.Contains(t, plan.ReferencedMRNs, "mrn://asset/table/mysql/"+testDB+".secret", statement)
			assert.NotContains(t, plan.ReferencedMRNs, "mrn://asset/table/mysql/"+testDB+".public_t", statement)
		})
	}

	t.Run("SHOW cannot be planned and falls back to a whole-source grant", func(t *testing.T) {
		plan, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SHOW TABLES"})
		require.NoError(t, err)
		assert.Nil(t, plan)
	})

	refused := []string{
		"INSERT INTO customers VALUES (99, 'z')",
		"UPDATE customers SET name = 'z' WHERE id = 1",
		"DELETE FROM customers WHERE id = 1",
		"DROP TABLE customers",
		"SELECT 1; SELECT 2",
		"SELECT * FROM orders INTO OUTFILE '/tmp/marmot_query_test_leak.csv'",
		"SELECT * FROM orders FOR UPDATE",
		"SELECT * FROM orders LOCK IN SHARE MODE",
	}
	for _, statement := range refused {
		t.Run("PlanQuery refuses: "+statement, func(t *testing.T) {
			_, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement})
			require.Error(t, err)
		})
		t.Run("ExecuteQuery refuses: "+statement, func(t *testing.T) {
			err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement}, func(pluginsdk.QueryResultChunk) error { return nil })
			require.Error(t, err)
		})
	}

	t.Run("execute streams rows with column types", func(t *testing.T) {
		var columns []pluginsdk.QueryColumn
		var rows [][]any
		err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT id, name FROM customers ORDER BY id"}, func(chunk pluginsdk.QueryResultChunk) error {
			if chunk.Columns != nil {
				columns = chunk.Columns
			}
			rows = append(rows, chunk.Rows...)
			return nil
		})
		require.NoError(t, err)
		require.Len(t, columns, 2)
		assert.Equal(t, "id", columns[0].Name)
		assert.NotEmpty(t, columns[0].Type)
		require.Len(t, rows, 2)
		assert.Equal(t, "Alice", rows[0][1])
	})

	t.Run("a decimal column streams as a string", func(t *testing.T) {
		var rows [][]any
		err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT amount FROM orders WHERE id = 1"}, func(chunk pluginsdk.QueryResultChunk) error {
			rows = append(rows, chunk.Rows...)
			return nil
		})
		require.NoError(t, err)
		require.Len(t, rows, 1)
		assert.Equal(t, "10.50", rows[0][0])
	})

	t.Run("a statement with no rows still carries the schema", func(t *testing.T) {
		var columns []pluginsdk.QueryColumn
		var chunks int
		err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT id FROM customers WHERE id < 0"}, func(chunk pluginsdk.QueryResultChunk) error {
			chunks++
			columns = chunk.Columns
			return nil
		})
		require.NoError(t, err)
		assert.Equal(t, 1, chunks)
		require.Len(t, columns, 1)
	})

	t.Run("max rows is honoured", func(t *testing.T) {
		var rows [][]any
		err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT * FROM orders", MaxRows: 2}, func(chunk pluginsdk.QueryResultChunk) error {
			rows = append(rows, chunk.Rows...)
			return nil
		})
		require.NoError(t, err)
		assert.Len(t, rows, 2)
	})
}

func splitHostPort(addr string) (string, int, error) {
	i := strings.LastIndex(addr, ":")
	if i < 0 {
		return "", 0, fmt.Errorf("invalid address %q", addr)
	}
	var port int
	if _, err := fmt.Sscanf(addr[i+1:], "%d", &port); err != nil {
		return "", 0, err
	}
	return addr[:i], port, nil
}

// The statement's result is a million million rows, so a call that reads on after it has its rows never comes back.
func TestExecuteQueryStopsTheStatement(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MYSQL_DSN, such as root:root@tcp(127.0.0.1:3306)/shop, to run this test against a real MySQL server")
	}
	cc, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)
	host, port, err := splitHostPort(cc.Addr)
	require.NoError(t, err)
	admin, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })
	database := cc.DBName
	if database == "" {
		database = "mysql"
	}
	raw := pluginsdk.RawConfig{"host": host, "port": port, "user": cc.User, "password": cc.Passwd, "database": database}

	// The hint keeps MySQL from joining the tables in memory before it sends a row.
	const endless = `WITH RECURSIVE n AS (SELECT 1 AS i UNION ALL SELECT i + 1 FROM n WHERE i < 1000)
		SELECT /*+ NO_BNL() */ a.i AS marmot_test_limit, repeat('x', 100) AS padding FROM n a, n b, n c, n d`
	s := &Source{}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	// Reading on ignores the deadline, so each call is waited for here instead.
	run := func(ctx context.Context, maxRows int64, emit func(pluginsdk.QueryResultChunk) error) error {
		done := make(chan error, 1)
		go func() {
			done <- s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: endless, MaxRows: maxRows}, emit)
		}()
		select {
		case err := <-done:
			return err
		case <-time.After(20 * time.Second):
			t.Fatal("the call is still reading the result")
			return nil
		}
	}

	// More calls than the pool has connections, so one that is never given back would block the last ones.
	for range 8 {
		var rows int
		err := run(ctx, 1001, func(chunk pluginsdk.QueryResultChunk) error {
			rows += len(chunk.Rows)
			return nil
		})
		require.NoError(t, err)
		require.Equal(t, 1001, rows)
	}

	gone := errors.New("the reader went away")
	err = run(ctx, 0, func(pluginsdk.QueryResultChunk) error { return gone })
	require.ErrorIs(t, err, gone)

	// Many times over, since losing a race between the caller's cancel and the rows closing is what would leave one reading.
	for range 100 {
		callCtx, stop := context.WithCancel(ctx)
		err = run(callCtx, 0, func(pluginsdk.QueryResultChunk) error {
			stop()
			return nil
		})
		stop()
		require.ErrorIs(t, err, context.Canceled, "a caller's own cancel is still an error")
	}

	// This one works without sending a row, so the server cannot tell from the connection that the caller has gone.
	short, cancelShort := context.WithTimeout(ctx, time.Second)
	defer cancelShort()
	const silent = `WITH RECURSIVE n AS (SELECT 1 AS i UNION ALL SELECT i + 1 FROM n WHERE i < 1000)
		SELECT count(*) AS marmot_test_limit FROM n a, n b, n c, n d WHERE a.i * b.i + c.i * d.i = 0`
	err = s.ExecuteQuery(short, raw, pluginsdk.QueryRequest{Statement: silent}, func(pluginsdk.QueryResultChunk) error { return nil })
	require.ErrorIs(t, err, context.DeadlineExceeded)

	require.Eventually(t, func() bool {
		var running int
		err := admin.QueryRowContext(ctx, `SELECT count(*) FROM information_schema.processlist WHERE id <> connection_id() AND info LIKE '%marmot_test_limit%'`).Scan(&running)
		return err == nil && running == 0
	}, 5*time.Second, 50*time.Millisecond, "nothing is left running at the source")
}

func TestLimitAtServerKeepsAStricterLimit(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MYSQL_DSN to run this test against a real MySQL server")
	}
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	require.NoError(t, err)
	defer func() { _ = tx.Rollback() }()

	limit := func() (v float64) {
		require.NoError(t, tx.QueryRowContext(ctx, "SELECT @@SESSION.max_execution_time").Scan(&v))
		return v
	}
	_, err = tx.ExecContext(ctx, "SET SESSION max_execution_time = 5")
	require.NoError(t, err)
	limitAtServer(ctx, tx)
	assert.Equal(t, 5.0, limit(), "a limit the server already sets lower stays")

	_, err = tx.ExecContext(ctx, "SET SESSION max_execution_time = 0")
	require.NoError(t, err)
	limitAtServer(ctx, tx)
	assert.InDelta(t, 31000, limit(), 2000, "no limit becomes the time the call has left and a second")
}

func TestReadsHoweverTheyAreWritten(t *testing.T) {
	refused := func(s string) bool {
		return classifyStatement(s) == notARead || hasRefusedClause(s) || referencesUserVariable(s)
	}
	refusesEveryVariation(t, syntax, refused,
		"select # into outfile '/p'", `select \N into dumpfile '/p' from t`, "select 'it''s' , \"it's\" into outfile '/p'", "select `x'y` , 'a\\'b' into outfile '/p' from t", "select # from t for update", "select # lock in share mode",
		"select @ a := # from t", "select # - # , @ a", "insert into t values ( # )", "update t set a = #", "delete from t", "drop table t", "set @ a = #")
	for _, s := range []string{"SELECT 7 INTO\vOUTFILE '/p'", "SELECT 1.5INTO OUTFILE '/p'", "SELECT 1e5INTO OUTFILE '/p'", `SELECT \NINTO OUTFILE '/p'`, "SELECT 1 /*!INTO OUTFILE '/p' */", "SELECT 1 /*+ x('*/') */ INTO OUTFILE '/p'"} {
		assert.True(t, refused(s), s)
	}
	refusesNothingEveryday(t, refused, "SELECT /*+ SET_VAR(optimizer_switch = 'mrr_cost_based=off') INDEX(orders `PRIMARY`) */ 1", "SELECT /*+ QB_NAME(`q1`) SET_VAR(time_zone='+00:00') */ id FROM orders", `SELECT 'it\'s', "it's" FROM `+"`into outfile`", "SELECT 1--1 # it's one\nFROM t", "SELECT @@version", "SELECT a->'$.b', a->>'$.b' FROM t USE INDEX (PRIMARY)", "SELECT /*+ MAX_EXECUTION_TIME(1000) */ 1", "SELECT 0x1F, 1 INTERVAL FROM t")
}

func TestOpaqueCallsHoweverTheyAreWritten(t *testing.T) {
	opaque := func(statement string) bool { return len(opaqueCalls(statement, nil)) > 0 }
	refusesEveryVariation(t, syntax, opaque, "select {add_one} ( a ) from t", "select a , {shop} . {add_one} ( # ) from t", "select 'it''s' , {shop} . lower ( a ) from t", "select a from t where a = # and {add_one} ( a ) = #")
	for _, s := range []string{"SELECT `lower`(a)", "SELECT count (a)", "SELECT ſum(a)", "SELECT x\u00a0lower(a)", "SELECT shop.lower(a)", "SELECT any (1)", "SELECT a = any (1)", "SELECT 1 AS a, peek (1)", "SELECT 'a", "SELECT 1abs(1)", "SELECT 7month(1)", "SELECT $abs(1)", "SELECT 1_000(1)", "SELECT $(1)", "SELECT 1AND (2)", "SELECT sum\n(a)", "SELECT trim/**/(a)"} {
		assert.True(t, opaque(s), s)
	}
	for _, s := range []string{
		"SELECT COUNT(*), Upper(name), IF (a, 1, 2) FROM t WHERE a IN (1) AND (b OR (c)) AND NOT (d) AND EXISTS (SELECT 1)", "WITH a (b, c) AS (SELECT 1, 2), d (e) AS (SELECT 1) SELECT * FROM a JOIN d USING (b)",
		"SELECT SUM(a) OVER (PARTITION BY b) FROM t USE INDEX (PRIMARY) UNION (SELECT 1)", "SELECT 1 AND (2), COALESCE (note, 1), LOWER (x), ROUND /* a */ (x, 1)", "SELECT id FROM t PARTITION (p0) UNION ALL (SELECT 1)",
		"SELECT * FROM t WHERE MATCH (a) AGAINST ('x') AND b = ANY (SELECT 1)", "SELECT CAST(a AS DECIMAL (10, 2)) FROM t STRAIGHT_JOIN (SELECT 1) AS d (b)",
	} {
		assert.Empty(t, opaqueCalls(s, nil), s)
	}
}
