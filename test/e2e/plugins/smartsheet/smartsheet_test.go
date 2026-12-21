//go:build e2e

// Package smartsheet runs the smartsheet plugin through Marmot against a WireMock fake of the Smartsheet API 2.0, built from Smartsheet's published OpenAPI reference and reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, that discovery never reads a row (the fixture maps no row endpoint, so a read would hit the proxy's catch-all) and that no contact, email address, formula, cell value, discussion or widget content reaches the catalog, that a second run changes nothing, that update_cell plans and executes and a preview reads rows without contact columns only when it is called over the plugin protocol with fixture/toolcall, that a run with Smartsheet unreachable withdraws nothing and that a sheet Smartsheet stops listing is removed.
package smartsheet

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-smartsheet")

var fx = harness.NewFixture("smartsheet")

const (
	host  = "api.smartsheet.com"
	token = "e2e-smartsheet-token"
)

// traps are values the fixture puts only in contacts, formulas, widget contents, discussions and rows; none may reach the catalog.
var traps = []string{"E2E-TRAP-CONTACT", "E2E-TRAP-SERIES", "E2E-TRAP-CELL", "E2E-TRAP-HTML", "E2E-TRAP-DISCUSSION", "e2e-trap@private.example", "Ship the runbook", "Done@row"}

func TestSmartsheet(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-smartsheet"), "smartsheet", map[string]any{
		"token": token, "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host)
	harness.AssertRunAssets(t, c, first, want)
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if first.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
	}
	if first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	assertNoTraps(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	t.Run("ToolsAndPreview", func(t *testing.T) { testToolsAndPreview(t, px) })

	// Source down: with Smartsheet unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Invoices leaves the Finance workspace; it goes, and the workspace stays.
	px.Load(t, fx.Path("fixture/remove"), nil)
	board := "mrn://asset/sheet/smartsheet@" + zone + "/8263362929485700"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a sheet disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(board), board)
	px.RequireAllMatched(t, host)
}

// assertNoTraps reads every expected asset as Marmot serves it and fails on any trap value.
func assertNoTraps(t *testing.T, c *harness.Client, want *harness.Expected) {
	t.Helper()
	for _, a := range want.Assets {
		id := c.Resolve(t, a.MRN)
		if id == "" {
			continue
		}
		r := c.Do(t, http.MethodGet, "/api/v1/assets/"+id, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("reading asset %s: status %d", a.MRN, r.Status)
		}
		for _, trap := range traps {
			if strings.Contains(string(r.Body), trap) {
				t.Errorf("asset %s carries %q, which discovery may never bring in", a.MRN, trap)
			}
		}
	}
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-smartsheet")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/smartsheet")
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
		After json.RawMessage `json:"after"`
		Undo  *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
	Error   string   `json:"error"`
	Code    string   `json:"code"`
}

// call runs one plugin call through fixture/toolcall, with the plugin reaching the fake through the stack's proxy.
func call(t *testing.T, px *harness.Proxy, binary string, config map[string]any, op string, request, asset any) toolAnswer {
	t.Helper()
	env := map[string]string{"HTTPS_PROXY": px.URL, "https_proxy": px.URL, "SSL_CERT_FILE": px.CAFile}
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "env": env, "op": op, "request": request, "asset": asset})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "run", ".")
	cmd.Dir = fx.Path("fixture/toolcall")
	cmd.Env = append(os.Environ(), "GOWORK=off")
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
	return map[string]any{"tool": tool, "params": params, "identity": "e2e@example.com", "origin": "task_run:e2e", "precondition": precondition}
}

// testToolsAndPreview refuses a change outside tools.sheets, plans and executes update_cell against the fake (whose mapping checks the request body), refuses a plan made at another sheet version, refuses a contact column, refuses a preview while it is off and then reads the preview rows, which only fixture/preview serves.
func testToolsAndPreview(t *testing.T, px *harness.Proxy) {
	px.Load(t, fx.Path("fixture/tools"), nil)
	binary := buildPlugin(t)
	const sheet, row = "4583173393803140", "2361756178769796"
	config := map[string]any{"token": token, "tools": map[string]any{"sheets": []string{sheet}}}
	params := map[string]any{"sheet_id": sheet, "row_id": row, "column_id": "1002", "value": "Done"}

	denied := call(t, px, binary, map[string]any{"token": token, "tools": map[string]any{"sheets": []string{"6141831453927300"}}}, "plan", toolRequest("update_cell", params, ""), nil)
	if denied.Code != "PermissionDenied" {
		t.Errorf("update_cell outside tools.sheets answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	plan := call(t, px, binary, config, "plan", toolRequest("update_cell", params, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning update_cell: %s", plan.Error)
	}
	if plan.Plan.Target != "cell/"+sheet+"/"+row+"/1002" {
		t.Errorf("plan target %q, want the cell", plan.Plan.Target)
	}
	if string(plan.Plan.Before) != `{"value":"In progress"}` || plan.Plan.Precondition != "version:57" {
		t.Errorf("plan before %s at %s, want the current value at the row's sheet version", plan.Plan.Before, plan.Plan.Precondition)
	}
	contact := call(t, px, binary, config, "plan", toolRequest("update_cell", map[string]any{"sheet_id": sheet, "row_id": row, "column_id": "1003", "value": "someone@example.com"}, ""), nil)
	if contact.Code != "FailedPrecondition" {
		t.Errorf("update_cell on a contact column answered %q (%s), want FailedPrecondition", contact.Code, contact.Error)
	}
	stale := call(t, px, binary, config, "execute", toolRequest("update_cell", params, "version:56"), nil)
	if stale.Code != "FailedPrecondition" {
		t.Errorf("update_cell on a stale plan answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	done := call(t, px, binary, config, "execute", toolRequest("update_cell", params, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("update_cell: %s", done.Error)
	}
	if string(done.Result.After) != `{"value":"Done"}` {
		t.Errorf("update_cell after %s, want the new value", done.Result.After)
	}
	if u := done.Result.Undo; u == nil || u.Tool != "update_cell" || u.Params["value"] != "In progress" || u.Params["column_id"] != "1002" {
		t.Errorf("update_cell undo %+v, want the previous value restored", done.Result.Undo)
	}
	raw, _ := json.Marshal(done)
	for _, trap := range []string{"e2e-trap@private.example", "E2E-TRAP-CONTACT", "E2E-TRAP-DISCUSSION"} {
		if strings.Contains(string(raw), trap) {
			t.Errorf("the tool result carries %q: %s", trap, raw)
		}
	}

	asset := map[string]any{"name": "Project tracker", "type": "Sheet", "metadata": map[string]any{"sheet_id": sheet}}
	off := call(t, px, binary, map[string]any{"token": token}, "preview", nil, asset)
	if off.Code != "FailedPrecondition" {
		t.Errorf("a preview while it is off answered %q (%s), want FailedPrecondition", off.Code, off.Error)
	}
	px.RequireAllMatched(t, host)

	px.Load(t, fx.Path("fixture/preview"), nil)
	preview := call(t, px, binary, map[string]any{"token": token, "enable_preview": true}, "preview", nil, asset)
	if preview.Error != "" {
		t.Fatalf("preview: %s", preview.Error)
	}
	if got := strings.Join(preview.Columns, ","); got != "Task Name,Status,Due,Done,Escalate to" {
		t.Errorf("preview columns %s, want the sheet's columns without contact, created-by and multi-contact columns", got)
	}
	if len(preview.Rows) != 2 {
		t.Fatalf("preview returned %d rows, want 2", len(preview.Rows))
	}
	if preview.Rows[0][0] != "Ship the runbook" || preview.Rows[0][1] != "In progress" || preview.Rows[0][3] != "false" {
		t.Errorf("preview row 1 %v, want the cell text", preview.Rows[0])
	}
	if preview.Rows[1][2] != "03/01/26" || preview.Rows[1][3] != "true" {
		t.Errorf("preview row 2 %v, want the display value of the date and the checkbox", preview.Rows[1])
	}
	raw, _ = json.Marshal(preview.Rows)
	for _, trap := range []string{"e2e-trap@private.example", "E2E-TRAP-CONTACT", "E2E-TRAP-DISCUSSION"} {
		if strings.Contains(string(raw), trap) {
			t.Errorf("the preview carries %q: %s", trap, raw)
		}
	}
	px.RequireAllMatched(t, host)
}
