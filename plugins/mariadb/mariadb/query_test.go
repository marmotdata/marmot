package mariadb

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"os"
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

func TestStripLiteralsAndComments_BlanksLiteralsAndComments(t *testing.T) {
	code, ok := stripLiteralsAndComments("SELECT 'a;b', \"c;d\", `e;f` FROM t -- g;h\n/* i;j */ WHERE x = 1")
	require.True(t, ok)
	assert.NotContains(t, code, "a;b")
	assert.NotContains(t, code, "c;d")
	assert.NotContains(t, code, "e;f")
	assert.NotContains(t, code, "g;h")
	assert.NotContains(t, code, "i;j")
	assert.Contains(t, code, "FROM t")
	assert.Contains(t, code, "WHERE x = 1")
}

func TestStripLiteralsAndComments_HandlesEscapesAndDoubling(t *testing.T) {
	code, ok := stripLiteralsAndComments(`SELECT 'it''s fine', 'back\'slash' FROM t`)
	require.True(t, ok)
	assert.Contains(t, code, "FROM t")
}

func TestStripLiteralsAndComments_FailsClosedOnUnterminated(t *testing.T) {
	for _, s := range []string{
		"SELECT 'unterminated",
		"SELECT /* unterminated",
		"SELECT `unterminated",
		"SELECT 1 -- unterminated",
	} {
		_, ok := stripLiteralsAndComments(s)
		assert.False(t, ok, s)
	}
}

func TestHasExtraStatements(t *testing.T) {
	assert.False(t, hasExtraStatements("SELECT 1"))
	assert.False(t, hasExtraStatements("SELECT 1;"))
	assert.False(t, hasExtraStatements("SELECT 1;  "))
	assert.True(t, hasExtraStatements("SELECT 1; SELECT 2"))
	assert.True(t, hasExtraStatements("SELECT 1; DROP TABLE orders"))
}

func TestCanonicalRelationPattern_FindsPlainTables(t *testing.T) {
	rewritten := "select `shop`.`secret`.`id` AS `id` from `shop`.`secret`"
	matches := canonicalRelationPattern.FindAllStringSubmatch(rewritten, -1)
	require.Len(t, matches, 1)
	assert.Equal(t, "shop", matches[0][1])
	assert.Equal(t, "secret", matches[0][2])
}

func TestCanonicalRelationPattern_FindsAJoinRegardlessOfTheAliasChosen(t *testing.T) {
	// The alias "public_t" here names a different real table; the pattern
	// must not care, since it never looks at the alias at all.
	rewritten := "select `shop`.`x`.`id` AS `id` from `shop`.`secret` `x` join `shop`.`public_t` `y` where `shop`.`y`.`id` = `shop`.`x`.`id`"
	matches := canonicalRelationPattern.FindAllStringSubmatch(rewritten, -1)
	require.Len(t, matches, 2)
	assert.Equal(t, [2]string{"shop", "secret"}, [2]string{matches[0][1], matches[0][2]})
	assert.Equal(t, [2]string{"shop", "public_t"}, [2]string{matches[1][1], matches[1][2]})
}

func TestCanonicalRelationPattern_SurvivesAPartitionClauseBetweenTableAndAlias(t *testing.T) {
	rewritten := "select `shop`.`public_t`.`id` AS `id` from `shop`.`secret2` PARTITION (`p0`) `public_t`"
	matches := canonicalRelationPattern.FindAllStringSubmatch(rewritten, -1)
	require.Len(t, matches, 1)
	assert.Equal(t, "secret2", matches[0][2])
}

func TestCanonicalRelationPattern_SurvivesAnIndexHintAfterTheAlias(t *testing.T) {
	rewritten := "select `shop`.`public_t`.`id` AS `id` from `shop`.`secret` `public_t` USE INDEX (`idx_secret_id`)"
	matches := canonicalRelationPattern.FindAllStringSubmatch(rewritten, -1)
	require.Len(t, matches, 1)
	assert.Equal(t, "secret", matches[0][2])
}

func TestCanonicalRelationPattern_IgnoresThreePartColumnReferences(t *testing.T) {
	// A column is always three backtick-quoted parts, db.table.column,
	// never the two the pattern requires, so it is never mistaken for a
	// table reference even though it shares the same db.table prefix.
	rewritten := "select `shop`.`secret`.`id` AS `id` from `shop`.`secret`"
	matches := canonicalRelationPattern.FindAllStringSubmatch(rewritten, -1)
	require.Len(t, matches, 1, "only the FROM clause's reference must match")
}

func TestCanonicalRelationPattern_IgnoresADerivedTablesOwnAlias(t *testing.T) {
	// A derived table that the optimiser keeps (rather than merging away)
	// is never a `db`.`table` pair; its alias, "public_t" here, is not
	// adjacent to one either, so it is never captured as if it named a
	// real table. Its own FROM clause, nested in the parentheses, is found
	// as its own separate match.
	rewritten := "select `public_t`.`customer_id` AS `customer_id` from " +
		"(select `shop`.`orders3`.`customer_id` AS `customer_id` from `shop`.`orders3` group by `shop`.`orders3`.`customer_id`) `public_t`"
	matches := canonicalRelationPattern.FindAllStringSubmatch(rewritten, -1)
	require.Len(t, matches, 1)
	assert.Equal(t, "orders3", matches[0][2])
}

func TestResolveRelations_ResolvesATableInTheQueryDatabase(t *testing.T) {
	objects := map[string]string{"orders": "BASE TABLE", "customers": "BASE TABLE"}
	relations := []relation{{database: "shop", table: "orders"}, {database: "shop", table: "customers"}}

	mrns, incomplete := resolveRelations(&Config{}, relations, "shop", objects)

	assert.False(t, incomplete)
	assert.ElementsMatch(t, []string{"mrn://asset/table/mariadb/shop.orders", "mrn://asset/table/mariadb/shop.customers"}, mrns)
}

func TestResolveRelations_ResolvesViewsAndSequencesToTheirOwnType(t *testing.T) {
	objects := map[string]string{"customer_totals": "VIEW", "order_seq": "SEQUENCE"}
	relations := []relation{{database: "shop", table: "customer_totals"}, {database: "shop", table: "order_seq"}}

	mrns, incomplete := resolveRelations(&Config{}, relations, "shop", objects)

	assert.False(t, incomplete)
	assert.ElementsMatch(t, []string{"mrn://asset/view/mariadb/shop.customer_totals", "mrn://asset/sequence/mariadb/shop.order_seq"}, mrns)
}

func TestResolveRelations_MarksIncompleteForADifferentDatabase(t *testing.T) {
	// This source's catalogue only covers the configured query database;
	// a table in a different one, even a real table, is not something it
	// can vouch for.
	objects := map[string]string{"orders": "BASE TABLE"}
	relations := []relation{{database: "otherdb", table: "orders"}}

	mrns, incomplete := resolveRelations(&Config{}, relations, "shop", objects)

	assert.True(t, incomplete)
	assert.Empty(t, mrns)
}

func TestResolveRelations_MarksIncompleteForAnUncataloguedName(t *testing.T) {
	objects := map[string]string{"orders": "BASE TABLE"}
	relations := []relation{{database: "shop", table: "ghost"}}

	mrns, incomplete := resolveRelations(&Config{}, relations, "shop", objects)

	assert.True(t, incomplete)
	assert.Empty(t, mrns)
}

func TestResolveRelations_MarksIncompleteForAnUnknownObjectType(t *testing.T) {
	objects := map[string]string{"tmp_session": "SYSTEM VIEW"}
	relations := []relation{{database: "shop", table: "tmp_session"}}

	mrns, incomplete := resolveRelations(&Config{}, relations, "shop", objects)

	assert.True(t, incomplete)
	assert.Empty(t, mrns)
}

func TestResolveRelations_DedupesRepeatedTables(t *testing.T) {
	objects := map[string]string{"orders": "BASE TABLE"}
	relations := []relation{{database: "shop", table: "orders"}, {database: "shop", table: "orders"}}

	mrns, incomplete := resolveRelations(&Config{}, relations, "shop", objects)

	assert.False(t, incomplete)
	assert.Equal(t, []string{"mrn://asset/table/mariadb/shop.orders"}, mrns)
}

func TestCallsKnownFunction(t *testing.T) {
	functions := map[string]bool{"get_total": true}

	assert.True(t, callsKnownFunction("SELECT get_total(id) FROM customers", functions))
	assert.True(t, callsKnownFunction("SELECT shop.get_total(id) FROM customers", functions))
	assert.True(t, callsKnownFunction("SELECT GET_TOTAL(id) FROM customers", functions))
	assert.False(t, callsKnownFunction("SELECT id FROM customers", functions))
	assert.False(t, callsKnownFunction("SELECT get_total_other(id) FROM customers", functions))
	assert.False(t, callsKnownFunction("SELECT 1", map[string]bool{}))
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
		t.Skip("this test does not run in CI, which has no MariaDB server for it; set MARMOT_TEST_MARIADB_DSN, such as root:root@tcp(127.0.0.1:3306)/shop, to run it")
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
		t.Skip("this test does not run in CI, which has no MariaDB server for it; set MARMOT_TEST_MARIADB_DSN to run it")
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
