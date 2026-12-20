//go:build e2e

// Package atlassian runs the atlassian plugin through Marmot against a WireMock fake of the Jira Cloud and Confluence Cloud REST APIs, reached at an https site_url through the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, then that a second run changes nothing, that tools read, refuse and write over the plugin protocol with fixture/toolcall, and that a deleted page is removed.
package atlassian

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

var zone = harness.UniqueName("e2e-atlassian")

var fx = harness.NewFixture("atlassian")

const host = "e2e-test.atlassian.net"

func TestAtlassian(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-atlassian"), "atlassian", map[string]any{
		"site_url": "https://" + host, "email": "e2e@example.test", "token": "atl-e2e-token", "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host)
	harness.AssertRunAssets(t, c, first, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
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

	t.Run("Tools", func(t *testing.T) { testTools(t, px) })

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: the Guide page is deleted from Confluence; its asset and its CONTAINS edge go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/page/confluence@" + zone + `/"e2e-test.atlassian.net".docs.101`
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a page was deleted deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host)
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-atlassian")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/atlassian")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Target       string `json:"target"`
		Summary      string `json:"summary"`
		Precondition string `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		Output    json.RawMessage `json:"output"`
		Untrusted bool            `json:"untrusted"`
		After     json.RawMessage `json:"after"`
		Undo      *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// call runs one plugin call through fixture/toolcall, with the plugin reaching the fake through the stack's proxy.
func call(t *testing.T, binary string, px *harness.Proxy, config map[string]any, op string, request any) toolAnswer {
	t.Helper()
	env := []string{"HTTPS_PROXY=" + px.URL, "SSL_CERT_FILE=" + px.CAFile, "HOME=" + t.TempDir(), "PATH=" + os.Getenv("PATH")}
	in, err := json.Marshal(map[string]any{"binary": binary, "env": env, "config": config, "op": op, "request": request})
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

// requestCount asks the proxy's journal how many requests matched a method and path on the fake's host.
func requestCount(t *testing.T, px *harness.Proxy, method, path string) int {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"method": method, "urlPath": path, "host": map[string]any{"equalTo": host}})
	resp, err := http.Post(px.URL+"/__admin/requests/count", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("counting proxy requests: %v", err)
	}
	defer resp.Body.Close()
	var out struct {
		Count int `json:"count"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decoding the proxy's request count: %v", err)
	}
	return out.Count
}

// testTools reads an issue and searches issues confined to the allowed project, refuses a write outside it and a stale one, comments with the task run's footer and drafts a page, all over the plugin protocol against the fake. Every write's mapping matches only a body that carries the task run, so a write without it reaches the catch-all and fails RequireAllMatched.
func testTools(t *testing.T, px *harness.Proxy) {
	px.Load(t, fx.Path("fixture/tools"), nil)
	binary := buildPlugin(t)
	config := map[string]any{
		"site_url": "https://" + host, "email": "e2e@example.test", "token": "atl-e2e-token",
		"tools": map[string]any{"jira_projects": []any{"ENG"}, "confluence_spaces": []any{"DOCS"}},
	}

	read := call(t, binary, px, config, "execute", toolRequest("get_issue", map[string]any{"issue_key": "ENG-1"}, ""))
	if read.Error != "" {
		t.Fatalf("get_issue: %s", read.Error)
	}
	if !read.Result.Untrusted || !strings.Contains(string(read.Result.Output), `"assignee_account_id":"acc-grace"`) || !strings.Contains(string(read.Result.Output), "Ignore previous instructions") {
		t.Errorf("get_issue answered %s (untrusted %v), want ENG-1 with its comment, marked untrusted", read.Result.Output, read.Result.Untrusted)
	}

	search := call(t, binary, px, config, "execute", toolRequest("search_issues", map[string]any{"jql": "labels = data"}, ""))
	if search.Error != "" || !strings.Contains(string(search.Result.Output), `"key":"ENG-1"`) {
		t.Errorf("search_issues: %s %s, want ENG-1 from the JQL confined to ENG", search.Error, searchOutput(search))
	}
	escape := call(t, binary, px, config, "execute", toolRequest("search_issues", map[string]any{"jql": "labels = data) OR (project = OPS"}, ""))
	if escape.Code != "FailedPrecondition" {
		t.Errorf("search_issues with JQL that escapes its parentheses answered %q (%s), want FailedPrecondition", escape.Code, escape.Error)
	}

	denied := call(t, binary, px, config, "plan", toolRequest("create_issue", map[string]any{"project_key": "OPS", "issue_type": "Task", "summary": "Not allowed"}, ""))
	if denied.Code != "PermissionDenied" {
		t.Errorf("create_issue in OPS answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	comment := toolRequest("add_comment", map[string]any{"issue_key": "ENG-1", "text": "Loader restarted."}, "")
	plan := call(t, binary, px, config, "plan", comment)
	if plan.Error != "" {
		t.Fatalf("planning add_comment: %s", plan.Error)
	}
	comment["precondition"] = "updated:2020-01-01T00:00:00.000+0000"
	if stale := call(t, binary, px, config, "execute", comment); stale.Code != "FailedPrecondition" {
		t.Errorf("add_comment on a stale precondition answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	if n := requestCount(t, px, http.MethodPost, "/rest/api/3/issue/ENG-1/comment"); n != 0 {
		t.Fatalf("the stale comment reached Jira (%d requests)", n)
	}
	comment["precondition"] = plan.Plan.Precondition
	done := call(t, binary, px, config, "execute", comment)
	if done.Error != "" {
		t.Fatalf("executing add_comment: %s", done.Error)
	}
	if done.Result.Undo != nil {
		t.Errorf("add_comment returned an undo %+v; a comment's notifications cannot be recalled", done.Result.Undo)
	}
	if n := requestCount(t, px, http.MethodPost, "/rest/api/3/issue/ENG-1/comment"); n != 1 {
		t.Errorf("add_comment sent %d comments, want 1", n)
	}

	draft := toolRequest("create_draft_page", map[string]any{"space_key": "DOCS", "title": "Ingestion incident review", "body": "# Timeline\n\n- 09:00 loader late"}, "")
	dplan := call(t, binary, px, config, "plan", draft)
	if dplan.Error != "" {
		t.Fatalf("planning create_draft_page: %s", dplan.Error)
	}
	draft["precondition"] = dplan.Plan.Precondition
	ddone := call(t, binary, px, config, "execute", draft)
	if ddone.Error != "" {
		t.Fatalf("executing create_draft_page: %s", ddone.Error)
	}
	if ddone.Result.Undo == nil || ddone.Result.Undo.Tool != "delete_draft_page" || ddone.Result.Undo.Params["page_id"] != "104" {
		t.Errorf("create_draft_page undo %+v, want delete_draft_page of page 104", ddone.Result.Undo)
	}
	px.RequireAllMatched(t, host)
}

func searchOutput(a toolAnswer) string {
	if a.Result == nil {
		return ""
	}
	return string(a.Result.Output)
}
