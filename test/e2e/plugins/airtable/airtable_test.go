//go:build e2e

// Package airtable runs the airtable plugin through Marmot against a WireMock fake of the Airtable Web API, hand-written from Airtable's published API reference and reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, that discovery never reads a record (the fixture maps no records URL, so a read would hit the proxy's catch-all) and that no record value reaches the catalog, that a second run changes nothing, that a description tool plans and executes and a preview reads records only when it is called over the plugin protocol with fixture/toolcall, that a run with Airtable unreachable withdraws nothing and that a table Airtable stops listing is removed with its view.
package airtable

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

var zone = harness.UniqueName("e2e-airtable")

var fx = harness.NewFixture("airtable")

const (
	host    = "api.airtable.com"
	token   = "e2e-airtable-token"
	baseOps = "appE2eOps00000000"
	baseCRM = "appE2eSales000000"
	tblProj = "tblE2eProjects000"
	fldName = "fldE2ePName000000"
)

// traps are values the fixture puts only in records; none may reach the catalog.
var traps = []string{"e2e-trap@private.example", "E2E-TRAP-RECORD"}

func TestAirtable(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-airtable"), "airtable", map[string]any{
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

	// Source down: with Airtable unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Vendors leaves the Operations schema; it goes with its view.
	px.Load(t, fx.Path("fixture/remove"), nil)
	table := "mrn://asset/table/airtable@" + zone + "/appe2eops00000000.tble2evendors0000"
	view := "mrn://asset/view/airtable@" + zone + "/appe2eops00000000.tble2evendors0000.viwe2evgrid000000"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 2 {
		t.Errorf("run after a table disappeared deleted %d assets, want 2", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(table, view), table, view)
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
				t.Errorf("asset %s carries %q, which only a preview may read", a.MRN, trap)
			}
		}
	}
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-airtable")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/airtable")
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

// testToolsAndPreview refuses a change outside tools.bases, plans and executes set_field_description against the fake (whose mapping checks the PATCH body), refuses a stale plan, refuses a preview while it is off and then reads the preview records, which only fixture/preview serves.
func testToolsAndPreview(t *testing.T, px *harness.Proxy) {
	px.Load(t, fx.Path("fixture/tools"), nil)
	binary := buildPlugin(t)
	config := map[string]any{"token": token, "tools": map[string]any{"bases": []string{baseOps}}}
	params := map[string]any{"base_id": baseOps, "table_id": tblProj, "field_id": fldName, "description": "The client-facing project name."}

	denied := call(t, px, binary, map[string]any{"token": token, "tools": map[string]any{"bases": []string{baseCRM}}}, "plan", toolRequest("set_field_description", params, ""), nil)
	if denied.Code != "PermissionDenied" {
		t.Errorf("set_field_description outside tools.bases answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	plan := call(t, px, binary, config, "plan", toolRequest("set_field_description", params, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning set_field_description: %s", plan.Error)
	}
	if want := "field/" + baseOps + "/" + tblProj + "/" + fldName; plan.Plan.Target != want {
		t.Errorf("plan target %q, want %q", plan.Plan.Target, want)
	}
	if string(plan.Plan.Before) != `{"description":"Project name"}` {
		t.Errorf("plan before %s, want the current description", plan.Plan.Before)
	}
	stale := call(t, px, binary, config, "execute", toolRequest("set_field_description", params, "description:00000000000000000000000000000000"), nil)
	if stale.Code != "FailedPrecondition" {
		t.Errorf("set_field_description on a stale plan answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	done := call(t, px, binary, config, "execute", toolRequest("set_field_description", params, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("set_field_description: %s", done.Error)
	}
	if string(done.Result.After) != `{"description":"The client-facing project name."}` {
		t.Errorf("set_field_description after %s, want the new description", done.Result.After)
	}
	if u := done.Result.Undo; u == nil || u.Tool != "set_field_description" || u.Params["description"] != "Project name" || u.Params["field_id"] != fldName {
		t.Errorf("set_field_description undo %+v, want the previous description restored", done.Result.Undo)
	}

	asset := map[string]any{"name": "Projects", "type": "Table", "metadata": map[string]any{"base_id": baseOps, "table_id": tblProj}}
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
	if got := strings.Join(preview.Columns, ","); got != "Name,Status,Tasks,Hours,Owner,Is done,Client" {
		t.Errorf("preview columns %s, want the Projects fields in order", got)
	}
	if len(preview.Rows) != 2 {
		t.Fatalf("preview returned %d rows, want 2", len(preview.Rows))
	}
	if preview.Rows[0][4] != "Ada Lovelace" {
		t.Errorf("preview owner %v, want the collaborator's name only", preview.Rows[0][4])
	}
	if s, _ := preview.Rows[1][0].(string); !strings.HasPrefix(s, "E2E-TRAP-RECORD") {
		t.Errorf("preview row 2 name %v, want the record the preview alone may read", preview.Rows[1][0])
	}
	raw, _ := json.Marshal(preview.Rows)
	if strings.Contains(string(raw), "e2e-trap@private.example") {
		t.Errorf("the preview carries a collaborator's email: %s", raw)
	}
	px.RequireAllMatched(t, host)
}
