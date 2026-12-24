package spanner

import (
	"context"
	"errors"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadOnlyStatement(t *testing.T) {
	ok := map[string]string{
		"SELECT * FROM Orders":                          "SELECT * FROM Orders",
		"  select 1;  ":                                 "select 1",
		"WITH t AS (SELECT 1) SELECT * FROM t":          "WITH t AS (SELECT 1) SELECT * FROM t",
		"@{USE_ADDITIONAL_PARALLELISM=TRUE} SELECT 1":   "@{USE_ADDITIONAL_PARALLELISM=TRUE} SELECT 1",
		"(SELECT 1)":                                    "(SELECT 1)",
		"SELECT 'DELETE FROM x; DROP TABLE y' AS s":     "SELECT 'DELETE FROM x; DROP TABLE y' AS s",
		"SELECT `Update` FROM t -- DELETE everything\n": "SELECT `Update` FROM t",
		`SELECT """multi; INSERT""" AS s`:               `SELECT """multi; INSERT""" AS s`,
		"SELECT $$ DROP $$ AS s":                        "SELECT $$ DROP $$ AS s",
		`SELECT "Delete" FROM accounts /* ALTER */`:     `SELECT "Delete" FROM accounts`,
	}
	for in, want := range ok {
		got, err := readOnlyStatement(in)
		require.NoError(t, err, in)
		assert.Equal(t, want, got)
	}
	for _, in := range []string{
		"DELETE FROM Orders WHERE true",
		"INSERT INTO Orders (CustomerId) VALUES (1)",
		"UPDATE Orders SET Total = 0 WHERE true",
		"SELECT 1; DELETE FROM Orders WHERE true",
		"WITH x AS (SELECT 1) DELETE FROM Orders WHERE true",
		"CREATE TABLE t (a INT64) PRIMARY KEY (a)",
		"ALTER DATABASE shop SET OPTIONS (version_retention_period = '7d')",
		"GRAPH FinGraph MATCH (n) RETURN n",
		"SELECT 'unterminated",
		"SELECT 1 /* open",
		"CALL cancel_query('1')",
	} {
		_, err := readOnlyStatement(in)
		assert.True(t, errors.Is(err, errReadOnly), "%q should be refused, got %v", in, err)
	}
}

func TestPlanQueryMapsScans(t *testing.T) {
	f := newFake()
	plan, err := f.source().PlanQuery(context.Background(), baseConfig(), pluginsdk.QueryRequest{Statement: "SELECT * FROM Customers c JOIN Orders o USING (CustomerId)"})
	require.NoError(t, err)
	assert.False(t, plan.Incomplete)
	// The index scan is reported as the table it indexes.
	assert.Equal(t, []string{"mrn://asset/table/spanner/acme.orders.shop.customers", "mrn://asset/table/spanner/acme.orders.shop.orders"}, plan.ReferencedMRNs)
}

func TestPlanQueryIncomplete(t *testing.T) {
	for name, nodes := range map[string][]planNode{
		"no plan":      nil,
		"unknown scan": {{DisplayName: "Scan", Metadata: map[string]string{"scan_type": "SomethingNew", "scan_target": "x"}}},
		"unknown index": {
			{DisplayName: "Scan", Metadata: map[string]string{"scan_type": "IndexScan", "scan_target": "Nope"}},
		},
		"unknown table": {
			{DisplayName: "Scan", Metadata: map[string]string{"scan_type": "TableScan", "scan_target": "Ghost"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			f.dbs["orders"]["shop"].plan = nodes
			plan, err := f.source().PlanQuery(context.Background(), baseConfig(), pluginsdk.QueryRequest{Statement: "SELECT 1"})
			require.NoError(t, err)
			assert.True(t, plan.Incomplete)
			assert.Empty(t, plan.ReferencedMRNs)
		})
	}
}

func TestPlanQueryRefusesWrites(t *testing.T) {
	f := newFake()
	_, err := f.source().PlanQuery(context.Background(), baseConfig(), pluginsdk.QueryRequest{Statement: "DELETE FROM Orders WHERE true"})
	assert.ErrorIs(t, err, errReadOnly)
	assert.Empty(t, f.queries)
}

func TestExecuteQueryStopsAtMaxRows(t *testing.T) {
	f := newFake()
	db := f.dbs["orders"]["shop"]
	db.columns = []resultColumn{{Name: "n", Type: "INT64"}}
	for i := 0; i < 1200; i++ {
		db.rows = append(db.rows, []any{int64(i)})
	}
	var chunks []pluginsdk.QueryResultChunk
	err := f.source().ExecuteQuery(context.Background(), baseConfig(), pluginsdk.QueryRequest{Statement: "SELECT n FROM t", MaxRows: 1001, Identity: "ada@example.com */ DROP"}, func(c pluginsdk.QueryResultChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	require.NoError(t, err)
	total := 0
	for _, c := range chunks {
		total += len(c.Rows)
	}
	assert.Equal(t, 1001, total)
	assert.Equal(t, []pluginsdk.QueryColumn{{Name: "n", Type: "INT64"}}, chunks[0].Columns)
	assert.Len(t, chunks, 3)
	// The caller is named in a comment it cannot close.
	assert.Equal(t, "/* marmot:query identity=ada@example.com____DROP */\nSELECT n FROM t", f.queries[0])
}

func TestExecuteQuerySendsColumnsForNoRows(t *testing.T) {
	f := newFake()
	f.dbs["orders"]["shop"].columns = []resultColumn{{Name: "a", Type: "STRING"}}
	var chunks []pluginsdk.QueryResultChunk
	err := f.source().ExecuteQuery(context.Background(), baseConfig(), pluginsdk.QueryRequest{Statement: "SELECT a FROM t WHERE false"}, func(c pluginsdk.QueryResultChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, chunks, 1)
	assert.Equal(t, "a", chunks[0].Columns[0].Name)
}

func TestFetchSampleDataQuotesForDialect(t *testing.T) {
	f := newFake()
	f.dbs["orders"]["ledger"].columns = []resultColumn{{Name: "entry_id"}}
	f.dbs["orders"]["ledger"].rows = [][]any{{int64(1)}}
	cols, rows, err := f.source().FetchSampleData(context.Background(), baseConfig(), &pluginsdk.Asset{Type: typeTable, Metadata: map[string]any{
		"instance_id": "orders", "database_id": "ledger", "schema": "billing", "table_name": "entries", "dialect": dialectPostgreSQL,
	}})
	require.NoError(t, err)
	assert.Equal(t, []string{"entry_id"}, cols)
	assert.Equal(t, [][]any{{int64(1)}}, rows)
	assert.Equal(t, `/* marmot:preview */ SELECT * FROM "billing"."entries" LIMIT 10`, f.queries[0])

	_, _, err = f.source().FetchSampleData(context.Background(), baseConfig(), &pluginsdk.Asset{Type: typeView, Metadata: map[string]any{
		"instance_id": "orders", "database_id": "shop", "table_name": "Big`Orders", "dialect": dialectGoogleSQL,
	}})
	require.NoError(t, err)
	assert.Equal(t, "/* marmot:preview */ SELECT * FROM `Big\\`Orders` LIMIT 10", f.queries[1])

	_, _, err = f.source().FetchSampleData(context.Background(), pluginsdk.RawConfig{"project_id": "acme", "databases": []any{"shop"}}, &pluginsdk.Asset{Type: typeTable, Metadata: map[string]any{
		"instance_id": "orders", "database_id": "ledger", "table_name": "accounts",
	}})
	assert.ErrorContains(t, err, "outside")
}

func TestReadOnlyStatementRefusesACommentThatMayEndEarlier(t *testing.T) {
	_, err := readOnlyStatement("SELECT 1 --'\r, 2 AS b --'")
	assert.ErrorIs(t, err, errReadOnly)
	_, err = readOnlyStatement("SELECT 1 -- it's\r\nFROM t")
	assert.NoError(t, err)
	_, err = readOnlyStatement("SELECT 1 -- it's\r\n; DROP TABLE t")
	assert.ErrorIs(t, err, errReadOnly)
}

func TestReadOnlyStatementHoweverItIsWritten(t *testing.T) {
	refused := func(statement string) bool {
		_, err := readOnlyStatement(statement)
		return err != nil
	}
	refusesEveryVariation(t, googleSyntax, refused, "select 'it\\'s' , \"x'y\" , '''a'b''' ; drop table t", "with a as ( select # ) insert into t select * from a", "@ { a = # } delete from t where a = #", "select # from t union update t set a = #", "call p ( )")
	refusesEveryVariation(t, postgresSyntax, refused, "select 'a\\' , e'it\\'s' , \"x'y\" , $a$'$a$ ; drop table t", "with a as ( select # ) insert into t select * from a", "select # from t union delete from t", "create table t ( a int )")
	refusesNothingEveryday(t, refused, `SELECT 'C:\'`, "SELECT 1 # it's one", `SELECT 'it\'s', "it's", '''it's'''`, "SELECT $$it's$$, a->>'b' FROM \"it's\"", "@{USE_ADDITIONAL_PARALLELISM=TRUE} SELECT * FROM t@{FORCE_INDEX=idx}", "SELECT `a'b` FROM t")
}
