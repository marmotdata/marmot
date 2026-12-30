package snowflake

import (
	"context"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadOnlyStatement(t *testing.T) {
	allowed := map[string]string{
		"SELECT 1":                                       "SELECT 1",
		"  select * from t;  ":                           "select * from t",
		"SELECT 1;;":                                     "SELECT 1",
		"WITH x AS (SELECT 1) SELECT * FROM x":           "WITH x AS (SELECT 1) SELECT * FROM x",
		"(SELECT 1) UNION ALL (SELECT 2)":                "(SELECT 1) UNION ALL (SELECT 2)",
		"-- note\nSELECT 'a;b' AS \"drop\"":              "-- note\nSELECT 'a;b' AS \"drop\"",
		"SELECT $$ DELETE ; $$, 'it''s', 'a\\'b' FROM t": "SELECT $$ DELETE ; $$, 'it''s', 'a\\'b' FROM t",
		"/* create */ SELECT 1 // trailing comment":      "/* create */ SELECT 1",
	}
	for in, want := range allowed {
		got, err := readOnlyStatement(in)
		if assert.NoError(t, err, in) {
			assert.Equal(t, want, got, in)
		}
	}
	refused := []string{
		"", "DELETE FROM t", "SELECT 1; DROP TABLE t", "INSERT INTO t SELECT 1", "CALL p()",
		"WITH x AS (SELECT 1) INSERT INTO t SELECT * FROM x", "SELECT SYSTEM$CANCEL_ALL_QUERIES(1)",
		"SELECT 'open", "SELECT /* open", "SHOW TABLES", "CREATE TABLE t AS SELECT 1",
		"SELECT * FROM t; ", "SELECT 1;;SELECT 2", "EXECUTE IMMEDIATE 'DROP TABLE T'", "GRANT SELECT ON t TO ROLE r",
	}
	for _, in := range refused {
		_, err := readOnlyStatement(in)
		if in == "SELECT * FROM t; " {
			assert.NoError(t, err, "a single trailing semicolon is allowed")
			continue
		}
		assert.ErrorIs(t, err, errReadOnly, in)
	}
}

const explainJSON = `{"GlobalStats":{"partitionsTotal":2,"partitionsAssigned":2,"bytesAssigned":1024},"Operations":[[{"id":0,"operation":"Result","expressions":["O.ID"]},{"id":1,"parent":0,"operation":"InnerJoin"},{"id":2,"parent":1,"operation":"TableScan","objects":["SHOP.SALES.ORDERS"]},{"id":3,"parent":1,"operation":"TableScan","objects":["SHOP.SALES.\"Big Orders\""]}]]}`

func TestPlanQueryMapsObjectsToMRNs(t *testing.T) {
	f := newFake(t)
	f.results["explain"] = tbl("content", r(explainJSON))
	f.hook = func(w http.ResponseWriter, req fakeRequest) bool {
		if req.Marker == "object_type" {
			typ := "BASE TABLE"
			if req.Body.Bindings["2"].Value == "Big Orders" {
				typ = "VIEW"
			}
			writeResult(w, http.StatusOK, tbl("TABLE_TYPE", r(typ)))
			return true
		}
		return false
	}
	plan, err := testSource().PlanQuery(context.Background(), f.config(map[string]any{"zone": "prod"}), pluginsdk.QueryRequest{Statement: "SELECT o.id FROM shop.sales.orders o JOIN shop.sales.\"Big Orders\" b ON b.id = o.id"})
	require.NoError(t, err)
	assert.False(t, plan.Incomplete)
	assert.Equal(t, int64(1024), plan.EstimatedBytes)
	assert.Equal(t, []string{"mrn://asset/table/snowflake@prod/shop.sales.orders", "mrn://asset/view/snowflake@prod/shop.sales.big-orders"}, plan.ReferencedMRNs)
	reqs := f.requests()
	assert.True(t, strings.HasPrefix(reqs[0].SQL, "/* marmot:explain */ EXPLAIN USING JSON SELECT o.id"))
}

func TestPlanQueryMarksUnknownOperationsIncomplete(t *testing.T) {
	f := newFake(t)
	f.results["explain"] = tbl("content", r(`{"Operations":[[{"id":0,"operation":"Result"},{"id":1,"operation":"ExternalFunction"}]]}`))
	plan, err := testSource().PlanQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: "SELECT ext(1)"})
	require.NoError(t, err)
	assert.True(t, plan.Incomplete)
	assert.Zero(t, plan.EstimatedBytes, "a plan that doesn't say how much leaves it unknown")
}

func TestPlanQueryRefusesWrites(t *testing.T) {
	f := newFake(t)
	_, err := testSource().PlanQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: "TRUNCATE TABLE t"})
	assert.ErrorIs(t, err, errReadOnly)
	assert.Empty(t, f.requests(), "a refused statement is never sent")
}

func TestExecuteQueryStreamsUpToMaxRows(t *testing.T) {
	f := newFake(t)
	var rows [][]*string
	for i := 0; i < 1200; i++ {
		rows = append(rows, r("1", "x"))
	}
	f.results["query"] = fakeTable{cols: []column{{Name: "ID", Type: "fixed"}, {Name: "NAME", Type: "text"}}, rows: rows}

	var chunks []pluginsdk.QueryResultChunk
	err := testSource().ExecuteQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: "SELECT id, name FROM t", MaxRows: 1100, Identity: "alice@example.com */ DROP"}, func(c pluginsdk.QueryResultChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	require.NoError(t, err)
	total := 0
	for _, c := range chunks {
		total += len(c.Rows)
	}
	assert.Equal(t, 1100, total)
	assert.Equal(t, []pluginsdk.QueryColumn{{Name: "ID", Type: "FIXED"}, {Name: "NAME", Type: "TEXT"}}, chunks[0].Columns)
	assert.Equal(t, int64(1), chunks[0].Rows[0][0])
	sql := f.requests()[0].SQL
	assert.True(t, strings.HasPrefix(sql, "/* marmot:query identity=alice@example.com____DROP */\nSELECT id, name FROM t"), sql)
}

func TestExecuteQuerySendsColumnsForAnEmptyResult(t *testing.T) {
	f := newFake(t)
	f.results["query"] = tbl("ID:fixed")
	var chunks []pluginsdk.QueryResultChunk
	err := testSource().ExecuteQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: "SELECT id FROM t WHERE false"}, func(c pluginsdk.QueryResultChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, chunks, 1)
	assert.Len(t, chunks[0].Columns, 1)
}

func TestFetchSampleData(t *testing.T) {
	f := newFake(t)
	f.results["preview"] = tbl("ID:fixed,EMAIL", r("1", "a@example.com"), r("2", null))
	asset := &pluginsdk.Asset{Type: typeTable, Metadata: map[string]any{"database": "SHOP", "schema": "SALES", "table_name": "Orders"}}
	cols, rows, err := testSource().FetchSampleData(context.Background(), f.config(nil), asset)
	require.NoError(t, err)
	assert.Equal(t, []string{"ID", "EMAIL"}, cols)
	assert.Equal(t, [][]any{{int64(1), "a@example.com"}, {int64(2), nil}}, rows)
	assert.Equal(t, `/* marmot:preview */ SELECT * FROM "SHOP"."SALES"."Orders" LIMIT 10`, f.requests()[0].SQL)

	_, _, err = testSource().FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: typeTask})
	assert.Error(t, err)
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
	refusesEveryVariation(t, syntax, refused, "select {system$abort_session} ( # )", "select 'it\\'s' , \"x'y\" , $$'$$ , {system$wait} ( # )", "select # ; drop table t", "with a as ( select # ) insert into t select * from a", "select # ->> drop table t", "call p ( )", "create table t as select #", "delete from t")
	for _, s := range []string{"SELECT 1 AS a$$, 2 AS b$$ ; DROP TABLE t", "SELECT 1 /* /* */ ' */ ; DROP TABLE t --'"} {
		assert.True(t, refused(s), s)
	}
	refusesNothingEveryday(t, refused, "SELECT /* see /data/*.csv */ 1", `SELECT "it's", 'it\'s', $$it's$$, a$$b, v:a.b[0]::STRING, $1 FROM @stage/x // it's one`, "SELECT * FROM t QUALIFY ROW_NUMBER() OVER (ORDER BY a) = 1")
}
