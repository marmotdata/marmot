//go:build e2e

package postgresql

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-postgresql")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/postgresql")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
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
	Event *struct {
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

// call runs one plugin call through fixture/toolcall.
func call(t *testing.T, binary string, config map[string]any, op string, request map[string]any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": op, "request": request})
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

// comment reads a table's (column 0) or column's comment straight from the server.
func comment(t *testing.T, table, column string) string {
	t.Helper()
	q := "SELECT coalesce(obj_description('" + table + "'::regclass, 'pg_class'), '<none>')"
	if column != "" {
		q = "SELECT coalesce(col_description('" + table + "'::regclass, (SELECT attnum FROM pg_attribute WHERE attrelid = '" + table + "'::regclass AND attname = '" + column + "')), '<none>')"
	}
	return strings.TrimSpace(fx.Exec(t, "postgres", nil, "psql", "-qtA", "-U", "shop", "-d", "pgshop", "-c", q))
}

// write plans a write tool and executes it against the plan's precondition.
func write(t *testing.T, binary string, config map[string]any, tool string, params map[string]any) toolAnswer {
	t.Helper()
	plan := call(t, binary, config, "plan", toolRequest(tool, params, ""))
	if plan.Error != "" {
		t.Fatalf("planning %s: %s (%s)", tool, plan.Error, plan.Code)
	}
	done := call(t, binary, config, "execute", toolRequest(tool, params, plan.Plan.Precondition))
	if done.Error != "" {
		t.Fatalf("executing %s: %s (%s)", tool, done.Error, done.Code)
	}
	return done
}

// testTools runs the tools and the trigger against the seeded server: a comment refused outside tools.comment_tables, a stale precondition refused, a table comment and a column comment set and undone, a read of a table's counters, a write the read-only role is refused by PostgreSQL itself, and a schema_changed event for a column added while a watch runs. Every change is put back, so the catalog checks that follow see the fixture as seeded.
func testTools(t *testing.T, port int) {
	binary := buildPlugin(t)
	buildToolcall(t)
	config := map[string]any{"host": "127.0.0.1", "port": port, "user": "shop", "password": "shop", "ssl_mode": "disable", "zone": zone}
	customers := map[string]any{"database": "pgshop", "schema": "sales", "table": "customers", "comment": "Customers, written back from Marmot"}

	// Without tools.comment_tables nothing is planned.
	denied := call(t, binary, config, "plan", toolRequest("set_table_comment", customers, ""))
	if denied.Code != "PermissionDenied" {
		t.Fatalf("set_table_comment without tools.comment_tables answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}
	config["tools"] = map[string]any{"comment_tables": []any{"pgshop.sales.*"}}
	outside := call(t, binary, config, "plan", toolRequest("set_table_comment", map[string]any{"database": "pgshop", "schema": "inventory", "table": "products", "comment": "x"}, ""))
	if outside.Code != "PermissionDenied" {
		t.Errorf("set_table_comment on inventory.products answered %q (%s), want PermissionDenied", outside.Code, outside.Error)
	}

	// Table comment: plan, a stale execution refused, the execution, then its undo.
	plan := call(t, binary, config, "plan", toolRequest("set_table_comment", customers, ""))
	if plan.Error != "" {
		t.Fatalf("planning set_table_comment: %s", plan.Error)
	}
	if plan.Plan.Target != "mrn://asset/table/postgresql@"+zone+"/pgshop.sales.customers" {
		t.Errorf("set_table_comment targets %s, want the customers table", plan.Plan.Target)
	}
	stale := call(t, binary, config, "execute", toolRequest("set_table_comment", customers, "v1:00000000000000000000000000000000"))
	if stale.Code != "FailedPrecondition" {
		t.Errorf("executing on a stale precondition answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	if got := comment(t, "sales.customers", ""); got != "People who place orders" {
		t.Fatalf("comment after planning and a stale execution: %q, want it unchanged", got)
	}
	done := call(t, binary, config, "execute", toolRequest("set_table_comment", customers, plan.Plan.Precondition))
	if done.Error != "" {
		t.Fatalf("executing set_table_comment: %s", done.Error)
	}
	if got := comment(t, "sales.customers", ""); got != "Customers, written back from Marmot" {
		t.Errorf("comment after set_table_comment: %q", got)
	}
	if done.Result.Undo == nil || done.Result.Undo.Tool != "set_table_comment" {
		t.Fatalf("set_table_comment undo %+v, want set_table_comment", done.Result.Undo)
	}
	write(t, binary, config, done.Result.Undo.Tool, done.Result.Undo.Params)
	if got := comment(t, "sales.customers", ""); got != "People who place orders" {
		t.Errorf("comment after the undo: %q, want the seeded one back", got)
	}

	// Column comment, set and undone.
	email := map[string]any{"database": "pgshop", "schema": "sales", "table": "customers", "column": "email", "comment": "Work email used to sign in"}
	cdone := write(t, binary, config, "set_column_comment", email)
	if got := comment(t, "sales.customers", "email"); got != "Work email used to sign in" {
		t.Errorf("column comment after set_column_comment: %q", got)
	}
	write(t, binary, config, cdone.Result.Undo.Tool, cdone.Result.Undo.Params)
	if got := comment(t, "sales.customers", "email"); got != "Login email" {
		t.Errorf("column comment after the undo: %q, want the seeded one back", got)
	}

	// A read.
	stats := call(t, binary, config, "execute", toolRequest("table_stats", map[string]any{"database": "pgshop", "schema": "sales", "table": "orders"}, ""))
	if stats.Error != "" {
		t.Fatalf("table_stats: %s", stats.Error)
	}
	var counters map[string]any
	// rows_inserted counts the seed's three inserts exactly; live_rows is an estimate, so only its presence is checked.
	if err := json.Unmarshal(stats.Result.Output, &counters); err != nil || counters["rows_inserted"] != float64(3) || counters["live_rows"] == nil {
		t.Errorf("table_stats for sales.orders: %s, want rows_inserted 3 and a live_rows estimate", stats.Result.Output)
	}

	// The read-only role may plan, but PostgreSQL refuses the COMMENT: the tool needs the table's owner.
	reader := map[string]any{"host": "127.0.0.1", "port": port, "user": "catalog_reader", "password": "reader", "ssl_mode": "disable", "tools": config["tools"]}
	rplan := call(t, binary, reader, "plan", toolRequest("set_table_comment", customers, ""))
	if rplan.Error != "" {
		t.Fatalf("planning as catalog_reader: %s", rplan.Error)
	}
	rdone := call(t, binary, reader, "execute", toolRequest("set_table_comment", customers, rplan.Plan.Precondition))
	if rdone.Code != "PermissionDenied" || !strings.Contains(rdone.Error, "must own the table") {
		t.Errorf("executing as catalog_reader answered %q (%s), want PermissionDenied for want of ownership", rdone.Code, rdone.Error)
	}
	if got := comment(t, "sales.customers", ""); got != "People who place orders" {
		t.Errorf("comment after the refused write: %q, want it unchanged", got)
	}

	testTrigger(t, binary, config)
}

// testTrigger watches the sales schema, adds a column to sales.orders and expects one table_altered event for it, then drops the column again.
func testTrigger(t *testing.T, binary string, config map[string]any) {
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": "watch", "trigger": "schema_changed",
		"params": map[string]any{"schemas": []any{"pgshop.sales"}, "interval_minutes": 1}, "timeout_seconds": 150})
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
	psqlCommand(t, "ALTER TABLE sales.orders ADD COLUMN e2e_note text")
	t.Cleanup(func() { psqlCommand(t, "ALTER TABLE sales.orders DROP COLUMN IF EXISTS e2e_note") })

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
	if a.Event.Target.Namespace != "pgshop" || a.Event.Target.Name != "sales.orders" {
		t.Errorf("event target %+v, want pgshop sales.orders", a.Event.Target)
	}
	if a.Event.Facts["condition"] != "table_altered" || a.Event.Facts["added_columns"] != float64(1) || a.Event.Facts["dropped_columns"] != float64(0) || a.Event.Facts["altered_columns"] != float64(0) {
		t.Errorf("event facts %v, want table_altered with one added column", a.Event.Facts)
	}
	if a.Event.Facts["mrn"] != "mrn://asset/table/postgresql@"+zone+"/pgshop.sales.orders" {
		t.Errorf("event mrn %v, want the orders table's", a.Event.Facts["mrn"])
	}
	if !strings.Contains(a.Event.Detail, "e2e_note") {
		t.Errorf("event detail %q, want it to name e2e_note", a.Event.Detail)
	}
}

func psqlCommand(t *testing.T, sql string) {
	t.Helper()
	fx.Exec(t, "postgres", nil, "psql", "-q", "-v", "ON_ERROR_STOP=1", "-U", "shop", "-d", "pgshop", "-c", sql)
}
