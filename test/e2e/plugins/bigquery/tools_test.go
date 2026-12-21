//go:build e2e

package bigquery

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// The preview and the tools run over the plugin protocol through fixture/toolcall, because the OSS server has no endpoint for tools and previews are served from Marmot's UI. Each call is a fresh plugin process that reaches the emulator through BIGQUERY_EMULATOR_HOST in its environment, which toolcall passes on.
//
// What the emulator cannot serve is unit-tested against a fake of the REST API in plugins/bigquery/bigquery instead: INFORMATION_SCHEMA.JOBS, which job lineage and table_query_history read (goccy emulator 0.8.1 answers "Table not found", probed), removing an expiration (the emulator keeps it when a patch sets it to null, probed), ETags on tables, materialized views and jobs to cancel.

type toolAnswer struct {
	Plan *struct {
		Target       string          `json:"target"`
		Summary      string          `json:"summary"`
		Precondition string          `json:"precondition"`
		Before       json.RawMessage `json:"before"`
		After        json.RawMessage `json:"after"`
	} `json:"plan"`
	Result *struct {
		Target string          `json:"target"`
		After  json.RawMessage `json:"after"`
		Undo   *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
	Error   string   `json:"error"`
	Code    string   `json:"code"`
}

type toolkit struct {
	plugin, toolcall string
}

func buildToolkit(t *testing.T) toolkit {
	t.Helper()
	dir := t.TempDir()
	k := toolkit{plugin: filepath.Join(dir, "marmot-plugin-bigquery"), toolcall: filepath.Join(dir, "toolcall")}
	for _, b := range []struct{ out, dir string }{
		{k.plugin, fx.Path("../../../../plugins/bigquery")},
		{k.toolcall, fx.Path("fixture/toolcall")},
	} {
		cmd := exec.Command("go", "build", "-o", b.out, ".")
		cmd.Dir = b.dir
		cmd.Env = append(os.Environ(), "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("building %s: %v\n%s", b.dir, err, out)
		}
	}
	return k
}

// call runs one plugin call through fixture/toolcall against the emulator.
func (k toolkit) call(t *testing.T, config map[string]any, op string, request map[string]any, asset map[string]any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": k.plugin, "config": config, "op": op, "request": request, "asset": asset})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(k.toolcall)
	cmd.Env = append(os.Environ(), "BIGQUERY_EMULATOR_HOST="+strings.TrimPrefix(emulator, "http://"))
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

// emulatorTable reads a table straight from the emulator's REST API.
func emulatorTable(t *testing.T, dataset, table string) map[string]any {
	t.Helper()
	resp, err := http.Get(emulator + "/bigquery/v2/projects/e2e-project/datasets/" + dataset + "/tables/" + table)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestBigQueryPreview previews sales.orders, a table read with tabledata.list, and sales.big_orders, a view read with a capped LIMIT query, and checks the rows fixture/seed.json inserted.
func TestBigQueryPreview(t *testing.T) {
	setUp(t)
	k := buildToolkit(t)
	config := map[string]any{"project_id": "e2e-project", "credentials_json": deadEndKey(t)}

	// query.go convertValue: INTEGER as a number, NUMERIC as NumericString (nine decimals), TIMESTAMP as RFC 3339, a REPEATED field as a list and a RECORD as an object keyed by field name.
	orders := k.call(t, config, "preview", nil, map[string]any{"type": "Table", "name": "orders", "metadata": map[string]any{"dataset_id": "sales", "table_id": "orders"}})
	if orders.Error != "" {
		t.Fatalf("previewing sales.orders: %s (%s)", orders.Error, orders.Code)
	}
	if got := strings.Join(orders.Columns, ","); got != "order_id,amount,created,tags,customer" {
		t.Errorf("sales.orders preview columns %s, want order_id,amount,created,tags,customer", got)
	}
	want := map[float64][]any{
		1: {float64(1), "9.990000000", "2026-12-01T10:00:00Z", []any{"web"}, map[string]any{"email": "ada@example.com", "vip": true}},
		2: {float64(2), "5.000000000", "2026-12-02T11:00:00Z", []any{}, map[string]any{"email": "grace@example.com", "vip": false}},
	}
	checkRows(t, "sales.orders", orders.Rows, want)

	view := k.call(t, config, "preview", nil, map[string]any{"type": "View", "name": "big_orders", "metadata": map[string]any{"dataset_id": "sales", "table_id": "big_orders"}})
	if view.Error != "" {
		t.Fatalf("previewing sales.big_orders: %s (%s)", view.Error, view.Code)
	}
	if got := strings.Join(view.Columns, ","); got != "order_id,double_amount" {
		t.Errorf("sales.big_orders preview columns %s, want order_id,double_amount", got)
	}
	checkRows(t, "sales.big_orders", view.Rows, map[float64][]any{
		1: {float64(1), "19.980000000"},
		2: {float64(2), "10.000000000"},
	})
}

// checkRows compares rows keyed by their first column, since neither a listing nor a view promises an order.
func checkRows(t *testing.T, label string, rows [][]any, want map[float64][]any) {
	t.Helper()
	if len(rows) != len(want) {
		t.Fatalf("%s preview returned %d rows, want %d: %v", label, len(rows), len(want), rows)
	}
	sort.Slice(rows, func(i, j int) bool { a, _ := rows[i][0].(float64); b, _ := rows[j][0].(float64); return a < b })
	for _, row := range rows {
		key, _ := row[0].(float64)
		got, _ := json.Marshal(row)
		exp, _ := json.Marshal(want[key])
		if !bytes.Equal(got, exp) {
			t.Errorf("%s preview row %v reads %s, want %s", label, key, got, exp)
		}
	}
}

// TestBigQueryTools refuses a change while tools.datasets is unset and outside it, moves the expiration of a table of its own (fixture/tools.json, expiring 2031-01-01) and puts it back through the undo the change returned, checking each against the emulator, refuses a stale plan, and refuses to refresh a table that is not a materialized view.
func TestBigQueryTools(t *testing.T) {
	setUp(t)
	apply(t, "fixture/tools.json")
	t.Cleanup(func() { apply(t, "fixture/tools-remove.json") })
	k := buildToolkit(t)
	config := map[string]any{"project_id": "e2e-project", "credentials_json": deadEndKey(t)}
	const at = "2030-06-01T00:00:00Z"
	const atMillis = "1906502400000"
	const was, wasMillis = "2031-01-01T00:00:00Z", "1924992000000"
	params := map[string]any{"dataset": "tools_e2e", "table": "events", "expires_at": at}

	if a := k.call(t, config, "plan", toolRequest("set_table_expiration", params, ""), nil); a.Code != "PermissionDenied" {
		t.Fatalf("set_table_expiration without tools.datasets answered %q (%s), want PermissionDenied", a.Code, a.Error)
	}
	config["tools"] = map[string]any{"datasets": []any{"tools_e2e"}}
	if a := k.call(t, config, "plan", toolRequest("set_table_expiration", map[string]any{"dataset": "sales", "table": "orders", "expires_at": at}, ""), nil); a.Code != "PermissionDenied" {
		t.Errorf("set_table_expiration on sales, outside tools.datasets, answered %q (%s), want PermissionDenied", a.Code, a.Error)
	}

	// Set: the plan reads the old expiration, the execution writes the new one, and the undo carries the old one.
	plan := k.call(t, config, "plan", toolRequest("set_table_expiration", params, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning set_table_expiration: %s (%s)", plan.Error, plan.Code)
	}
	if plan.Plan.Target != "mrn://asset/table/bigquery/e2e-project.tools_e2e.events" || string(plan.Plan.Before) != `{"expiration_time":"`+was+`"}` || string(plan.Plan.After) != `{"expiration_time":"`+at+`"}` {
		t.Errorf("set_table_expiration plan %+v, want tools_e2e.events going from %s to %s", plan.Plan, was, at)
	}
	if got := emulatorTable(t, "tools_e2e", "events")["expirationTime"]; got != wasMillis {
		t.Errorf("the plan changed the table: expirationTime %v", got)
	}
	done := k.call(t, config, "execute", toolRequest("set_table_expiration", params, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("executing set_table_expiration: %s (%s)", done.Error, done.Code)
	}
	if got := emulatorTable(t, "tools_e2e", "events")["expirationTime"]; got != atMillis {
		t.Errorf("after set_table_expiration the table's expirationTime is %v, want %s", got, atMillis)
	}
	if done.Result.Undo == nil || done.Result.Undo.Tool != "set_table_expiration" || done.Result.Undo.Params["expires_at"] != was {
		t.Fatalf("set_table_expiration undo %+v, want set_table_expiration back to %s", done.Result.Undo, was)
	}

	// Undo: puts the old expiration back.
	undoPlan := k.call(t, config, "plan", toolRequest(done.Result.Undo.Tool, done.Result.Undo.Params, ""), nil)
	if undoPlan.Error != "" {
		t.Fatalf("planning the undo: %s (%s)", undoPlan.Error, undoPlan.Code)
	}
	undone := k.call(t, config, "execute", toolRequest(done.Result.Undo.Tool, done.Result.Undo.Params, undoPlan.Plan.Precondition), nil)
	if undone.Error != "" {
		t.Fatalf("executing the undo: %s (%s)", undone.Error, undone.Code)
	}
	if got := emulatorTable(t, "tools_e2e", "events")["expirationTime"]; got != wasMillis {
		t.Errorf("after the undo the table's expirationTime is %v, want %s", got, wasMillis)
	}

	// Stale: the table changes between plan and execution.
	stale := k.call(t, config, "plan", toolRequest("set_table_expiration", params, ""), nil)
	if stale.Error != "" {
		t.Fatalf("planning set_table_expiration again: %s (%s)", stale.Error, stale.Code)
	}
	patch, _ := http.NewRequest(http.MethodPatch, emulator+"/bigquery/v2/projects/e2e-project/datasets/tools_e2e/tables/events", strings.NewReader(`{"expirationTime":"1956528000000"}`))
	patch.Header.Set("Content-Type", "application/json")
	if resp, err := http.DefaultClient.Do(patch); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("changing the table behind the plan: %v %v", resp, err)
	}
	if a := k.call(t, config, "execute", toolRequest("set_table_expiration", params, stale.Plan.Precondition), nil); a.Code != "FailedPrecondition" {
		t.Errorf("executing a plan the table changed under answered %q (%s), want FailedPrecondition", a.Code, a.Error)
	}

	// tools_e2e.events is a plain table.
	if a := k.call(t, config, "plan", toolRequest("refresh_materialized_view", map[string]any{"dataset": "tools_e2e", "view": "events"}, ""), nil); a.Code != "NotFound" {
		t.Errorf("refresh_materialized_view on a plain table answered %q (%s), want NotFound", a.Code, a.Error)
	}
}
