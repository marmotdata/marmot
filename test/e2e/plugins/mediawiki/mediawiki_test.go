//go:build e2e

// Package mediawiki tests the mediawiki plugin against a real MediaWiki on SQLite, seeded with fixture/seed.sh: a main page, a protected runbook with a redirect to it, a pipeline page linking through that redirect, to a project page and to code on GitHub and GitLab, a project-namespace style guide, a user page, a talk page and a page limited to some that must not be catalogued, and categories two levels deep. It runs the plugin through Marmot as a pipeline run over the main and project namespaces and checks what lands against expected.json, then a second run changes nothing, the wiki going down fails a run without withdrawing anything, deleting the style guide withdraws it and its now empty category, limiting the runbook does the same, a private wiki that may limit pages fails a run and one that does not gives every page, and the read and write tools run over the plugin protocol with fixture/toolcall, signed in with a bot password.
package mediawiki

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-mediawiki")

var fx = harness.NewFixture("mediawiki")

const (
	botUser     = "MarmotBot@marmot"
	botPassword = "e2ebotpassword00000000000000000a"
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// script runs a fixture shell script in the wiki container as www-data, the owner of the SQLite database.
func script(t *testing.T, name string) {
	t.Helper()
	fx.Exec(t, "mediawiki", fx.File(t, "fixture/"+name), "runuser", "-u", "www-data", "--", "sh")
}

// query runs an Action API query anonymously and decodes the answer.
func query(t *testing.T, api string, params url.Values, out any) {
	t.Helper()
	params.Set("action", "query")
	params.Set("format", "json")
	params.Set("formatversion", "2")
	resp, err := http.Get(api + "?" + params.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		t.Fatal(err)
	}
}

type wikiPage struct {
	PageID    int64  `json:"pageid"`
	Title     string `json:"title"`
	Missing   bool   `json:"missing"`
	Revisions []struct {
		RevID int64 `json:"revid"`
		Slots struct {
			Main struct {
				Content string `json:"content"`
			} `json:"main"`
		} `json:"slots"`
	} `json:"revisions"`
}

// pages reads pages by title with their current text.
func pages(t *testing.T, api string, titles ...string) map[string]wikiPage {
	t.Helper()
	var out struct {
		Query struct {
			Pages []wikiPage `json:"pages"`
		} `json:"query"`
	}
	query(t, api, url.Values{"titles": {strings.Join(titles, "|")}, "prop": {"revisions"}, "rvprop": {"ids|content"}, "rvslots": {"main"}}, &out)
	m := map[string]wikiPage{}
	for _, p := range out.Query.Pages {
		m[p.Title] = p
	}
	return m
}

func TestMediaWiki(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	api := "http://127.0.0.1:" + fx.Port(t, "mediawiki", 80) + "/api.php"
	script(t, "seed.sh")
	ids := pages(t, api, "Main Page", "Runbooks", "Orders pipeline", "E2E Wiki:Style guide")
	id := func(title string) string {
		p, ok := ids[title]
		if !ok || p.PageID == 0 {
			t.Fatalf("the seed did not create %s", title)
		}
		return strconv.FormatInt(p.PageID, 10)
	}
	vars := map[string]string{"ZONE": zone, "MAIN": id("Main Page"), "RUNBOOKS": id("Runbooks"), "ORDERS": id("Orders pipeline"), "STYLE": id("E2E Wiki:Style guide")}
	if harness.Breaking() {
		// Break: the pipeline page is deleted before the first run, so its asset and edges are missing.
		script(t, "break.sh")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-mediawiki"), "mediawiki", map[string]any{
		"url": api, "username": botUser, "bot_password": botPassword, "namespaces": []any{0, 4}, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if run.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", run.AssetsCreated, *want.Run.AssetsCreated)
	}
	if run.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", run.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the wiki unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting the style guide removes its asset, and Guides, which no catalogued page is in any more, with their edges.
	script(t, "remove.sh")
	gone := []string{
		`mrn://asset/page/mediawiki@` + zone + `/"wiki.e2e.test".` + vars["STYLE"],
		`mrn://asset/category/mediawiki@` + zone + `/"wiki.e2e.test".guides`,
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a page deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)

	// Limiting: the runbook, the only page in Operations, is kept from everyone but bots and administrators.
	script(t, "limit.sh")
	gone = append(gone, `mrn://asset/page/mediawiki@`+zone+`/"wiki.e2e.test".`+vars["RUNBOOKS"], `mrn://asset/category/mediawiki@`+zone+`/"wiki.e2e.test".operations`)
	fourth := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if fourth.AssetsDeleted != 2 {
		t.Errorf("run after limiting a page deleted %d assets, want 2", fourth.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)

	testTools(t, api)

	// Private: the wiki does not tell which pages its hook keeps from whom, so the run catalogues every page it reads and keeps the texts closed. Runbooks and Operations come back, and Pay bands and Salaries come new.
	script(t, "private.sh")
	closed := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, closed)
	if closed.AssetsCreated != 4 || closed.AssetsDeleted != 0 {
		t.Errorf("a run over a private wiki that may limit pages created %d assets and deleted %d, want 4 and 0", closed.AssetsCreated, closed.AssetsDeleted)
	}
	// Without the hook every account reads every page.
	script(t, "unlimit.sh")
	open := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, open)
	if open.AssetsCreated != 0 || open.AssetsDeleted != 0 {
		t.Errorf("a run over a private wiki without limits created %d assets and deleted %d, want none", open.AssetsCreated, open.AssetsDeleted)
	}
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-mediawiki")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/mediawiki")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Summary      string `json:"summary"`
		Precondition string `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		Output    json.RawMessage `json:"output"`
		Untrusted bool            `json:"untrusted"`
		Undo      *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
	} `json:"result"`
	Error string `json:"error"`
	Code  string `json:"code"`
}

// call runs one plugin call through fixture/toolcall.
func call(t *testing.T, binary string, config map[string]any, op string, request any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": op, "request": request})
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

// write plans a tool and executes it with the plan's precondition, failing the test on any refusal.
func write(t *testing.T, binary string, config map[string]any, tool string, params map[string]any) (toolAnswer, string) {
	t.Helper()
	plan := call(t, binary, config, "plan", toolRequest(tool, params, ""))
	if plan.Plan == nil {
		t.Fatalf("planning %s: %s (%s)", tool, plan.Error, plan.Code)
	}
	res := call(t, binary, config, "execute", toolRequest(tool, params, plan.Plan.Precondition))
	if res.Result == nil {
		t.Fatalf("executing %s: %s (%s)", tool, res.Error, res.Code)
	}
	return res, plan.Plan.Precondition
}

// testTools reads pages, refuses a user page, edits a page in the allowed category, refuses a second execution of the same plan as stale, undoes the edit, and adds and removes a category, all against the real wiki.
func testTools(t *testing.T, api string) {
	binary := buildPlugin(t)
	config := map[string]any{"url": api, "username": botUser, "bot_password": botPassword, "tools": map[string]any{"categories": []any{"Pipelines"}}}
	const title = "Orders pipeline"
	original := pages(t, api, title)[title].Revisions[0].Slots.Main.Content

	read := call(t, binary, config, "execute", toolRequest("read_page", map[string]any{"title": title}, ""))
	if read.Result == nil || !read.Result.Untrusted || !strings.Contains(string(read.Result.Output), "loads orders nightly") {
		t.Errorf("read_page %s answered %+v", title, read)
	}
	for _, refused := range []string{"User:Ada", "Main Page", "Talk:Runbooks"} {
		a := call(t, binary, config, "execute", toolRequest("read_page", map[string]any{"title": refused}, ""))
		if a.Code != "PermissionDenied" {
			t.Errorf("read_page %s answered %q (%s), want PermissionDenied", refused, a.Code, a.Error)
		}
	}
	if a := call(t, binary, config, "execute", toolRequest("read_page", map[string]any{"title": "Pay bands"}, "")); a.Code != "NotFound" {
		t.Errorf("read_page on a limited page answered %q (%s), want NotFound", a.Code, a.Error)
	}
	search := call(t, binary, config, "execute", toolRequest("search_pages", map[string]any{"query": "orders"}, ""))
	if search.Result == nil || !strings.Contains(string(search.Result.Output), `"Orders pipeline"`) || strings.Contains(string(search.Result.Output), "User:Ada") {
		t.Errorf("search_pages answered %+v", search)
	}

	edited := "The orders pipeline moved to the new warehouse.\n\n[[Category:Pipelines]]"
	params := map[string]any{"title": title, "text": edited, "summary": "Record the move"}
	res, precondition := write(t, binary, config, "edit_page", params)
	if got := pages(t, api, title)[title].Revisions[0].Slots.Main.Content; got != edited {
		t.Errorf("after edit_page the page holds %q", got)
	}
	again := call(t, binary, config, "execute", toolRequest("edit_page", params, precondition))
	if again.Code != "FailedPrecondition" {
		t.Errorf("executing the same plan again answered %q (%s), want FailedPrecondition", again.Code, again.Error)
	}
	if res.Result.Undo == nil || res.Result.Undo.Tool != "restore_revision" {
		t.Fatalf("edit_page gave undo %+v, want restore_revision", res.Result.Undo)
	}
	write(t, binary, config, res.Result.Undo.Tool, res.Result.Undo.Params)
	if got := pages(t, api, title)[title].Revisions[0].Slots.Main.Content; got != original {
		t.Errorf("after the undo the page holds %q, want the seeded text", got)
	}

	added, _ := write(t, binary, config, "add_category", map[string]any{"title": title, "category": "Reviewed"})
	if got := pages(t, api, title)[title].Revisions[0].Slots.Main.Content; !strings.HasSuffix(got, "\n[[Category:Reviewed]]") {
		t.Errorf("after add_category the page holds %q", got)
	}
	if added.Result.Undo == nil || added.Result.Undo.Tool != "remove_category" {
		t.Fatalf("add_category gave undo %+v, want remove_category", added.Result.Undo)
	}
	write(t, binary, config, added.Result.Undo.Tool, added.Result.Undo.Params)
	if got := pages(t, api, title)[title].Revisions[0].Slots.Main.Content; got != original {
		t.Errorf("after remove_category the page holds %q, want the seeded text", got)
	}

	// Every edit is a bot edit by the bot account, with a summary naming the run.
	var rc struct {
		Query struct {
			RecentChanges []struct {
				Title   string `json:"title"`
				User    string `json:"user"`
				Bot     bool   `json:"bot"`
				Comment string `json:"comment"`
			} `json:"recentchanges"`
		} `json:"query"`
	}
	query(t, api, url.Values{"list": {"recentchanges"}, "rctype": {"edit"}, "rcprop": {"title|user|comment|flags"}, "rclimit": {"4"}, "rcshow": {"bot"}}, &rc)
	if len(rc.Query.RecentChanges) != 4 {
		t.Fatalf("recent bot changes: %+v, want the four tool edits", rc.Query.RecentChanges)
	}
	for _, ch := range rc.Query.RecentChanges {
		if ch.Title != title || ch.User != "MarmotBot" || !ch.Bot || !strings.HasSuffix(ch.Comment, "(Marmot task run task_run:e2e)") {
			t.Errorf("tool edit %+v is not a bot edit of %s by MarmotBot naming the run", ch, title)
		}
	}
}
