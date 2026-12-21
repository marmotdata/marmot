//go:build e2e

package mssql

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// readerPassword is the fixture's catalog_reader login, the same as in fixture/seed.sql: it may read and plan queries in shop and nothing else.
const readerPassword = "E2e-Reader-Pass1"

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-mssql")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/mssql")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

// toolcallBin is fixture/toolcall built by testTools, run directly so a watch that is stopped leaves no go run behind.
var toolcallBin string

func buildToolcall(t *testing.T) {
	t.Helper()
	toolcallBin = filepath.Join(t.TempDir(), "toolcall")
	cmd := exec.Command("go", "build", "-o", toolcallBin, ".")
	cmd.Dir = fx.Path("fixture/toolcall")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building fixture/toolcall: %v\n%s", err, b)
	}
}

type toolAnswer struct {
	Plan *struct {
		Target       string          `json:"target"`
		Before       json.RawMessage `json:"before"`
		After        json.RawMessage `json:"after"`
		Precondition string          `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		Output json.RawMessage `json:"output"`
		Undo   *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
	Event   *struct {
		Target struct {
			Kind      string `json:"kind"`
			Namespace string `json:"namespace"`
			Name      string `json:"name"`
		} `json:"target"`
		Facts  map[string]any `json:"facts"`
		Detail string         `json:"detail"`
	} `json:"event"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// call runs one plugin call through fixture/toolcall.
func call(t *testing.T, binary string, config map[string]any, op string, request, asset map[string]any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": op, "request": request, "asset": asset})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(toolcallBin)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("fixture/toolcall %s: %v\n%s", op, err, stderr.String())
	}
	var a toolAnswer
	if err := json.Unmarshal(out, &a); err != nil {
		t.Fatalf("fixture/toolcall %s answered %s: %v", op, out, err)
	}
	return a
}

func toolRequest(tool string, params map[string]any, precondition string) map[string]any {
	return map[string]any{"tool": tool, "params": params, "identity": "user:e2e@example.com", "origin": "task_run:e2e", "precondition": precondition}
}

// write plans a write tool and executes it against the plan's precondition.
func write(t *testing.T, binary string, config map[string]any, tool string, params map[string]any) toolAnswer {
	t.Helper()
	plan := call(t, binary, config, "plan", toolRequest(tool, params, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning %s: %s (%s)", tool, plan.Error, plan.Code)
	}
	done := call(t, binary, config, "execute", toolRequest(tool, params, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("executing %s: %s (%s)", tool, done.Error, done.Code)
	}
	return done
}

// scalar runs one query in shop as sa and returns its single value as text.
func scalar(t *testing.T, query string) string {
	t.Helper()
	out := fx.Exec(t, "mssql", nil, "/opt/mssql-tools18/bin/sqlcmd", "-C", "-I", "-b", "-h", "-1", "-W", "-S", "localhost", "-U", "sa", "-P", saPassword, "-d", "shop", "-Q", "SET NOCOUNT ON; "+query)
	return strings.TrimSpace(out)
}

// description reads a table's (column empty) or column's MS_Description straight from the server.
func description(t *testing.T, table, column string) string {
	t.Helper()
	minor := "0"
	if column != "" {
		minor = "COLUMNPROPERTY(OBJECT_ID('" + table + "'), '" + column + "', 'ColumnId')"
	}
	return scalar(t, "SELECT COALESCE((SELECT CAST(value AS NVARCHAR(4000)) FROM sys.extended_properties WHERE class = 1 AND major_id = OBJECT_ID('"+table+"') AND minor_id = "+minor+" AND name = 'MS_Description'), '<none>')")
}

// testQuery runs a data query through Marmot against a queryable pipeline that signs in as catalog_reader: the join reads a table and a view, whose base tables the SHOWPLAN_XML plan names, and a write is refused before it reaches the server.
func testQuery(t *testing.T, c *harness.Client, port int) {
	name := harness.UniqueName("e2e-mssql-query")
	config := map[string]any{
		"host": "127.0.0.1", "port": port, "user": "catalog_reader", "password": readerPassword,
		"trust_server_certificate": true, "zone": zone, "query_database": "shop",
	}
	var qp struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{
		"name": name, "plugin_id": "mssql", "config": config, "cron_expression": "", "enabled": false, "queryable": true,
	}, http.StatusCreated, &qp)
	t.Cleanup(func() { c.DeletePipeline(t, qp.ID) })

	var res struct {
		Columns []struct {
			Name string `json:"name"`
		} `json:"columns"`
		Rows           [][]any  `json:"rows"`
		ReferencedMRNs []string `json:"referenced_mrns"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/query/run", map[string]any{
		"source": name, "statement": "SELECT c.email, s.items FROM dbo.customers c JOIN sales.order_summary s ON s.customer_id = c.id ORDER BY c.email",
	}, http.StatusOK, &res)

	if len(res.Columns) != 2 || res.Columns[0].Name != "email" || res.Columns[1].Name != "items" {
		t.Errorf("columns %+v, want email and items", res.Columns)
	}
	// fixture/seed.sql: Ada's order 1 holds 2 items, Bo's order 2 holds 1.
	if got := fmt.Sprint(res.Rows); got != "[[ada@example.com 2] [bo@example.com 1]]" {
		t.Errorf("rows %s, want [[ada@example.com 2] [bo@example.com 1]]", got)
	}
	// The view expands to its base tables in the plan.
	want := map[string]bool{
		"mrn://asset/table/sql-server@" + zone + "/shop.dbo.customers":     true,
		"mrn://asset/table/sql-server@" + zone + "/shop.sales.orders":      true,
		"mrn://asset/table/sql-server@" + zone + "/shop.sales.order_items": true,
	}
	got := map[string]bool{}
	for _, m := range res.ReferencedMRNs {
		got[m] = true
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("referenced MRNs %v, want the three base tables from the plan", res.ReferencedMRNs)
	}

	for _, statement := range []string{"DELETE FROM sales.order_items", "SELECT 1 DELETE FROM sales.order_items"} {
		r := c.Do(t, http.MethodPost, "/api/v1/query/run", map[string]any{"source": name, "statement": statement})
		if r.Status == http.StatusOK {
			t.Errorf("%q ran through Marmot", statement)
		}
	}
	if n := scalar(t, "SELECT COUNT(*) FROM sales.order_items"); n != "2" {
		t.Errorf("sales.order_items holds %s rows after the refused deletes, want 2", n)
	}
}

// testTools runs the tools, a preview and the trigger against the seeded server: a description refused outside tools.comment_tables, a stale precondition refused, a table description replaced and a view description added, each undone, a column description set and undone, the two reads, a write catalog_reader is refused by SQL Server itself, and a schema_changed event for a column added while a watch runs. Every change is put back, so the catalog checks that follow see the fixture as seeded.
func testTools(t *testing.T, port int) {
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"host": "127.0.0.1", "port": port, "user": "sa", "password": saPassword, "trust_server_certificate": true, "zone": zone}
	customers := map[string]any{"database": "shop", "schema": "dbo", "table": "customers", "comment": "Customers, written back from Marmot"}

	// Without tools.comment_tables nothing is planned.
	if denied := call(t, binary, config, "plan", toolRequest("set_table_comment", customers, ""), nil); denied.Code != "PermissionDenied" {
		t.Fatalf("set_table_comment without tools.comment_tables answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	config["tools"] = map[string]any{"comment_tables": []any{"shop.dbo.*"}}
	if outside := call(t, binary, config, "plan", toolRequest("set_table_comment", map[string]any{"database": "shop", "schema": "sales", "table": "orders", "comment": "x"}, ""), nil); outside.Code != "PermissionDenied" {
		t.Errorf("set_table_comment on sales.orders answered %q (%s), want PermissionDenied", outside.Code, outside.Error)
	}

	// Table description: plan, a stale execution refused, the execution, then its undo.
	plan := call(t, binary, config, "plan", toolRequest("set_table_comment", customers, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning set_table_comment: %s", plan.Error)
	}
	if plan.Plan.Target != "mrn://asset/table/sql-server@"+zone+"/shop.dbo.customers" {
		t.Errorf("set_table_comment targets %s, want the customers table", plan.Plan.Target)
	}
	if stale := call(t, binary, config, "execute", toolRequest("set_table_comment", customers, "v1:00000000000000000000000000000000"), nil); stale.Code != "FailedPrecondition" {
		t.Errorf("executing on a stale precondition answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	if got := description(t, "dbo.customers", ""); got != "People who place orders" {
		t.Fatalf("description after planning and a stale execution: %q, want it unchanged", got)
	}
	done := call(t, binary, config, "execute", toolRequest("set_table_comment", customers, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("executing set_table_comment: %s", done.Error)
	}
	if got := description(t, "dbo.customers", ""); got != "Customers, written back from Marmot" {
		t.Errorf("description after set_table_comment: %q", got)
	}
	if done.Result.Undo == nil || done.Result.Undo.Tool != "set_table_comment" {
		t.Fatalf("set_table_comment undo %+v, want set_table_comment", done.Result.Undo)
	}
	write(t, binary, config, done.Result.Undo.Tool, done.Result.Undo.Params)
	if got := description(t, "dbo.customers", ""); got != "People who place orders" {
		t.Errorf("description after the undo: %q, want the seeded one back", got)
	}

	// A view with no description gets one, and the undo removes it again.
	vdone := write(t, binary, config, "set_table_comment", map[string]any{"database": "shop", "schema": "dbo", "table": "customer_emails", "comment": "Email per customer"})
	if got := description(t, "dbo.customer_emails", ""); got != "Email per customer" {
		t.Errorf("view description after set_table_comment: %q", got)
	}
	write(t, binary, config, vdone.Result.Undo.Tool, vdone.Result.Undo.Params)
	if got := description(t, "dbo.customer_emails", ""); got != "<none>" {
		t.Errorf("view description after the undo: %q, want none", got)
	}

	// Column description, set and undone.
	email := map[string]any{"database": "shop", "schema": "dbo", "table": "customers", "column": "email", "comment": "Work email used to sign in"}
	cdone := write(t, binary, config, "set_column_comment", email)
	if got := description(t, "dbo.customers", "email"); got != "Work email used to sign in" {
		t.Errorf("column description after set_column_comment: %q", got)
	}
	write(t, binary, config, cdone.Result.Undo.Tool, cdone.Result.Undo.Params)
	if got := description(t, "dbo.customers", "email"); got != "Login email" {
		t.Errorf("column description after the undo: %q, want the seeded one back", got)
	}

	// The reads. fixture/seed.sql puts two rows in sales.orders, and sales.order_items has only its composite primary key.
	stats := call(t, binary, config, "execute", toolRequest("table_stats", map[string]any{"database": "shop", "schema": "sales", "table": "orders"}, ""), nil)
	if stats.Error != "" {
		t.Fatalf("table_stats: %s", stats.Error)
	}
	var counters map[string]any
	if err := json.Unmarshal(stats.Result.Output, &counters); err != nil || counters["live_rows"] != float64(2) {
		t.Errorf("table_stats for sales.orders: %s, want live_rows 2", stats.Result.Output)
	}
	usage := call(t, binary, config, "execute", toolRequest("index_usage", map[string]any{"database": "shop", "schema": "sales", "table": "order_items"}, ""), nil)
	if usage.Error != "" {
		t.Fatalf("index_usage: %s", usage.Error)
	}
	var indexes struct {
		Indexes []struct {
			Type    string   `json:"type"`
			Keys    []string `json:"key_columns"`
			Primary bool     `json:"primary"`
		} `json:"indexes"`
	}
	if err := json.Unmarshal(usage.Result.Output, &indexes); err != nil || len(indexes.Indexes) != 1 ||
		indexes.Indexes[0].Type != "clustered" || !indexes.Indexes[0].Primary || !reflect.DeepEqual(indexes.Indexes[0].Keys, []string{"order_id", "sku"}) {
		t.Errorf("index_usage for sales.order_items: %s, want one clustered primary key on order_id, sku", usage.Result.Output)
	}

	// catalog_reader may plan, but SQL Server refuses the change: it holds no ALTER on the table.
	reader := map[string]any{"host": "127.0.0.1", "port": port, "user": "catalog_reader", "password": readerPassword, "trust_server_certificate": true, "tools": config["tools"]}
	rplan := call(t, binary, reader, "plan", toolRequest("set_table_comment", customers, ""), nil)
	if rplan.Error != "" {
		t.Fatalf("planning as catalog_reader: %s", rplan.Error)
	}
	if rdone := call(t, binary, reader, "execute", toolRequest("set_table_comment", customers, rplan.Plan.Precondition), nil); rdone.Code != "PermissionDenied" {
		t.Errorf("executing as catalog_reader answered %q (%s), want PermissionDenied", rdone.Code, rdone.Error)
	}
	if got := description(t, "dbo.customers", ""); got != "People who place orders" {
		t.Errorf("description after the refused write: %q, want it unchanged", got)
	}

	// A preview of dbo.customers: its four columns, computed email_domain included, and both rows.
	preview := call(t, binary, config, "preview", nil, map[string]any{"name": "customers", "metadata": map[string]any{"database": "shop", "schema": "dbo", "table_name": "customers"}})
	if preview.Error != "" {
		t.Fatalf("preview: %s", preview.Error)
	}
	if wantCols := []string{"id", "email", "name", "email_domain"}; !reflect.DeepEqual(preview.Columns, wantCols) {
		t.Errorf("preview columns %v, want %v", preview.Columns, wantCols)
	}
	if len(preview.Rows) != 2 {
		t.Errorf("preview returned %d rows, want 2", len(preview.Rows))
	}

	testTrigger(t, binary, config)
}

// testTrigger watches the sales schema, adds a column to sales.orders and expects one table_altered event for it, then drops the column again.
func testTrigger(t *testing.T, binary string, config map[string]any) {
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "schema_changed",
		"params": map[string]any{"schemas": []any{"shop.sales"}, "interval_minutes": 1}, "timeout_seconds": 150})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(toolcallBin)
	cmd.Stdin = bytes.NewReader(in)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("starting the watch: %v", err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	stdout := bufio.NewReader(pipe)
	line, err := stdout.ReadString('\n')
	if err != nil || !strings.Contains(line, `"watching"`) {
		t.Fatalf("the watch did not start: %q %v\n%s", line, err, stderr.String())
	}
	// The first poll records the starting point; give it a moment so the change lands after it.
	time.Sleep(5 * time.Second)
	scalar(t, "ALTER TABLE sales.orders ADD e2e_note NVARCHAR(50) NULL; SELECT 1")
	t.Cleanup(func() {
		scalar(t, "IF COL_LENGTH('sales.orders', 'e2e_note') IS NOT NULL ALTER TABLE sales.orders DROP COLUMN e2e_note; SELECT 1")
	})

	line, err = stdout.ReadString('\n')
	if err != nil {
		t.Fatalf("the watch ended without an answer: %v\n%s", err, stderr.String())
	}
	var a toolAnswer
	if err := json.Unmarshal([]byte(line), &a); err != nil {
		t.Fatalf("the watch answered %s: %v", line, err)
	}
	if a.Error != "" || a.Event == nil {
		t.Fatalf("the watch answered %s", line)
	}
	if a.Event.Target.Namespace != "shop" || a.Event.Target.Name != "sales.orders" {
		t.Errorf("event target %+v, want shop sales.orders", a.Event.Target)
	}
	if a.Event.Facts["condition"] != "table_altered" || a.Event.Facts["added_columns"] != float64(1) || a.Event.Facts["dropped_columns"] != float64(0) || a.Event.Facts["altered_columns"] != float64(0) {
		t.Errorf("event facts %v, want table_altered with one added column", a.Event.Facts)
	}
	if a.Event.Facts["mrn"] != "mrn://asset/table/sql-server@"+zone+"/shop.sales.orders" {
		t.Errorf("event mrn %v, want the orders table's", a.Event.Facts["mrn"])
	}
	if !strings.Contains(a.Event.Detail, "e2e_note") {
		t.Errorf("event detail %q, want it to name e2e_note", a.Event.Detail)
	}
}
