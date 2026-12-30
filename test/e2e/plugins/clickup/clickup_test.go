//go:build e2e

// Package clickup runs the clickup plugin through Marmot against a WireMock fake of the ClickUp REST API v2, built from ClickUp's published OpenAPI reference and reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, that discovery never reads a task (the fixture maps no task endpoint, so a read would hit the proxy's catch-all) and that no member, email address or task value reaches the catalog, that a second run changes nothing, that the status tool plans and executes and a preview reads tasks only when it is called over the plugin protocol with fixture/toolcall, that a run with ClickUp unreachable withdraws nothing and that a list ClickUp stops listing is removed, as are a space and a folder that become private.
package clickup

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

var zone = harness.UniqueName("e2e-clickup")

var fx = harness.NewFixture("clickup")

const (
	host  = "api.clickup.com"
	token = "pk_e2e_clickup_token"
)

// traps are values the fixture puts only in members and tasks; none may reach the catalog.
var traps = []string{"E2E-TRAP-MEMBER", "E2E-TRAP-TASK", "E2E-TRAP-TEXT", "E2E-TRAP-BODY", "e2e-trap@private.example", "Ada Lovelace", "ada@acme.example"}

func TestClickUp(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-clickup"), "clickup", map[string]any{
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

	// Source down: with ClickUp unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Budgets leaves the folderless lists of Finance; it goes, and its space stays.
	px.Load(t, fx.Path("fixture/remove"), nil)
	board := "mrn://asset/list/clickup@" + zone + "/4005"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a list disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(board), board)
	px.RequireAllMatched(t, host)

	// Limits: the space Finance and the folder Pipelines become private, so they go with all they hold.
	px.Load(t, fx.Path("fixture/limit"), nil)
	gone := []string{board}
	for _, id := range []string{"space/clickup@" + zone + "/90011", "folder/clickup@" + zone + "/300", "folder/clickup@" + zone + "/302", "list/clickup@" + zone + "/4001", "list/clickup@" + zone + "/4004"} {
		gone = append(gone, "mrn://asset/"+id)
	}
	fourth := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if fourth.AssetsDeleted != 5 {
		t.Errorf("run after a space and a folder became private deleted %d assets, want 5", fourth.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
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
				t.Errorf("asset %s carries %q, which neither discovery nor members may bring in", a.MRN, trap)
			}
		}
	}
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-clickup")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/clickup")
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

// testToolsAndPreview refuses a change outside tools.lists, plans and executes change_task_status against the fake (whose mapping checks the request body), refuses a stale plan, refuses a preview while it is off and then reads the preview tasks, which only fixture/preview serves.
func testToolsAndPreview(t *testing.T, px *harness.Proxy) {
	px.Load(t, fx.Path("fixture/tools"), nil)
	binary := buildPlugin(t)
	config := map[string]any{"token": token, "tools": map[string]any{"lists": []string{"4001"}}}
	params := map[string]any{"task_id": "abc123", "status": "in progress"}

	denied := call(t, px, binary, map[string]any{"token": token, "tools": map[string]any{"lists": []string{"4003"}}}, "plan", toolRequest("change_task_status", params, ""), nil)
	if denied.Code != "PermissionDenied" {
		t.Errorf("change_task_status outside tools.lists answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	plan := call(t, px, binary, config, "plan", toolRequest("change_task_status", params, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning change_task_status: %s", plan.Error)
	}
	if plan.Plan.Target != "task/abc123" {
		t.Errorf("plan target %q, want task/abc123", plan.Plan.Target)
	}
	if string(plan.Plan.Before) != `{"status":"to do"}` {
		t.Errorf("plan before %s, want the current status", plan.Plan.Before)
	}
	stale := call(t, px, binary, config, "execute", toolRequest("change_task_status", params, "status:00000000000000000000000000000000"), nil)
	if stale.Code != "FailedPrecondition" {
		t.Errorf("change_task_status on a stale plan answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	done := call(t, px, binary, config, "execute", toolRequest("change_task_status", params, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("change_task_status: %s", done.Error)
	}
	if string(done.Result.After) != `{"status":"in progress"}` {
		t.Errorf("change_task_status after %s, want the new status", done.Result.After)
	}
	if u := done.Result.Undo; u == nil || u.Tool != "change_task_status" || u.Params["status"] != "to do" || u.Params["task_id"] != "abc123" {
		t.Errorf("change_task_status undo %+v, want the previous status restored", done.Result.Undo)
	}

	asset := map[string]any{"name": "Incidents", "type": "List", "metadata": map[string]any{"list_id": "4001", "space_id": "90010"}}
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
	if got := strings.Join(preview.Columns, ","); got != "Name,Status,Severity,Root cause" {
		t.Errorf("preview columns %s, want Name, Status and the list's fields without people, email and relationship fields", got)
	}
	if len(preview.Rows) != 2 {
		t.Fatalf("preview returned %d rows, want 2", len(preview.Rows))
	}
	if preview.Rows[0][2] != "High" || preview.Rows[0][3] != "Disk full" {
		t.Errorf("preview row 1 %v, want the drop-down option name and the text", preview.Rows[0])
	}
	if s, _ := preview.Rows[1][0].(string); !strings.HasPrefix(s, "E2E-TRAP-TASK") {
		t.Errorf("preview row 2 name %v, want the task the preview alone may read", preview.Rows[1][0])
	}
	raw, _ := json.Marshal(preview.Rows)
	for _, trap := range []string{"e2e-trap@private.example", "E2E-TRAP-MEMBER", "E2E-TRAP-BODY"} {
		if strings.Contains(string(raw), trap) {
			t.Errorf("the preview carries %q: %s", trap, raw)
		}
	}
	px.RequireAllMatched(t, host)
}
