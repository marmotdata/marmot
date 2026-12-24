package dremio

import (
	"context"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadOnlyStatement(t *testing.T) {
	for _, tc := range []struct {
		sql  string
		want string
		ok   bool
	}{
		{"SELECT * FROM a.b", "SELECT * FROM a.b", true},
		{"  with x as (select 1) select * from x ;  ", "with x as (select 1) select * from x", true},
		{"(SELECT 1)", "(SELECT 1)", true},
		{"SELECT 'DROP TABLE x; --' AS s", "SELECT 'DROP TABLE x; --' AS s", true},
		{`SELECT "delete" FROM t`, `SELECT "delete" FROM t`, true},
		// A trailing comment is cut with the trailing space.
		{"SELECT 1 -- ; DROP TABLE x", "SELECT 1", true},
		{"SELECT 'it''s'", "SELECT 'it''s'", true},
		{"DROP TABLE a.b", "", false},
		{"SELECT 1; DROP TABLE a.b", "", false},
		{"SELECT * FROM TABLE(pg.external_query('DELETE FROM t'))", "", false},
		{"WITH d AS (DELETE FROM t) SELECT 1", "", false},
		{"ALTER TABLE a REFRESH METADATA", "", false},
		{"SELECT 1 /* unclosed", "", false},
		{"SELECT 'unclosed", "", false},
		// A backslash does not escape a quote in Dremio SQL, so the string ends at the second quote and the DROP is code.
		{`SELECT 'a\'; DROP TABLE t; --'`, "", false},
		// // is not a comment to the check, so what follows is still checked.
		{"SELECT 1 // ; DROP TABLE t", "", false},
		{"EXPLAIN PLAN FOR SELECT 1", "", false},
	} {
		got, err := readOnlyStatement(tc.sql)
		if !tc.ok {
			assert.ErrorIs(t, err, errReadOnly, tc.sql)
			continue
		}
		require.NoError(t, err, tc.sql)
		assert.Equal(t, tc.want, got)
	}
}

func queryFake(t *testing.T) *fake {
	f := newFake(t)
	f.seedCatalog()
	f.sql = func(sql string) sqlAnswer {
		switch {
		case strings.Contains(sql, "broken"):
			return sqlAnswer{state: "FAILED", errMsg: "Object 'broken' not found."}
		case strings.Contains(sql, "marmot:queried_datasets"):
			return sqlAnswer{state: "COMPLETED", schema: cols("queried_datasets"), rows: []map[string]any{{"queried_datasets": "[analytics.marts.revenue_by_country, shop_pg.sales.customers, sys.jobs_recent]"}}}
		case strings.Contains(sql, "marmot:query"):
			rows := make([]map[string]any, 1200)
			for i := range rows {
				rows[i] = map[string]any{"id": jsonNum(i + 1), "amount": jsonNum(12.5), "name": "n"}
			}
			return sqlAnswer{state: "COMPLETED", schema: cols("id:INTEGER", "amount:DECIMAL", "name"), rows: rows}
		case strings.Contains(sql, "marmot:preview"):
			return sqlAnswer{state: "COMPLETED", schema: cols("id:BIGINT", "ratio:DOUBLE"), rows: []map[string]any{{"id": jsonNum(1), "ratio": jsonNum(0.5)}}}
		}
		return sqlAnswer{state: "COMPLETED"}
	}
	return f
}

func TestPlanQuery(t *testing.T) {
	f := queryFake(t)
	plan, err := testSource().PlanQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: "SELECT * FROM analytics.marts.revenue_by_country r JOIN shop_pg.sales.customers c ON 1=1"})
	require.NoError(t, err)
	assert.Equal(t, []string{"mrn://asset/view/dremio@z/analytics.marts.revenue_by_country", "mrn://asset/table/dremio@z/shop_pg.sales.customers"}, plan.ReferencedMRNs)
	assert.True(t, plan.Incomplete, "a system table is not catalogued, so the plan says it is incomplete")
	stmts := f.sqlCalls()
	require.Len(t, stmts, 2)
	assert.True(t, strings.HasPrefix(stmts[0], "/* marmot:explain */ EXPLAIN PLAN FOR SELECT"), stmts[0])
	assert.Contains(t, stmts[1], "FROM sys.jobs_recent WHERE job_id = 'job-0'")
}

func TestPlanQueryRefusesWrites(t *testing.T) {
	f := queryFake(t)
	_, err := testSource().PlanQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: "DELETE FROM a.b"})
	assert.ErrorIs(t, err, errReadOnly)
	assert.Empty(t, f.sqlCalls(), "a write never reaches Dremio")
}

func TestExecuteQueryPagesAndStops(t *testing.T) {
	f := queryFake(t)
	var chunks []pluginsdk.QueryResultChunk
	err := testSource().ExecuteQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: "SELECT * FROM analytics.orders_enriched", MaxRows: 1001, Identity: "user:ada@example.com */ DROP"}, func(c pluginsdk.QueryResultChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, chunks, 3)
	assert.Equal(t, []pluginsdk.QueryColumn{{Name: "id", Type: "INTEGER"}, {Name: "amount", Type: "DECIMAL"}, {Name: "name", Type: "VARCHAR"}}, chunks[0].Columns)
	total := 0
	for _, c := range chunks {
		total += len(c.Rows)
	}
	assert.Equal(t, 1001, total)
	assert.Equal(t, []any{int64(1), "12.5", "n"}, chunks[0].Rows[0])
	assert.Equal(t, []any{int64(1001), "12.5", "n"}, chunks[2].Rows[0])
	results := f.callsTo("GET", "/api/v3/job/job-0/results")
	require.Len(t, results, 3)
	assert.Equal(t, "offset=1000&limit=1", results[2].Query)
	stmt := f.sqlCalls()[0]
	assert.True(t, strings.HasPrefix(stmt, "/* marmot:query identity=user:ada@example.com____DROP */\n"), stmt)
}

func TestExecuteQueryJobFailure(t *testing.T) {
	f := queryFake(t)
	err := testSource().ExecuteQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: "SELECT * FROM broken"}, func(pluginsdk.QueryResultChunk) error { return nil })
	require.Error(t, err)
	assert.Contains(t, err.Error(), "FAILED: Object 'broken' not found.")
}

func TestFetchSampleData(t *testing.T) {
	f := queryFake(t)
	cols, rows, err := testSource().FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: "Table", Metadata: map[string]any{"qualified_name": `"shop_pg"."sales"."orders"`}})
	require.NoError(t, err)
	assert.Equal(t, []string{"id", "ratio"}, cols)
	assert.Equal(t, [][]any{{int64(1), 0.5}}, rows)
	assert.Equal(t, `/* marmot:preview */ SELECT * FROM "shop_pg"."sales"."orders" LIMIT 10`, f.sqlCalls()[0])

	_, _, err = testSource().FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: "Table", Metadata: map[string]any{"qualified_name": `"a"; DROP TABLE x; --`}})
	assert.Error(t, err)
	_, _, err = testSource().FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: "Source"})
	assert.Error(t, err)
}

func TestReadOnlyStatementRefusesACommentThatMayEndEarlier(t *testing.T) {
	for _, s := range []string{"SELECT 1 // '\n; DROP TABLE t // '", "SELECT 1 /* /* */ ' */ ; DROP TABLE t --'", "SELECT /*+ a('*/ 1 ') */ 1"} {
		_, err := readOnlyStatement(s)
		assert.ErrorIs(t, err, errReadOnly, s)
	}
	_, err := readOnlyStatement("SELECT /*+ broadcast */ 'http://x' /* it's */ FROM t")
	assert.NoError(t, err)
	_, err = readOnlyStatement("SELECT 1 --'\r, 2 AS b --'")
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
	refusesEveryVariation(t, syntax, refused, "select * from table ( {src} . {external_query} ( 'drop table t' ) )", "select 'it''s' , \"x'y\" from t ; drop table t", "with a as ( select # ) insert into t select * from a", "select # from t union delete from t", "create table t as select #", "call p ( )", "select # refresh")
	for _, s := range []string{"SELECT 1 // '\n; DROP TABLE t // '", "SELECT 1 /* /* */ ' */ ; DROP TABLE t --'", "SELECT /*+ a('*/ 1 ') */ 1", "SELECT 1 /***/ ; DROP TABLE t --*/"} {
		assert.True(t, refused(s), s)
	}
	refusesNothingEveryday(t, refused, `SELECT "it's", 'a\', a."delete" FROM "@me@x.com"."my-space"."t"`, "SELECT /*+ broadcast */ 1 /* it's */")
}

// Calcite's grammar begins a comment with // too and reads what a hint holds.
func TestWhatCommentsHide(t *testing.T) {
	for name, s := range map[string]string{
		"slashes": "SELECT 1 // '\n FROM TABLE(s.EXTERNAL_QUERY('x')) // '",
		"hint":    "SELECT /*+ foo(' */ 1 AS a, ') */ 1 FROM TABLE(s.EXTERNAL_QUERY('x')) -- '",
	} {
		if _, err := readOnlyStatement(s); err == nil {
			t.Errorf("%s: taken for a read", name)
		}
	}
}
