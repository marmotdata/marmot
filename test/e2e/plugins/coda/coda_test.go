//go:build e2e

// Package coda runs the coda plugin through Marmot against a WireMock fake of the Coda API v1, built from Coda's published OpenAPI description and reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, that one page carries the Markdown exported from Coda with email addresses removed, that discovery never reads a row (the fixture maps no row endpoint for it) and that no owner email, author, formula or row value reaches the catalog, that a second run changes nothing, that update_row and add_row plan and execute and report success only once Coda's mutation status says completed, and that a preview reads rows only when it is called over the plugin protocol with fixture/toolcall, that a run with Coda unreachable withdraws nothing, that a page Coda stops listing is removed and that a doc shared with a few people alone is left out, one shared so later included.
package coda

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-coda")

var fx = harness.NewFixture("coda")

const (
	host  = "coda.io"
	token = "e2e-coda-token"
)

// traps are values the fixture puts in owners, authors, formulas, page text and rows; none may reach the catalog.
var traps = []string{"e2e-trap-owner@private.example", "E2E-TRAP-AUTHOR", "e2e-trap-author@private.example", "E2E-TRAP-FORMULA", "E2E-TRAP-DEFAULT", "e2e-trap-mention@private.example", "e2e-trap-help@private.example", "e2e-trap-row@private.example", "E2E-TRAP-ROWNAME", "E2E-TRAP-LIMITED", "org-e2e-trap"}

func TestCoda(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-coda"), "coda", map[string]any{
		"token": token, "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 3*time.Minute)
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

	// Three canvas pages carry text; the embedded page has none.
	if first.DocumentationAdded != 3 {
		t.Errorf("first run added documentation to %d assets, want 3", first.DocumentationAdded)
	}
	welcome := "mrn://asset/page/coda@" + zone + "/e2edoca1.canvas-e2ewelcome"
	assertWelcomeText(t, c, welcome)
	status := "mrn://asset/page/coda@" + zone + "/e2edoca1.canvas-e2estatus"
	if r := c.Do(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(status), nil); r.Status != http.StatusNotFound {
		t.Errorf("%s has documentation (status %d), want none: %s", status, r.Status, r.Body)
	}
	assertNoTraps(t, c, want, welcome)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 || again.DocumentationAdded != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d, documentation added %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated, again.DocumentationAdded)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)
	assertWelcomeText(t, c, welcome)

	t.Run("ToolsAndPreview", func(t *testing.T) { testToolsAndPreview(t, px) })

	// Source down: with Coda unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Team handbook stops listing the Status page; it goes with its CONTAINS edge, and its doc stays.
	px.Load(t, fx.Path("fixture/remove"), nil)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a page disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(status), status)
	px.RequireAllMatched(t, host)

	// Limiting: Sales tracker is shared with a person and a group alone, so it goes with its page, its table and its folder, which holds nothing else.
	px.Load(t, fx.Path("fixture/limit"), nil)
	of := "@" + zone + "/"
	gone := []string{status, "mrn://asset/doc/coda" + of + "e2edocb2", "mrn://asset/page/coda" + of + "e2edocb2.canvas-e2epipe", "mrn://asset/table/coda" + of + "e2edocb2.grid-e2edeals", "mrn://asset/folder/coda" + of + "fl-e2esales"}
	fourth := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if fourth.AssetsDeleted != 4 {
		t.Errorf("run after a doc was limited deleted %d assets, want 4", fourth.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
	px.RequireAllMatched(t, host)
}

// assertWelcomeText reads the documentation Marmot stored for the Welcome page and checks it is the Markdown Coda exported, with its email addresses removed.
func assertWelcomeText(t *testing.T, c *harness.Client, mrn string) {
	t.Helper()
	var docs []struct {
		Source  string `json:"source"`
		Content string `json:"content"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(mrn), nil, http.StatusOK, &docs)
	if len(docs) != 1 {
		t.Fatalf("%s has %d documents, want 1: %+v", mrn, len(docs), docs)
	}
	if !strings.HasPrefix(docs[0].Source, "run:") {
		t.Errorf("%s's document has source %q, want a pipeline run's source", mrn, docs[0].Source)
	}
	want := "# Welcome\n\nThis handbook explains how the data team works.\n\nAsk Ada or write to [email removed].\n"
	if docs[0].Content != want {
		t.Errorf("%s's document is %q, want %q", mrn, docs[0].Content, want)
	}
}

// assertNoTraps reads every expected asset as Marmot serves it, and the Welcome page's documentation, and fails on any trap value.
func assertNoTraps(t *testing.T, c *harness.Client, want *harness.Expected, welcome string) {
	t.Helper()
	bodies := map[string]string{}
	for _, a := range want.Assets {
		id := c.Resolve(t, a.MRN)
		if id == "" {
			continue
		}
		r := c.Do(t, http.MethodGet, "/api/v1/assets/"+id, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("reading asset %s: status %d", a.MRN, r.Status)
		}
		bodies[a.MRN] = string(r.Body)
	}
	r := c.Do(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(welcome), nil)
	bodies[welcome+" documentation"] = string(r.Body)
	for what, body := range bodies {
		for _, trap := range traps {
			if strings.Contains(body, trap) {
				t.Errorf("%s carries %q, which the plugin must never catalogue", what, trap)
			}
		}
	}
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-coda")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/coda")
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

// testToolsAndPreview refuses a change outside tools.docs, plans and executes update_row and add_row against the fake (whose mappings check each request body and whose mutation status for the update answers not completed on its first poll), refuses a stale plan and a forged receipt, refuses a preview while it is off and then reads the preview rows, which only fixture/preview serves.
func testToolsAndPreview(t *testing.T, px *harness.Proxy) {
	px.Load(t, fx.Path("fixture/tools"), nil)
	resetScenario(t, px, "coda-mutation-update")
	binary := buildPlugin(t)
	config := map[string]any{"token": token, "tools": map[string]any{"docs": []string{"E2eDocA1"}}}
	params := map[string]any{"doc_id": "E2eDocA1", "table_id": "grid-E2eProj", "row_id": "i-E2eRow1", "cells": "Status=Active"}

	denied := call(t, px, binary, map[string]any{"token": token, "tools": map[string]any{"docs": []string{"E2eDocB2"}}}, "plan", toolRequest("update_row", params, ""), nil)
	if denied.Code != "PermissionDenied" {
		t.Errorf("update_row outside tools.docs answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	plan := call(t, px, binary, config, "plan", toolRequest("update_row", params, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning update_row: %s", plan.Error)
	}
	if plan.Plan.Target != "row/E2eDocA1/grid-E2eProj/i-E2eRow1" {
		t.Errorf("plan target %q, want row/E2eDocA1/grid-E2eProj/i-E2eRow1", plan.Plan.Target)
	}
	if string(plan.Plan.Before) != `{"cells":{"Status":"Planned"}}` {
		t.Errorf("plan before %s, want the current status only", plan.Plan.Before)
	}
	stale := call(t, px, binary, config, "execute", toolRequest("update_row", params, "row:00000000000000000000000000000000"), nil)
	if stale.Code != "FailedPrecondition" {
		t.Errorf("update_row on a stale plan answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	done := call(t, px, binary, config, "execute", toolRequest("update_row", params, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("update_row: %s", done.Error)
	}
	if string(done.Result.After) != `{"cells":{"Status":"Active"}}` {
		t.Errorf("update_row after %s, want the new status", done.Result.After)
	}
	if u := done.Result.Undo; u == nil || u.Tool != "update_row" || u.Params["cells"] != "c-E2ePStatus=Planned" || u.Params["row_id"] != "i-E2eRow1" {
		t.Errorf("update_row undo %+v, want the previous status restored", done.Result.Undo)
	}

	addParams := map[string]any{"doc_id": "E2eDocA1", "table_id": "grid-E2eProj", "cells": "Name=Launch\nStatus=Planned"}
	addPlan := call(t, px, binary, config, "plan", toolRequest("add_row", addParams, ""), nil)
	if addPlan.Error != "" {
		t.Fatalf("planning add_row: %s", addPlan.Error)
	}
	added := call(t, px, binary, config, "execute", toolRequest("add_row", addParams, addPlan.Plan.Precondition), nil)
	if added.Error != "" {
		t.Fatalf("add_row: %s", added.Error)
	}
	u := added.Result.Undo
	if u == nil || u.Tool != "delete_row" || u.Params["row_id"] != "i-E2eNew1" {
		t.Fatalf("add_row undo %+v, want delete_row of i-E2eNew1 with a receipt", added.Result.Undo)
	}
	receipt, _ := u.Params["receipt"].(string)
	if len(receipt) != 32 {
		t.Errorf("add_row undo receipt %q, want 32 hex characters", receipt)
	}
	forged := map[string]any{"doc_id": "E2eDocA1", "table_id": "grid-E2eProj", "row_id": "i-E2eRow1", "receipt": receipt}
	if f := call(t, px, binary, config, "plan", toolRequest("delete_row", forged, ""), nil); f.Code != "PermissionDenied" {
		t.Errorf("delete_row with another row's receipt answered %q (%s), want PermissionDenied", f.Code, f.Error)
	}
	assertMutationPolls(t, px)

	asset := map[string]any{"name": "Projects", "type": "Table", "metadata": map[string]any{"doc_id": "E2eDocA1", "table_id": "grid-E2eProj"}}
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
	if got := strings.Join(preview.Columns, ","); got != "Name,Status,Team,Open tasks,Budget" {
		t.Errorf("preview columns %s, want the table's columns without the email column", got)
	}
	if len(preview.Rows) != 2 {
		t.Fatalf("preview returned %d rows, want 2", len(preview.Rows))
	}
	if preview.Rows[0][0] != "Migration" || preview.Rows[0][1] != "Planned" || preview.Rows[0][4] != 1200.5 {
		t.Errorf("preview row 1 %v, want the simple values", preview.Rows[0])
	}
	raw, _ := json.Marshal(preview.Rows)
	if strings.Contains(string(raw), "e2e-trap-row@private.example") {
		t.Errorf("the preview carries the email column: %s", raw)
	}
	px.RequireAllMatched(t, host)
}

// resetScenario puts a WireMock scenario back in its first state, so a run cut short earlier cannot leave the mutation status already completed.
func resetScenario(t *testing.T, px *harness.Proxy, name string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, px.URL+"/__admin/scenarios/"+name+"/state", strings.NewReader(`{"state":"Started"}`))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("resetting scenario %s: %v", name, err)
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		t.Fatalf("resetting scenario %s: status %d", name, resp.StatusCode)
	}
}

// assertMutationPolls checks from the proxy's journal that the update's status was polled until it said completed: twice, since its first answer is not completed.
func assertMutationPolls(t *testing.T, px *harness.Proxy) {
	t.Helper()
	var out struct {
		Requests []struct {
			Request struct {
				URL string `json:"url"`
			} `json:"request"`
		} `json:"requests"`
	}
	resp, err := http.Get(px.URL + "/__admin/requests?limit=500")
	if err != nil {
		t.Fatalf("reading the proxy journal: %v", err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decoding the proxy journal: %v", err)
	}
	n := 0
	for _, r := range out.Requests {
		if r.Request.URL == "/apis/v1/mutationStatus/e2e-req-update" {
			n++
		}
	}
	if n < 2 {
		t.Errorf("the update's mutation status was polled %d times, want at least 2 (it answers not completed first)", n)
	}
}
