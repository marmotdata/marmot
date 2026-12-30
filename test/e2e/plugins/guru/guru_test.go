//go:build e2e

// Package guru runs the guru plugin through Marmot against a WireMock fake of the Guru REST API v1, built from Guru's published API reference and reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, including a card in two folders and the REFERENCES edges drawn from card links, that one card carries the Markdown made from its HTML, that no email, picture, collection token, collaborator, verification note or comment from the fixture reaches the catalog and that the comments endpoint is never called, that a second run changes nothing, that the read, verify and update tools plan and execute over the plugin protocol with fixture/toolcall, that a run with Guru unreachable withdraws nothing that a card Guru stops listing is removed and that a collection only half of the workspace may see is left out, one limited later included.
package guru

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

var zone = harness.UniqueName("e2e-guru")

var fx = harness.NewFixture("guru")

const (
	host     = "api.getguru.com"
	username = "e2e-docs@acme.example"
	token    = "e2e-guru-token"

	collection = "e2e0c011-0000-4000-8000-000000000001"
	deploy     = "e2e0ca02-0000-4000-8000-000000000002"
	escalation = "e2e0ca05-0000-4000-8000-000000000005"
	otherCard  = "e2e0ca09-0000-4000-8000-000000000009"
)

// traps are values the fixture puts in people, the collection, collaborators, verification notes, a comment, a card of an uncatalogued collection, a collection for half of the workspace and the groups; none may reach the catalog.
var traps = []string{"@e2e-private.example", "photos.e2e-private.example", "E2E-TRAP-COLLECTION-TOKEN", "Eve Collaborator", "Alan Turing", "E2E-TRAP-NOTE", "E2E-TRAP-COMMENT", "hunter2", "E2E-TRAP-OTHER-COLLECTION", "E2E-TRAP-LIMITED", "E2E-TRAP-GROUP"}

func TestGuru(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-guru"), "guru", map[string]any{
		"username": username, "token": token, "zone": zone, "tags": []string{"e2e"},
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
	if first.DocumentationAdded != 4 {
		t.Errorf("first run added documentation to %d assets, want 4", first.DocumentationAdded)
	}
	deployMRN := "mrn://asset/card/guru@" + zone + "/" + deploy
	assertDeployText(t, c, deployMRN)
	assertNoTraps(t, c, want)
	assertNeverRequested(t, px, "/comments")
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 || again.DocumentationAdded != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d, documentation added %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated, again.DocumentationAdded)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)
	assertDeployText(t, c, deployMRN)

	t.Run("Tools", func(t *testing.T) { testTools(t, px) })

	// Source down: with Guru unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Onboarding stops listing Deploy, which then sits in no folder; its asset goes with its CONTAINS edge and the REFERENCES from Restore a database.
	px.Load(t, fx.Path("fixture/remove"), nil)
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a card disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(deployMRN), deployMRN)
	px.RequireAllMatched(t, host)

	// Limiting: only a group of half of the workspace may see Engineering now, so it goes with all that is in it.
	px.Load(t, fx.Path("fixture/limit"), nil)
	var all []string
	for _, a := range want.Assets {
		all = append(all, a.MRN)
	}
	fourth := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if fourth.AssetsDeleted != len(all)-1 {
		t.Errorf("run after the collection was limited deleted %d assets, want %d", fourth.AssetsDeleted, len(all)-1)
	}
	harness.AssertCatalog(t, c, want.Without(all...), all...)
	px.RequireAllMatched(t, host)
}

// assertDeployText reads the documentation Marmot stored for the Deploy card and checks it is the Markdown made from its HTML.
func assertDeployText(t *testing.T, c *harness.Client, mrn string) {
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
	if docs[0].Content != "Run `make deploy` from the release branch." {
		t.Errorf("%s's document is %q, want the Markdown of its HTML content", mrn, docs[0].Content)
	}
}

// assertNoTraps reads every expected asset as Marmot serves it, with its documentation, and fails on any trap value.
func assertNoTraps(t *testing.T, c *harness.Client, want *harness.Expected) {
	t.Helper()
	for _, a := range want.Assets {
		id := c.Resolve(t, a.MRN)
		if id == "" {
			continue
		}
		for _, path := range []string{"/api/v1/assets/" + id, "/api/v1/assets/documentation?mrn=" + url.QueryEscape(a.MRN)} {
			r := c.Do(t, http.MethodGet, path, nil)
			if r.Status != http.StatusOK && r.Status != http.StatusNotFound {
				t.Fatalf("reading %s: status %d", path, r.Status)
			}
			for _, trap := range traps {
				if strings.Contains(string(r.Body), trap) {
					t.Errorf("%s carries %q, which the plugin must never catalogue", path, trap)
				}
			}
		}
	}
}

// assertNeverRequested fails when the plugin sent any request to Guru whose path holds fragment, read from the proxy's request journal.
func assertNeverRequested(t *testing.T, px *harness.Proxy, fragment string) {
	t.Helper()
	resp, err := http.Get(px.URL + "/__admin/requests")
	if err != nil {
		t.Fatalf("reading the proxy journal: %v", err)
	}
	defer resp.Body.Close()
	var journal struct {
		Requests []struct {
			Request struct {
				URL  string `json:"url"`
				Host string `json:"host"`
			} `json:"request"`
		} `json:"requests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&journal); err != nil {
		t.Fatalf("decoding the proxy journal: %v", err)
	}
	for _, r := range journal.Requests {
		if strings.EqualFold(r.Request.Host, host) && strings.Contains(r.Request.URL, fragment) {
			t.Errorf("the plugin called %s, which it must never read", r.Request.URL)
		}
	}
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-guru")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/guru")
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
		Diff         string          `json:"diff"`
		Precondition string          `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		After     json.RawMessage `json:"after"`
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

// call runs one plugin call through fixture/toolcall, with the plugin reaching the fake through the stack's proxy.
func call(t *testing.T, px *harness.Proxy, binary string, config map[string]any, op string, request any) toolAnswer {
	t.Helper()
	env := map[string]string{"HTTPS_PROXY": px.URL, "https_proxy": px.URL, "SSL_CERT_FILE": px.CAFile}
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "env": env, "op": op, "request": request})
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

// testTools reads a card, refuses one outside tools.collections, verifies a card that needs verification and replaces a card's content against the fake, whose update mapping checks that the body carries the new content with the card's other fields, and refuses a stale plan.
func testTools(t *testing.T, px *harness.Proxy) {
	px.Load(t, fx.Path("fixture/tools"), nil)
	binary := buildPlugin(t)
	scope := []string{collection}
	config := map[string]any{"username": username, "token": token, "tools": map[string]any{"collections": scope, "verify_collections": scope, "edit_collections": scope}}

	read := call(t, px, binary, config, "execute", toolRequest("read_card", map[string]any{"card_id": deploy}, ""))
	if read.Error != "" {
		t.Fatalf("read_card: %s", read.Error)
	}
	var page map[string]any
	if err := json.Unmarshal(read.Result.Output, &page); err != nil {
		t.Fatal(err)
	}
	if page["title"] != "Deploy" || page["text"] != "Run `make deploy` from the release branch." || !read.Result.Untrusted {
		t.Errorf("read_card answered %s (untrusted %v), want Deploy's Markdown marked untrusted", read.Result.Output, read.Result.Untrusted)
	}
	for _, trap := range traps {
		if strings.Contains(string(read.Result.Output), trap) {
			t.Errorf("read_card carries %q", trap)
		}
	}
	denied := call(t, px, binary, config, "execute", toolRequest("read_card", map[string]any{"card_id": otherCard}, ""))
	if denied.Code != "PermissionDenied" {
		t.Errorf("read_card outside tools.collections answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	verify := map[string]any{"card_id": escalation}
	plan := call(t, px, binary, config, "plan", toolRequest("verify_card", verify, ""))
	if plan.Error != "" {
		t.Fatalf("planning verify_card: %s", plan.Error)
	}
	if string(plan.Plan.Before) != `{"verification_state":"needs_verification"}` || string(plan.Plan.After) != `{"verification_state":"trusted"}` {
		t.Errorf("verify_card plan %s -> %s, want needs_verification -> trusted", plan.Plan.Before, plan.Plan.After)
	}
	stale := call(t, px, binary, config, "execute", toolRequest("verify_card", verify, "sha256:0000000000000000000000000000000000000000000000000000000000000000"))
	if stale.Code != "FailedPrecondition" {
		t.Errorf("verify_card on a stale plan answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	done := call(t, px, binary, config, "execute", toolRequest("verify_card", verify, plan.Plan.Precondition))
	if done.Error != "" {
		t.Fatalf("verify_card: %s", done.Error)
	}
	if u := done.Result.Undo; u == nil || u.Tool != "unverify_card" || u.Params["card_id"] != escalation {
		t.Errorf("verify_card undo %+v, want unverify_card on the same card", done.Result.Undo)
	}

	newContent := "<p>Run <code>make release</code> from the release branch.</p>"
	update := map[string]any{"card_id": deploy, "content": newContent}
	uplan := call(t, px, binary, config, "plan", toolRequest("propose_card_update", update, ""))
	if uplan.Error != "" {
		t.Fatalf("planning propose_card_update: %s", uplan.Error)
	}
	if !strings.Contains(uplan.Plan.Diff, "+ Run `make release` from the release branch.") {
		t.Errorf("propose_card_update diff %q, want the new text", uplan.Plan.Diff)
	}
	updated := call(t, px, binary, config, "execute", toolRequest("propose_card_update", update, uplan.Plan.Precondition))
	if updated.Error != "" {
		t.Fatalf("propose_card_update: %s", updated.Error)
	}
	if u := updated.Result.Undo; u == nil || u.Tool != "propose_card_update" || u.Params["content"] != "<p>Run <code>make deploy</code> from the release branch.</p>" {
		t.Errorf("propose_card_update undo %+v, want the previous content put back", updated.Result.Undo)
	}
	if string(updated.Result.After) != `{"bytes":61,"version":8}` {
		t.Errorf("propose_card_update after %s, want the new version and size", updated.Result.After)
	}
	px.RequireAllMatched(t, host)
}
