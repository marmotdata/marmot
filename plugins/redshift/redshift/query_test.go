package redshift

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckReadOnly(t *testing.T) {
	ok := []string{
		"SELECT 1",
		"select * from public.orders where note = 'insert; drop table x'",
		"WITH t AS (SELECT 1 AS n) SELECT n FROM t;",
		"SELECT \"update\" FROM t -- delete everything\n",
		"/* into */ SELECT 1; -- trailing comment",
		"SELECT CASE WHEN a > 1 THEN 'x' END FROM t",
		"SELECT 'it''s' FROM t",
		"SELECT 1;;",
	}
	for _, s := range ok {
		assert.NoError(t, checkReadOnly(s), s)
	}
	refused := []string{
		"",
		"INSERT INTO t VALUES (1)",
		"SELECT * INTO new_table FROM t",
		"SELECT 1; DROP TABLE t",
		"SELECT 1;;SELECT 2",
		"UNLOAD ('select 1') TO 's3://bucket/x'",
		"WITH t AS (DELETE FROM x RETURNING *) SELECT * FROM t",
		"CALL do_things()",
		"SELECT 'unterminated",
		"SELECT $$x$$",
		"/* unterminated SELECT 1",
		"COPY t FROM 's3://bucket/x'",
		"VACUUM t",
	}
	for _, s := range refused {
		assert.ErrorIs(t, checkReadOnly(s), errReadOnly, s)
	}
}

func TestPlanQueryRefusesWrites(t *testing.T) {
	s := newFake().source()
	plan, err := s.PlanQuery(context.Background(), clusterConfig(nil), pluginsdk.QueryRequest{Statement: "SELECT 1"})
	require.NoError(t, err)
	assert.Nil(t, plan, "the Data API cannot plan a statement, so Marmot falls back to the whole source")
	_, err = s.PlanQuery(context.Background(), clusterConfig(nil), pluginsdk.QueryRequest{Statement: "DELETE FROM t"})
	assert.ErrorIs(t, err, errReadOnly)
}

func TestExecuteQuery(t *testing.T) {
	f := newFake()
	f.pageSize = 2
	f.set("reporting", "query", []string{"order_id", "amount"}, []any{1, 10.5}, []any{2, nil}, []any{3, 7.25})
	s := f.source()
	var chunks []pluginsdk.QueryResultChunk
	err := s.ExecuteQuery(context.Background(), clusterConfig(map[string]any{"query_database": "reporting"}), pluginsdk.QueryRequest{Statement: "SELECT order_id, amount FROM orders", MaxRows: 2},
		func(c pluginsdk.QueryResultChunk) error { chunks = append(chunks, c); return nil })
	require.NoError(t, err)
	require.Len(t, chunks, 1)
	assert.Equal(t, []pluginsdk.QueryColumn{{Name: "order_id", Type: "varchar"}, {Name: "amount", Type: "varchar"}}, chunks[0].Columns)
	assert.Equal(t, [][]any{{int64(1), 10.5}, {int64(2), nil}}, chunks[0].Rows)
	assert.Equal(t, "reporting", aws.ToString(f.ran[0].Database))

	err = s.ExecuteQuery(context.Background(), clusterConfig(nil), pluginsdk.QueryRequest{Statement: "TRUNCATE orders"}, func(pluginsdk.QueryResultChunk) error { return nil })
	assert.ErrorIs(t, err, errReadOnly)
	assert.Len(t, f.ran, 1, "a refused statement never reaches Redshift")
}

func TestExecuteQueryEmptyResultSendsSchema(t *testing.T) {
	f := newFake()
	f.set("dev", "query", []string{"n"})
	var chunks []pluginsdk.QueryResultChunk
	err := f.source().ExecuteQuery(context.Background(), clusterConfig(nil), pluginsdk.QueryRequest{Statement: "SELECT n FROM t WHERE false"},
		func(c pluginsdk.QueryResultChunk) error { chunks = append(chunks, c); return nil })
	require.NoError(t, err)
	require.Len(t, chunks, 1)
	assert.Equal(t, []pluginsdk.QueryColumn{{Name: "n", Type: "varchar"}}, chunks[0].Columns)
}

func TestFetchSampleData(t *testing.T) {
	f := newFake()
	f.set("*", "preview", []string{"order_id"}, []any{1}, []any{2})
	s := f.source()
	local := &pluginsdk.Asset{Metadata: map[string]any{"database": "analytics", "schema": "public", "table_name": "orders", "database_type": "local"}}
	cols, rows, err := s.FetchSampleData(context.Background(), clusterConfig(nil), local)
	require.NoError(t, err)
	assert.Equal(t, []string{"order_id"}, cols)
	assert.Equal(t, [][]any{{int64(1)}, {int64(2)}}, rows)
	assert.Equal(t, "analytics", aws.ToString(f.ran[0].Database))
	assert.Equal(t, `/* marmot:preview */ SELECT * FROM "public"."orders" LIMIT 20`, aws.ToString(f.ran[0].Sql))

	shared := &pluginsdk.Asset{Metadata: map[string]any{"database": "sales_share", "schema": "public", "table_name": `odd"name`, "database_type": "shared"}}
	_, _, err = s.FetchSampleData(context.Background(), clusterConfig(nil), shared)
	require.NoError(t, err)
	assert.Equal(t, "dev", aws.ToString(f.ran[1].Database), "a datashare table is read from the plugin's own database")
	assert.Equal(t, `/* marmot:preview */ SELECT * FROM "sales_share"."public"."odd""name" LIMIT 20`, aws.ToString(f.ran[1].Sql))

	_, _, err = s.FetchSampleData(context.Background(), clusterConfig(nil), &pluginsdk.Asset{Metadata: map[string]any{"database": "analytics"}})
	assert.Error(t, err)
}

func TestStatementFailureIsAnError(t *testing.T) {
	f := newFake()
	f.setResult("dev", "query", fakeResult{fail: `relation "orders" does not exist`})
	err := f.source().ExecuteQuery(context.Background(), clusterConfig(nil), pluginsdk.QueryRequest{Statement: "SELECT * FROM orders"}, func(pluginsdk.QueryResultChunk) error { return nil })
	require.ErrorIs(t, err, errStatement)
	assert.Contains(t, err.Error(), "does not exist")
}

func TestCheckReadOnlyReadsCommentsAsTheServerDoes(t *testing.T) {
	assert.Error(t, checkReadOnly("SELECT * /* /* */ ' */ INTO copy FROM t WHERE a = '1'"))
	assert.Error(t, checkReadOnly("SELECT * --'\rINTO copy FROM t WHERE a = '1'\n"))
	assert.NoError(t, checkReadOnly("SELECT * -- into\r\nFROM t /* it's */"))
}

func TestCheckReadOnlyHoweverItIsWritten(t *testing.T) {
	refused := func(statement string) bool { return checkReadOnly(statement) != nil }
	refusesEveryVariation(t, syntax, refused,
		"select id , # into copy1 from orders", "select # as a , 'it''s' into x", `select 'a\'b' , "x'y" into x from t`, "insert into t values ( # )", "with a as ( select # ) delete from t", "select # ; drop table t",
		"unload ( 'select 1' ) to 's3'", "with a as ( insert into t values ( # ) ) select * from a", "select * from t where a = # union select # into b", "truncate t", "call p ( )", "copy t from 's3'")
	refusesNothingEveryday(t, refused, `SELECT 'it\'s' FROM "into"`, "SELECT 1e5 FROM t")
}

// PostgreSQL, which Redshift comes from, nests comments and ends a line comment at a carriage return.
func TestWritesBehindComments(t *testing.T) {
	for name, s := range map[string]string{
		"nested": "SELECT 1 AS a /* /* */, ' */ INTO made FROM t -- '",
		"star":   "SELECT 1 AS a /* /*/, ' */ */ INTO made FROM t -- '",
		"return": "SELECT 1 AS a -- x\r INTO made FROM t",
	} {
		if checkReadOnly(s) == nil {
			t.Errorf("%s: taken for a read", name)
		}
	}
}
