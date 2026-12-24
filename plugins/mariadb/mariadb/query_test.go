package mariadb

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The SHOW WARNINGS fixtures below are copied from a MariaDB 11.8 server,
// the same convention parse_test.go uses for information_schema fixtures.

func TestClassifyRead_Reads(t *testing.T) {
	reads := []string{
		"SELECT 1",
		"  select * from orders",
		"WITH t AS (SELECT 1) SELECT * FROM t",
		"(SELECT 1) UNION (SELECT 2)",
		"-- the latest orders\nSELECT * FROM orders",
		"/* note */ VALUES (1)",
		"SELECT 1;",
		"SELECT 1;  ",
		"SELECT @@version",
		"SELECT @@session.time_zone",
	}
	for _, s := range reads {
		_, err := classifyRead(s)
		assert.NoError(t, err, s)
	}
}

func TestClassifyRead_RefusesWrites(t *testing.T) {
	writes := []string{
		"INSERT INTO orders VALUES (1, 1, 1.0)",
		"UPDATE orders SET total = 0",
		"DELETE FROM orders",
		"REPLACE INTO orders VALUES (1, 1, 1.0)",
		"CREATE TABLE stolen (id int)",
		"DROP TABLE orders",
		"ALTER TABLE orders ADD COLUMN x int",
		"TRUNCATE TABLE orders",
		"CALL some_procedure()",
		"LOAD DATA INFILE 'x' INTO TABLE orders",
		"-- SELECT\nINSERT INTO t VALUES (1)",
		"/* unterminated SELECT",
		"",
		"SELECTED",
	}
	for _, s := range writes {
		_, err := classifyRead(s)
		assert.ErrorIs(t, err, errReadOnly, s)
	}
}

func TestClassifyRead_RefusesForbiddenModifiers(t *testing.T) {
	forbidden := []string{
		"SELECT * FROM orders FOR UPDATE",
		"SELECT * FROM orders LOCK IN SHARE MODE",
		"SELECT * FROM orders INTO OUTFILE '/tmp/x.csv'",
		"SELECT * FROM orders INTO DUMPFILE '/tmp/x.csv'",
		"select * from orders for update",
	}
	for _, s := range forbidden {
		_, err := classifyRead(s)
		assert.ErrorIs(t, err, errReadOnly, s)
	}
}

func TestClassifyRead_RefusesUserVariableReadsAndWrites(t *testing.T) {
	// A user variable survives a rolled-back transaction for as long as
	// the pooled connection stays open, so both setting and reading one
	// are refused: together they are a side channel between two callers
	// who happen to share a connection.
	variableStatements := []string{
		"SELECT @leak := (SELECT ssn FROM secret LIMIT 1)",
		"SELECT @leak",
		"SELECT @x, id FROM orders",
		"SELECT id FROM orders WHERE id = @x",
		"SELECT id INTO @x FROM orders LIMIT 1",
	}
	for _, s := range variableStatements {
		_, err := classifyRead(s)
		assert.ErrorIs(t, err, errReadOnly, s)
	}
}

func TestClassifyRead_AllowsSystemVariableReads(t *testing.T) {
	// "@@" reads a system variable, session or global, which nothing a
	// single statement run through Marmot can set, so it carries nothing
	// from one caller to the next.
	reads := []string{
		"SELECT @@version",
		"SELECT @@session.time_zone",
		"SELECT @@GLOBAL.max_connections",
	}
	for _, s := range reads {
		_, err := classifyRead(s)
		assert.NoError(t, err, s)
	}
}

func TestClassifyRead_IgnoresModifierTextInsideLiteralsAndIdentifiers(t *testing.T) {
	// "FOR UPDATE" inside a string, a comment or a backtick-quoted column
	// name is not the clause, and must not cause a false refusal. The same
	// goes for a literal '@' inside a string or a quoted identifier: it is
	// not a reference to a user variable.
	reads := []string{
		`SELECT * FROM orders WHERE note = 'pending for update'`,
		"SELECT * FROM orders -- FOR UPDATE\nWHERE id = 1",
		"SELECT `for update` FROM orders",
		`SELECT * FROM orders WHERE email = 'alice@example.com'`,
		"SELECT `@weird` FROM orders",
	}
	for _, s := range reads {
		_, err := classifyRead(s)
		assert.NoError(t, err, s)
	}
}

func TestClassifyRead_RefusesMultipleStatements(t *testing.T) {
	multi := []string{
		"SELECT 1; DROP TABLE orders",
		"SELECT 1; SELECT 2",
	}
	for _, s := range multi {
		_, err := classifyRead(s)
		assert.ErrorIs(t, err, errReadOnly, s)
	}
}

func TestReferencesUserVariable(t *testing.T) {
	assert.True(t, referencesUserVariable("select @leak"))
	assert.True(t, referencesUserVariable("select @leak := 1"))
	assert.True(t, referencesUserVariable("select 1 into @x"))
	assert.False(t, referencesUserVariable("select @@version"))
	assert.False(t, referencesUserVariable("select @@session.time_zone"))
	assert.False(t, referencesUserVariable("select 1"))
}

func TestCalledNames(t *testing.T) {
	calls := func(statement string) bool {
		words, err := syntax.read(statement)
		if err != nil {
			return true
		}
		names, sure := words.calledNames()
		return !sure || slices.Contains(names, "get_total")
	}

	assert.True(t, calls("SELECT get_total(id) FROM customers"))
	assert.True(t, calls("SELECT shop.get_total(id) FROM customers"))
	assert.True(t, calls("SELECT get_total.part(id) FROM customers"), "a package")
	assert.True(t, calls("SELECT GET_TOTAL(id) FROM customers"))
	assert.False(t, calls("SELECT id FROM customers"))
	assert.False(t, calls("SELECT get_total_other(id) FROM customers"))
	assert.True(t, calls("SELECT `get_total` /* a */ (id), 1 FROM customers"))
	assert.True(t, calls("SELECT * FROM t, (VALUES (`Get_Total` (1))) v"))
	refusesEveryVariation(t, syntax, calls, "select {get_total} ( a ) from t", "select 'it''s' , {shop} . {get_total} ( # ) from t")
}

// A stored function is known by any name the server takes for its own.
func TestCallsStored(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MARIADB_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MARIADB_DSN to run this test against a real MariaDB server")
	}
	db, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	run := func(statement string) {
		_, err := db.ExecContext(ctx, statement)
		require.NoError(t, err, statement)
	}
	run("DROP DATABASE IF EXISTS marmot_calls")
	run("CREATE DATABASE marmot_calls")
	t.Cleanup(func() { _, _ = db.ExecContext(context.Background(), "DROP DATABASE marmot_calls") })
	conn, err := db.Conn(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	_, err = conn.ExecContext(ctx, "USE marmot_calls")
	require.NoError(t, err)
	stored := func(statement string) bool {
		words, err := syntax.read(statement)
		require.NoError(t, err, statement)
		tx, err := conn.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		require.NoError(t, err)
		defer func() { _ = tx.Rollback() }()
		found, err := callsStored(ctx, tx, words, nil)
		require.NoError(t, err, statement)
		return found
	}
	for name, statement := range map[string]string{
		"peek": "SELECT PEEK (1)", "2023_total": "SELECT 2023_total(1)", "7month": "SELECT 7month(1)", "0xpeek": "SELECT 0xpeek(1)", "1_000": "SELECT 1_000(1)", "$abs": "SELECT $abs(1)", "$": "SELECT $ (1)", "café": "SELECT cafe(1)", "total": "SELECT tötal(1)",
	} {
		run("CREATE FUNCTION marmot_calls.`" + name + "`(x INT) RETURNS INT DETERMINISTIC RETURN 4711")
		var got int
		require.NoError(t, conn.QueryRowContext(ctx, statement).Scan(&got), statement)
		require.Equal(t, 4711, got, "the server calls the function")
		assert.True(t, stored(statement), statement)
		assert.False(t, stored("SELECT count(*), lower('é'), round(1.5, 1), x.id, '😀' FROM orders x WHERE id IN (1, 2) AND (id = 1)"))
		run("DROP FUNCTION marmot_calls.`" + name + "`")
	}

	// information_schema lists a package and not the functions in it
	for _, statement := range []string{
		"SET sql_mode = 'ORACLE'", "CREATE PACKAGE shelf AS FUNCTION look(x INT) RETURN INT; END", "CREATE PACKAGE BODY shelf AS FUNCTION look(x INT) RETURN INT AS BEGIN RETURN 4711; END; END", "SET sql_mode = DEFAULT",
	} {
		_, err := conn.ExecContext(ctx, statement)
		require.NoError(t, err, statement)
	}
	for _, statement := range []string{"SELECT shelf.look(1)", "SELECT marmot_calls.Shelf . `look` (1)"} {
		var got int
		require.NoError(t, conn.QueryRowContext(ctx, statement).Scan(&got), statement)
		require.Equal(t, 4711, got, "the server calls the function")
		assert.True(t, stored(statement), statement)
	}
}

func TestParseConfig_DefaultsQueryDatabaseToDatabase(t *testing.T) {
	config, err := parseConfig(map[string]any{"host": "db", "user": "marmot", "database": "shop"})
	require.NoError(t, err)
	assert.Equal(t, "shop", config.QueryDatabase)
}

func TestParseConfig_RespectsAnExplicitQueryDatabase(t *testing.T) {
	config, err := parseConfig(map[string]any{
		"host": "db", "user": "marmot", "database": "shop", "query_database": "reporting",
	})
	require.NoError(t, err)
	assert.Equal(t, "reporting", config.QueryDatabase)
}

// Two sources served by one process must each keep their own connection pool; asking for one never closes the other.
func TestQueryConns_KeepsOnePoolPerConfig(t *testing.T) {
	// sql.Open connects lazily, so these never touch the network.
	open := func() *sql.DB {
		db, err := sql.Open("mysql", "marmot:marmot@tcp(127.0.0.1:1)/shop")
		require.NoError(t, err)
		return db
	}
	var q queryConns
	a, b := q.put("a", open()), q.put("b", open())

	assert.Same(t, a, q.get("a"))
	assert.Same(t, b, q.get("b"))
	assert.NotSame(t, a, b)

	duplicate := open()
	assert.Same(t, a, q.put("a", duplicate), "a pool opened concurrently for the same config is discarded")

	q.conns["a"].lastUsed = time.Now().Add(-connIdleTTL - time.Second)
	assert.Nil(t, q.get("a"), "an idle pool is closed and forgotten")
	assert.Same(t, b, q.get("b"))
}

func TestSource_ImplementsQuerier(t *testing.T) {
	var _ pluginsdk.Querier = &Source{}
}

// TestConnect_NeverKeepsASessionAliveForTheNextCaller is the belt-and-braces
// proof behind classifyRead's user variable refusal, not a test of it: it
// bypasses classifyRead entirely, running statements directly over the pool
// s.connect hands out, exactly like PlanQuery and ExecuteQuery do, so a
// future gap in classifyRead would not get credit it has not earned here.
// "Caller A" sets a user variable and "caller B" reads it, both over the
// same cached pool two unrelated callers through this Source would share;
// MaxIdleConns(0) means every borrow dials a fresh connection, so MariaDB's
// session-scoped state can never cross from one borrow to the next. Set
// MARMOT_TEST_MARIADB_DSN to run it.
func TestConnect_NeverKeepsASessionAliveForTheNextCaller(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MARIADB_DSN")
	if dsn == "" {
		t.Skip("MARMOT_TEST_MARIADB_DSN is not set, skipping MariaDB session isolation test")
	}
	cfg, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)
	host, portStr, err := net.SplitHostPort(cfg.Addr)
	require.NoError(t, err)
	port, err := strconv.Atoi(portStr)
	require.NoError(t, err)

	raw := pluginsdk.RawConfig{
		"host": host, "port": port, "user": cfg.User, "password": cfg.Passwd, "database": cfg.DBName,
	}

	s := &Source{}
	ctx := context.Background()
	db, _, _, err := s.connect(ctx, raw)
	require.NoError(t, err)

	// Caller A: assign a value to a user variable, then let its connection
	// go back to the pool.
	var assigned sql.NullString
	require.NoError(t, db.QueryRowContext(ctx, "SELECT @leak := 'caller-a-secret'").Scan(&assigned))
	require.True(t, assigned.Valid)
	require.Equal(t, "caller-a-secret", assigned.String, "sanity check: the assignment itself must have worked")

	// Caller B: a second, unrelated borrow of the same cached pool reads
	// the same variable name back.
	var leaked sql.NullString
	require.NoError(t, db.QueryRowContext(ctx, "SELECT @leak").Scan(&leaked))
	assert.Falsef(t, leaked.Valid, "caller B must never see caller A's session state, got %q", leaked.String)
}

// The statement's result is a million million rows, so a call that reads on after it has its rows never comes back.
func TestExecuteQueryStopsTheStatement(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_MARIADB_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MARIADB_DSN, such as root:root@tcp(127.0.0.1:3306)/shop, to run this test against a real MariaDB server")
	}
	cc, err := mysql.ParseDSN(dsn)
	require.NoError(t, err)
	host, portText, err := net.SplitHostPort(cc.Addr)
	require.NoError(t, err)
	port, err := strconv.Atoi(portText)
	require.NoError(t, err)
	admin, err := sql.Open("mysql", dsn)
	require.NoError(t, err)
	t.Cleanup(func() { _ = admin.Close() })
	database := cc.DBName
	if database == "" {
		database = "mysql"
	}
	raw := pluginsdk.RawConfig{"host": host, "port": port, "user": cc.User, "password": cc.Passwd, "database": database}

	const endless = `WITH RECURSIVE n AS (SELECT 1 AS i UNION ALL SELECT i + 1 FROM n WHERE i < 1000)
		SELECT a.i AS marmot_test_limit, repeat('x', 100) AS padding FROM n a, n b, n c, n d`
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
	dsn := os.Getenv("MARMOT_TEST_MARIADB_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_MARIADB_DSN to run this test against a real MariaDB server")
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
		require.NoError(t, tx.QueryRowContext(ctx, "SELECT @@SESSION.max_statement_time").Scan(&v))
		return v
	}
	_, err = tx.ExecContext(ctx, "SET SESSION max_statement_time = 5")
	require.NoError(t, err)
	limitAtServer(ctx, tx)
	assert.Equal(t, 5.0, limit(), "a limit the server already sets lower stays")

	_, err = tx.ExecContext(ctx, "SET SESSION max_statement_time = 0")
	require.NoError(t, err)
	limitAtServer(ctx, tx)
	assert.InDelta(t, 31, limit(), 2, "no limit becomes the time the call has left and a second")
}

func TestClassifyReadTakesCommentsAsMariaDBDoes(t *testing.T) {
	for _, statement := range []string{
		"SELECT 1--1, @a := 5\nFROM orders", "SELECT 1--1 FROM orders FOR UPDATE\n", "SELECT 1--1 INTO OUTFILE '/tmp/x'\n",
		"SELECT 1 /*! , @a := 5 */", "SELECT 1 /*M! , @a := 5 */", "SELECT id FROM orders /*!50000 LOCK IN SHARE MODE */", "/*! SELECT */ 1",
	} {
		_, err := classifyRead(statement)
		assert.Error(t, err, statement)
	}
	for _, statement := range []string{"SELECT 1--1 FROM orders", "SELECT id --\tFOR UPDATE\nFROM orders", "SELECT id --\nFROM orders", "SELECT '/*! @a */' FROM orders /* @a */"} {
		_, err := classifyRead(statement)
		assert.NoError(t, err, statement)
	}
}

func TestReadsHoweverTheyAreWritten(t *testing.T) {
	refused := func(s string) bool {
		_, err := classifyRead(s)
		return err != nil
	}
	refusesEveryVariation(t, syntax, refused,
		"select # into outfile '/p'", `select \N into dumpfile '/p' from t`, "select 'it''s' , \"it's\" into outfile '/p'", "select `x'y` , 'a\\'b' into outfile '/p' from t", "select # from t for update", "select # lock in share mode",
		"select @ a := # from t", "select # - # , @ a", "insert into t values ( # )", "update t set a = #", "delete from t", "drop table t", "set @ a = #")
	for _, s := range []string{"SELECT 7 INTO\vOUTFILE '/p'", "SELECT 1.5INTO OUTFILE '/p'", "SELECT 1e5INTO OUTFILE '/p'", `SELECT \NINTO OUTFILE '/p'`, "SELECT 1 /*M!INTO OUTFILE '/p' */", "SELECT 1 /*+ x('*/') */ INTO OUTFILE '/p'"} {
		assert.True(t, refused(s), s)
	}
	refusesNothingEveryday(t, refused, "SELECT /*+ SET_VAR(optimizer_switch = 'mrr_cost_based=off') INDEX(orders `PRIMARY`) */ 1", "SELECT /*+ QB_NAME(`q1`) SET_VAR(time_zone='+00:00') */ id FROM orders", `SELECT 'it\'s', "it's" FROM `+"`into outfile`", "SELECT 1--1 # it's one\nFROM t", "SELECT @@version", "SELECT /*+ MAX_EXECUTION_TIME(1000) */ 1", "SELECT 0x1F, 1 INTERVAL FROM t")
}

func TestClassifyReadLooksPastTextAndComments(t *testing.T) {
	for _, s := range []string{"SELECT 'a;b', \"c;d\", `e;f` FROM t -- g;h\n/* i;j */ WHERE x = 1", `SELECT 'it''s; fine', 'back\'sl;ash' FROM t`, "SELECT 1;", "SELECT 1;  ", "SELECT 1 -- the end"} {
		_, err := classifyRead(s)
		assert.NoError(t, err, s)
	}
	for _, s := range []string{"SELECT 'open", "SELECT /* open", "SELECT `open", "SELECT 1; SELECT 2", "SELECT 1; DROP TABLE orders", "SELECT 'a' ; SELECT 'b;"} {
		_, err := classifyRead(s)
		assert.ErrorIs(t, err, errReadOnly, s)
	}
}
