//go:build e2e

// Package trello runs the trello plugin through Marmot against a WireMock fake of the Trello REST API v1, built from Atlassian's published Trello OpenAPI document and reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, that discovery never reads a card (the fixture maps no card or action request, so a read would hit the proxy's catch-all) and that no member email, username or card description reaches the catalog, that a second run changes nothing, that create_card and its undo plan and execute and a preview reads cards only when it is called over the plugin protocol with fixture/toolcall, that a run with Trello unreachable withdraws nothing and that a board Trello stops listing is removed.
package trello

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

var zone = harness.UniqueName("e2e-trello")

var fx = harness.NewFixture("trello")

const (
	host    = "api.trello.com"
	key     = "e2e-trello-key"
	token   = "e2e-trello-token"
	board   = "6e2e00000000000000000001"
	triage  = "7e2e00000000000000000001"
	newCard = "ae2e00000000000000000009"
)

// traps are values the fixture puts only in member answers it must drop and in cards; none may reach the catalog.
var traps = []string{"e2e-trap@private.example", "e2etrap", "E2E-TRAP-DESC", "7946 0000", "Orders load failed"}

func TestTrello(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-trello"), "trello", map[string]any{
		"api_key": key, "token": token, "include_members": true, "zone": zone, "tags": []string{"e2e"},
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

	// Source down: with Trello unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Campaign calendar leaves Marketing's board list; it goes, and its workspace stays.
	px.Load(t, fx.Path("fixture/remove"), nil)
	removed := "mrn://asset/board/trello@" + zone + "/6e2e00000000000000000003"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a board disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(removed), removed)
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
				t.Errorf("asset %s carries %q, which discovery must never keep", a.MRN, trap)
			}
		}
	}
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-trello")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/trello")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Target       string          `json:"target"`
		Summary      string          `json:"summary"`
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

// testToolsAndPreview refuses a change outside tools.boards, plans and executes create_card against the fake (whose mapping checks the query the card is created with), refuses a stale plan, runs the undo it returned, which archives the card with its receipt, refuses a preview while it is off and then reads the preview cards, which only fixture/preview serves.
func testToolsAndPreview(t *testing.T, px *harness.Proxy) {
	px.Load(t, fx.Path("fixture/tools"), nil)
	binary := buildPlugin(t)
	creds := map[string]any{"api_key": key, "token": token}
	config := map[string]any{"api_key": key, "token": token, "tools": map[string]any{"boards": []string{board}}}
	params := map[string]any{"board_id": board, "list_id": triage, "name": "Backfill orders"}

	denied := call(t, px, binary, map[string]any{"api_key": key, "token": token, "tools": map[string]any{"boards": []string{"6e2e00000000000000000003"}}}, "plan", toolRequest("create_card", params, ""), nil)
	if denied.Code != "PermissionDenied" {
		t.Errorf("create_card outside tools.boards answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	plan := call(t, px, binary, config, "plan", toolRequest("create_card", params, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning create_card: %s", plan.Error)
	}
	if plan.Plan.Target != "board/"+board {
		t.Errorf("plan target %q, want board/%s", plan.Plan.Target, board)
	}
	if plan.Plan.Summary != `Create card "Backfill orders" in list "Triage" of board "Pipeline incidents"` {
		t.Errorf("plan summary %q", plan.Plan.Summary)
	}
	stale := call(t, px, binary, config, "execute", toolRequest("create_card", params, "list:00000000000000000000000000000000"), nil)
	if stale.Code != "FailedPrecondition" {
		t.Errorf("create_card on a stale plan answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	done := call(t, px, binary, config, "execute", toolRequest("create_card", params, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("create_card: %s", done.Error)
	}
	u := done.Result.Undo
	if u == nil || u.Tool != "archive_card" || u.Params["card_id"] != newCard {
		t.Fatalf("create_card undo %+v, want archive_card of the new card", u)
	}
	if r, _ := u.Params["receipt"].(string); len(r) != 32 {
		t.Errorf("create_card undo receipt %v, want 32 hex characters", u.Params["receipt"])
	}

	forged := call(t, px, binary, config, "plan", toolRequest("archive_card", map[string]any{"card_id": newCard, "receipt": "00000000000000000000000000000000"}, ""), nil)
	if forged.Code != "PermissionDenied" {
		t.Errorf("archive_card with a forged receipt answered %q (%s), want PermissionDenied", forged.Code, forged.Error)
	}
	undoPlan := call(t, px, binary, config, "plan", toolRequest(u.Tool, u.Params, ""), nil)
	if undoPlan.Error != "" {
		t.Fatalf("planning the undo: %s", undoPlan.Error)
	}
	undone := call(t, px, binary, config, "execute", toolRequest(u.Tool, u.Params, undoPlan.Plan.Precondition), nil)
	if undone.Error != "" {
		t.Fatalf("archive_card: %s", undone.Error)
	}
	if string(undone.Result.After) != `{"closed":true}` {
		t.Errorf("archive_card after %s, want the card closed", undone.Result.After)
	}

	asset := map[string]any{"name": "Pipeline incidents", "type": "Board", "metadata": map[string]any{"board_id": board}}
	off := call(t, px, binary, creds, "preview", nil, asset)
	if off.Code != "FailedPrecondition" {
		t.Errorf("a preview while it is off answered %q (%s), want FailedPrecondition", off.Code, off.Error)
	}
	px.RequireAllMatched(t, host)

	px.Load(t, fx.Path("fixture/preview"), nil)
	preview := call(t, px, binary, map[string]any{"api_key": key, "token": token, "enable_preview": true}, "preview", nil, asset)
	if preview.Error != "" {
		t.Fatalf("preview: %s", preview.Error)
	}
	if got := strings.Join(preview.Columns, ","); got != "Name,List,Labels,Due,Priority,Severity" {
		t.Errorf("preview columns %s, want the card fields and the board's custom fields in order", got)
	}
	if len(preview.Rows) != 2 {
		t.Fatalf("preview returned %d rows, want 2", len(preview.Rows))
	}
	wantRow := []any{"Orders load failed", "Open", "Bug, green", "2026-12-24T12:00:00.000Z", "High", "2"}
	for i, v := range wantRow {
		if preview.Rows[0][i] != v {
			t.Errorf("preview row 1 column %s is %v, want %v", preview.Columns[i], preview.Rows[0][i], v)
		}
	}
	if preview.Rows[1][1] != "Won't fix" {
		t.Errorf("preview row 2 list %v, want the closed list's name", preview.Rows[1][1])
	}
	raw, _ := json.Marshal(preview.Rows)
	for _, trap := range []string{"E2E-TRAP-DESC", "7946 0000", "c2e200000000000000000001"} {
		if strings.Contains(string(raw), trap) {
			t.Errorf("the preview carries %q: %s", trap, raw)
		}
	}
	px.RequireAllMatched(t, host)
}
