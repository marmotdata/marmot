package databricks

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const statementID = "01ef-0a1b-2c3d-4e5f-6a7b8c9d0e1f"

func TestIsReadStatement(t *testing.T) {
	for statement, want := range map[string]bool{
		"SELECT * FROM shop.sales.orders":                    true,
		"  with x as (select 1) select * from x":             true,
		"-- the orders\nSELECT 1":                            true,
		"/* c */ VALUES (1)":                                 true,
		"TABLE shop.sales.orders":                            true,
		"SELECT ';DROP TABLE x' AS s;":                       true,
		"SELECT `update` FROM t WHERE s = 'delete'":          true,
		"SELECT updated_at FROM t":                           true,
		"SELECT 1; DROP TABLE shop.sales.orders":             false,
		"DROP TABLE shop.sales.orders":                       false,
		"INSERT INTO shop.sales.orders VALUES (1)":           false,
		"CREATE TABLE x AS SELECT 1":                         false,
		"OPTIMIZE shop.sales.orders":                         false,
		"WITH x AS (SELECT 1) INSERT INTO y SELECT * FROM x": false,
		"":                         false,
		"SELECT 1 /* unterminated": false,
		"MERGE INTO t USING s ON t.id = s.id WHEN MATCHED THEN DELETE": false,
	} {
		assert.Equal(t, want, isReadStatement(statement), statement)
	}
}

func TestPlanQueryRefusesWritesWithoutCallingTheWorkspace(t *testing.T) {
	f := newFake(t)
	s := f.source()
	_, err := s.PlanQuery(context.Background(), f.config(map[string]any{"warehouse_id": fixtureWarehouse}), pluginsdk.QueryRequest{Statement: "DELETE FROM shop.sales.orders"})
	require.ErrorIs(t, err, errReadOnly)
	plan, err := s.PlanQuery(context.Background(), f.config(map[string]any{"warehouse_id": fixtureWarehouse}), pluginsdk.QueryRequest{Statement: "SELECT 1"})
	require.NoError(t, err)
	assert.Nil(t, plan, "no plan: Marmot checks access to the whole source")
	assert.Empty(t, f.requests)
}

// A statement that outlives the first wait is polled to completion and its later chunks are read.
func TestExecuteQueryPollsAndReadsChunks(t *testing.T) {
	f := newFake(t)
	f.override(route{Name: "submit", Method: http.MethodPost, Path: "/api/2.0/sql/statements", Response: json.RawMessage(`{"statement_id":"` + statementID + `","status":{"state":"RUNNING"}}`)})
	f.override(route{Name: "poll", Method: http.MethodGet, Path: "/api/2.0/sql/statements/" + statementID, Response: json.RawMessage(`{"statement_id":"` + statementID + `","status":{"state":"SUCCEEDED"},
		"manifest":{"format":"JSON_ARRAY","schema":{"column_count":2,"columns":[{"name":"id","type_text":"BIGINT","type_name":"LONG","position":0},{"name":"email","type_text":"STRING","type_name":"STRING","position":1}]},"total_chunk_count":2,"total_row_count":3},
		"result":{"chunk_index":0,"row_offset":0,"row_count":2,"data_array":[["1","ada@example.com"],["2",null]],"next_chunk_index":1,"next_chunk_internal_link":"/api/2.0/sql/statements/` + statementID + `/result/chunks/1"}}`)})
	f.override(route{Name: "chunk 1", Method: http.MethodGet, Path: "/api/2.0/sql/statements/" + statementID + "/result/chunks/1", Response: json.RawMessage(`{"chunk_index":1,"row_offset":2,"row_count":1,"data_array":[["3","grace@example.com"]]}`)})

	var chunks []pluginsdk.QueryResultChunk
	err := f.source().ExecuteQuery(context.Background(), f.config(map[string]any{"warehouse_id": fixtureWarehouse}), pluginsdk.QueryRequest{Statement: "SELECT id, email FROM shop.sales.customers ; -- all", MaxRows: 100},
		func(c pluginsdk.QueryResultChunk) error { chunks = append(chunks, c); return nil })
	require.NoError(t, err)
	require.Len(t, chunks, 2)
	assert.Equal(t, []pluginsdk.QueryColumn{{Name: "id", Type: "bigint"}, {Name: "email", Type: "string"}}, chunks[0].Columns)
	assert.Equal(t, [][]any{{"1", "ada@example.com"}, {"2", nil}}, chunks[0].Rows)
	assert.Nil(t, chunks[1].Columns)
	assert.Equal(t, [][]any{{"3", "grace@example.com"}}, chunks[1].Rows)

	submits := f.calls(http.MethodPost, "/api/2.0/sql/statements")
	require.Len(t, submits, 2)
	assert.Contains(t, string(submits[0].Body), `"DESCRIBE QUERY SELECT id, email FROM shop.sales.customers"`)
	// What runs is the text that was described
	assert.JSONEq(t, `{"warehouse_id":"`+fixtureWarehouse+`","statement":"SELECT id, email FROM shop.sales.customers","wait_timeout":"30s","on_wait_timeout":"CONTINUE","disposition":"INLINE","format":"JSON_ARRAY","row_limit":100}`, string(submits[1].Body))
	f.checkMatched(t)
}

func TestExecuteQueryCancelsWhenTheCallerGivesUp(t *testing.T) {
	f := newFake(t)
	f.override(route{Name: "submit", Method: http.MethodPost, Path: "/api/2.0/sql/statements", Response: json.RawMessage(`{"statement_id":"` + statementID + `","status":{"state":"PENDING"}}`)})
	f.override(route{Name: "cancel", Method: http.MethodPost, Path: "/api/2.0/sql/statements/" + statementID + "/cancel", Response: json.RawMessage(`{}`)})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := f.source()
	err := s.ExecuteQuery(ctx, f.config(map[string]any{"warehouse_id": fixtureWarehouse}), pluginsdk.QueryRequest{Statement: "SELECT 1"}, func(pluginsdk.QueryResultChunk) error { return nil })
	require.Error(t, err)
	// The submit itself fails on a cancelled context, so try again with one that ends while polling.
	if len(f.calls(http.MethodPost, "/api/2.0/sql/statements")) == 0 {
		s.sleep = func(context.Context, time.Duration) error { return context.Canceled }
		err = s.ExecuteQuery(context.Background(), f.config(map[string]any{"warehouse_id": fixtureWarehouse}), pluginsdk.QueryRequest{Statement: "SELECT 1"}, func(pluginsdk.QueryResultChunk) error { return nil })
		require.ErrorIs(t, err, context.Canceled)
	}
	assert.Len(t, f.calls(http.MethodPost, "/api/2.0/sql/statements/"+statementID+"/cancel"), 1)
}

func TestExecuteQueryReportsAFailedStatement(t *testing.T) {
	f := newFake(t)
	f.override(route{Name: "submit", Method: http.MethodPost, Path: "/api/2.0/sql/statements", Response: json.RawMessage(`{"statement_id":"` + statementID + `","status":{"state":"FAILED","error":{"error_code":"BAD_REQUEST","message":"[TABLE_OR_VIEW_NOT_FOUND] The table or view shop.sales.nope cannot be found."}}}`)})
	err := f.source().ExecuteQuery(context.Background(), f.config(map[string]any{"warehouse_id": fixtureWarehouse}), pluginsdk.QueryRequest{Statement: "SELECT * FROM shop.sales.nope"}, func(pluginsdk.QueryResultChunk) error { return nil })
	assert.ErrorContains(t, err, "TABLE_OR_VIEW_NOT_FOUND")
}

// A statement runs only after DESCRIBE QUERY took it, and why that failed is told as it was.
func TestExecuteQueryRunsNothingThatIsNotDescribed(t *testing.T) {
	for state, want := range map[string]string{
		`"state":"FAILED","error":{"error_code":"BAD_REQUEST","message":"[PARSE_SYNTAX_ERROR] Syntax error at or near 'INSERT'."}`: "does not take this for a single query",
		`"state":"FAILED","error":{"error_code":"TEMPORARILY_UNAVAILABLE","message":"The warehouse is starting."}`:                 "checking it with DESCRIBE QUERY failed",
		`"state":"CANCELED"`: "statement ended CANCELED",
	} {
		f := newFake(t)
		f.override(route{Name: "submit", Method: http.MethodPost, Path: "/api/2.0/sql/statements", Response: json.RawMessage(`{"statement_id":"` + statementID + `","status":{` + state + `}}`)})
		err := f.source().ExecuteQuery(context.Background(), f.config(map[string]any{"warehouse_id": fixtureWarehouse}), pluginsdk.QueryRequest{Statement: "SELECT 1; -- one"}, func(pluginsdk.QueryResultChunk) error { return nil })
		assert.ErrorContains(t, err, want)
		assert.NotErrorIs(t, err, errReadOnly)
		submits := f.calls(http.MethodPost, "/api/2.0/sql/statements")
		require.Len(t, submits, 1)
		assert.Contains(t, string(submits[0].Body), `"DESCRIBE QUERY SELECT 1"`)
	}
}

func TestQueryNeedsAWarehouse(t *testing.T) {
	f := newFake(t)
	err := f.source().ExecuteQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: "SELECT 1"}, func(pluginsdk.QueryResultChunk) error { return nil })
	assert.ErrorIs(t, err, errNoWarehouse)
}

func TestFetchSampleDataQuotesTheName(t *testing.T) {
	f := newFake(t)
	f.override(route{Name: "submit", Method: http.MethodPost, Path: "/api/2.0/sql/statements", Response: json.RawMessage(`{"statement_id":"` + statementID + `","status":{"state":"SUCCEEDED"},
		"manifest":{"format":"JSON_ARRAY","schema":{"columns":[{"name":"id","type_text":"BIGINT","position":0}]}},"result":{"chunk_index":0,"data_array":[["1"]]}}`)})
	asset := &pluginsdk.Asset{Type: "Table", Metadata: map[string]any{"catalog": "shop", "schema": "sales", "table_name": "odd`name"}}
	names, rows, err := f.source().FetchSampleData(context.Background(), f.config(map[string]any{"warehouse_id": fixtureWarehouse}), asset)
	require.NoError(t, err)
	assert.Equal(t, []string{"id"}, names)
	assert.Equal(t, [][]any{{"1"}}, rows)
	var body map[string]any
	require.NoError(t, json.Unmarshal(f.calls(http.MethodPost, "/api/2.0/sql/statements")[0].Body, &body))
	assert.Equal(t, "SELECT * FROM `shop`.`sales`.`odd``name` LIMIT 20", body["statement"])

	_, _, err = f.source().FetchSampleData(context.Background(), f.config(map[string]any{"warehouse_id": fixtureWarehouse}), &pluginsdk.Asset{Type: "Volume", Metadata: map[string]any{}})
	assert.Error(t, err)
}

// The system-table lineage source reads table and column lineage from system.access through the warehouse.
func TestSystemTableLineage(t *testing.T) {
	f := newFake(t)
	for _, r := range loadRoutes(t) {
		if hasPrefixAny(r.Name, "table lineage", "column lineage") {
			f.remove(r.Name)
		}
	}
	// Columns: source, target, source type, target type, job, pipeline, dashboard.
	tableRows := `[["shop.sales.customers","shop.sales.orders","TABLE","TABLE","1001",null,null],["shop.sales.orders","finance.reporting.ledger","TABLE","TABLE",null,null,null],["shop.sales.daily_revenue",null,"MATERIALIZED_VIEW",null,null,null,"` + fixtureDashboard + `"],["/Volumes/shop/sales/raw_files/x.csv","shop.sales.customers","PATH","TABLE",null,null,null]]`
	// Columns: source, source column, source type, target, target column, target type.
	columnRows := `[["shop.sales.customers","id","TABLE","shop.sales.orders","customer_id","TABLE"]]`
	f.override(route{Name: "table lineage statement", Method: http.MethodPost, Path: "/api/2.0/sql/statements",
		Response: json.RawMessage(`{"statement_id":"s1","status":{"state":"SUCCEEDED"},"manifest":{"schema":{"columns":[]}},"result":{"data_array":` + tableRows + `}}`)})
	f.override(route{Name: "column lineage statement", Method: http.MethodPost, Path: "/api/2.0/sql/statements",
		Response: json.RawMessage(`{"statement_id":"s2","status":{"state":"SUCCEEDED"},"manifest":{"schema":{"columns":[]}},"result":{"data_array":` + columnRows + `}}`)})
	// Both statements share a path, so the fake tells them apart by the table they read.
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/2.0/sql/statements" {
			var body struct {
				Statement string `json:"statement"`
			}
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &body)
			name := "table lineage statement"
			if strings.Contains(body.Statement, "column_lineage") {
				name = "column lineage statement"
			}
			for _, rt := range f.routes {
				if rt.Name == name {
					f.mu.Lock()
					f.requests = append(f.requests, recorded{Method: r.Method, Path: r.URL.Path, Body: raw})
					f.mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					_, _ = w.Write(rt.Response)
					return
				}
			}
		}
		f.serve(w, r)
	})

	result := discover(t, f, map[string]any{"lineage_source": "system_tables", "warehouse_id": fixtureWarehouse})
	edges := edgeStrings(result)
	assert.Contains(t, edges, ucTable+"customers -FEEDS-> "+ucTable+"orders")
	assert.Contains(t, edges, ucTable+"customers -FEEDS-> "+job1001)
	assert.Contains(t, edges, job1001+" -PRODUCES-> "+ucTable+"orders")
	assert.Contains(t, edges, ucTable+"orders -FEEDS-> mrn://asset/table/unity-catalog@e2e/finance.reporting.ledger")
	assert.Contains(t, edges, ucView+"daily_revenue -FEEDS-> "+dashMRN)
	for _, e := range result.Lineage {
		if e.Source == ucTable+"customers" && e.Target == ucTable+"orders" && e.Type == "FEEDS" {
			assert.Equal(t, []pluginsdk.ColumnEdge{{FromColumns: []string{"id"}, ToColumn: "customer_id"}}, e.ColumnLineage)
		}
	}
	statements := f.calls(http.MethodPost, "/api/2.0/sql/statements")
	require.Len(t, statements, 2)
	for _, s := range statements {
		assert.Contains(t, string(s.Body), "date_sub(current_date(), 90)")
	}
}

func TestIsReadStatementReadsQuotesAsSparkDoes(t *testing.T) {
	for _, s := range []string{
		`WITH a AS (SELECT r'\') INSERT INTO t SELECT * FROM a WHERE b = 'x'`, `WITH a AS (SELECT 1 /* /* */ ' */) INSERT INTO t SELECT '1'`,
		"WITH a AS (SELECT 1 --'\r) INSERT INTO t SELECT '1'\n", "WITH a AS (SELECT 1 -- \\\n' \n) INSERT INTO t SELECT '1'",
	} {
		assert.False(t, isReadStatement(s), s)
	}
	for _, s := range []string{`SELECT * FROM t WHERE a RLIKE r'\d+\.x' AND b = 'it\'s'`, "SELECT 1 -- it's an INSERT\r\nFROM t", `SELECT /*+ BROADCAST(t) */ * FROM t`} {
		assert.True(t, isReadStatement(s), s)
	}
}

func TestIsReadStatementHoweverItIsWritten(t *testing.T) {
	refused := func(statement string) bool { return !isReadStatement(statement) }
	refusesEveryVariation(t, syntax, refused,
		"with a as ( select # ) insert into t select * from a", `with a as ( select 'it\'s' , "x'y" ) insert overwrite t select * from a`, "select # ; drop table t", "with a as ( select # ) merge into t using a on # = #",
		"with a as ( select `x'y` , r'\\d' ) update t set a = #", "with a as ( select # ) delete from t", "insert into t select #", "create table t as select #", "with a as ( select '\\\\' ) insert into t select ''")
	assert.True(t, refused("SELECT /*+ x('*/') */ 1"))
	refusesNothingEveryday(t, refused, "SELECT /*+ BROADCAST(`orders`), SKEW('orders', 'id', 5) */ id /***/ FROM orders", "SELECT /*+ BROADCAST(o), REPARTITION(3) */ * FROM orders o", `SELECT 'it\'s', r'\d+', "it's" FROM `+"`insert into`", "TABLE orders", "VALUES (1, 'a')", "SELECT map['a'], a:b.c, x -> x + 1 FROM t")
}

// Statements that Spark's grammar reads as a write, as it nests comments, carries a line comment on after a backslash and reads what a hint holds.
func TestWritesBehindComments(t *testing.T) {
	for name, s := range map[string]string{
		"nested":    "WITH x AS (SELECT 1 AS a) /* /* */ SELECT ' */ INSERT INTO t SELECT a FROM x -- '",
		"star":      "WITH x AS (SELECT 1 AS a) /* /*/ SELECT ' */ */ INSERT INTO t SELECT a FROM x -- '",
		"backslash": "WITH x AS (SELECT 1 AS a) -- \\\n SELECT '\nINSERT INTO t SELECT a FROM x -- '",
		"hint":      "WITH x AS (SELECT /*+ foo(' */ 1 AS a) SELECT ') */ 1 AS a) INSERT INTO t SELECT a FROM x -- '",
	} {
		if isReadStatement(s) {
			t.Errorf("%s: taken for a read", name)
		}
	}
}
