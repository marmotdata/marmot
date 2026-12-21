//go:build e2e

// Package productboard runs the productboard plugin through Marmot against a WireMock fake of the Productboard REST API v2, built from Productboard's published OpenAPI descriptions and reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, that one feature carries its description as Markdown with email addresses removed, that discovery never asks for notes, members, companies or users (the fixture serves them as traps) and that no owner email, note, company or trap value reaches the catalog, that a second run changes nothing, that create_feature, delete_feature and update_feature_status plan and execute over the plugin protocol with fixture/toolcall, that a run with Productboard unreachable withdraws nothing and that a feature Productboard stops listing is removed.
package productboard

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

var zone = harness.UniqueName("e2e-productboard")

var fx = harness.NewFixture("productboard")

const (
	host  = "api.productboard.com"
	token = "e2e-productboard-token"

	payments  = "11111111-1111-4111-8111-000000000001"
	checkout  = "22222222-2222-4222-8222-000000000001"
	fraud     = "22222222-2222-4222-8222-000000000002"
	oneClick  = "33333333-3333-4333-8333-000000000001"
	velocity  = "33333333-3333-4333-8333-000000000002"
	quarterly = "77777777-7777-4777-8777-000000000001"
	created   = "33333333-3333-4333-8333-000000000101"
)

// traps are values the fixture puts in owners, entity metadata, descriptions, notes, companies, users and members; none may reach the catalog.
var traps = []string{"e2e-trap-owner@private.example", "e2e-trap-mention@private.example", "e2e-trap-desc@private.example", "e2e-trap-script", "e2e-trap-system", "E2E-TRAP-RECORD", "e2e-trap-customer@private.example", "E2E-TRAP-COMPANY", "initech", "E2E-TRAP-USER", "e2e-trap-user@private.example", "E2E-TRAP-MEMBER", "Call with Initech", "PAY-3"}

func TestProductboard(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-productboard"), "productboard", map[string]any{
		"token": token, "zone": zone, "tags": []string{"e2e"}, "jira_site": "e2e-test.atlassian.net",
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host)
	assertNoTrapRequests(t, px)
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

	// Payments and One-click checkout have descriptions; nothing else does.
	if first.DocumentationAdded != 2 {
		t.Errorf("first run added documentation to %d assets, want 2", first.DocumentationAdded)
	}
	feature := "mrn://asset/feature/productboard@" + zone + "/" + oneClick
	assertFeatureDoc(t, c, feature)
	quiet := "mrn://asset/release-group/productboard@" + zone + "/" + quarterly
	if r := c.Do(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(quiet), nil); r.Status != http.StatusNotFound {
		t.Errorf("%s has documentation (status %d), want none: %s", quiet, r.Status, r.Body)
	}
	assertNoTraps(t, c, want, feature)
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
	assertFeatureDoc(t, c, feature)

	t.Run("Tools", func(t *testing.T) { testTools(t, px) })

	// Source down: with Productboard unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Velocity limits is deleted in Productboard; it goes with its CONTAINS and REFERENCES edges.
	px.Load(t, fx.Path("fixture/remove"), nil)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a feature disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	gone := "mrn://asset/feature/productboard@" + zone + "/" + velocity
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host)
	assertNoTrapRequests(t, px)
}

// assertFeatureDoc reads the documentation Marmot stored for One-click checkout and checks it is the description's HTML as Markdown, with its email addresses removed and its script dropped.
func assertFeatureDoc(t *testing.T, c *harness.Client, mrn string) {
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
	want := "## Why\n\nReturning buyers drop off at the card form. Ask Ada or write to [email removed].\n\n- Saved cards\n- See [the spec](https://example.com/spec)"
	if docs[0].Content != want {
		t.Errorf("%s's document is %q, want %q", mrn, docs[0].Content, want)
	}
}

// assertNoTraps reads every expected asset as Marmot serves it, and the feature's documentation, and fails on any trap value.
func assertNoTraps(t *testing.T, c *harness.Client, want *harness.Expected, feature string) {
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
	r := c.Do(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(feature), nil)
	bodies[feature+" documentation"] = string(r.Body)
	for what, body := range bodies {
		for _, trap := range traps {
			if strings.Contains(body, trap) {
				t.Errorf("%s carries %q, which the plugin must never catalogue", what, trap)
			}
		}
	}
}

// journal returns the proxy's recorded requests to the API host, as "METHOD url".
func journal(t *testing.T, px *harness.Proxy) []string {
	t.Helper()
	var out struct {
		Requests []struct {
			Request struct {
				Method string `json:"method"`
				URL    string `json:"url"`
				Host   string `json:"host"`
			} `json:"request"`
		} `json:"requests"`
	}
	resp, err := http.Get(px.URL + "/__admin/requests?limit=1000")
	if err != nil {
		t.Fatalf("reading the proxy journal: %v", err)
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("decoding the proxy journal: %v", err)
	}
	var reqs []string
	for _, r := range out.Requests {
		if r.Request.Host == host || strings.Contains(r.Request.URL, host) {
			reqs = append(reqs, r.Request.Method+" "+r.Request.URL)
		}
	}
	return reqs
}

// assertNoTrapRequests fails when the plugin asked for notes, members, companies or users, which the fixture serves only as traps, or asked for an owner.
func assertNoTrapRequests(t *testing.T, px *harness.Proxy) {
	t.Helper()
	reqs := journal(t, px)
	listed := 0
	for _, r := range reqs {
		u, _ := url.QueryUnescape(r)
		if strings.Contains(u, "/v2/entities?") {
			listed++
		}
		for _, bad := range []string{"/v2/notes", "/v2/members", "type[]=company", "type[]=user", "fields[]=owner"} {
			if strings.Contains(u, bad) {
				t.Errorf("the plugin sent %s, which reads people or customer data", r)
			}
		}
	}
	// Without the discovery listings in the journal, the check above would pass on an empty journal.
	if listed == 0 {
		t.Errorf("the proxy journal holds no entity listing among %d requests, so the trap check saw nothing", len(reqs))
	}
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-productboard")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/productboard")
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

// testTools refuses a change outside the tools scope, plans and executes create_feature under a nested component of an allowed product (the fake's mapping checks the request body), refuses a forged receipt, deletes the created feature with its receipt, and changes a feature's status with a stale plan refused and an undo that restores the old status.
func testTools(t *testing.T, px *harness.Proxy) {
	px.Load(t, fx.Path("fixture/tools"), nil)
	binary := buildPlugin(t)
	config := map[string]any{"token": token, "tools": map[string]any{"products": []string{payments}}}
	params := map[string]any{"parent_id": fraud, "name": "Card testing alerts", "status": "planned"}

	denied := call(t, px, binary, map[string]any{"token": token, "tools": map[string]any{"components": []string{"22222222-2222-4222-8222-000000000009"}}}, "plan", toolRequest("create_feature", params, ""))
	if denied.Code != "PermissionDenied" {
		t.Errorf("create_feature outside the tools scope answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	plan := call(t, px, binary, config, "plan", toolRequest("create_feature", params, ""))
	if plan.Error != "" {
		t.Fatalf("planning create_feature: %s", plan.Error)
	}
	if plan.Plan.Target != "component/"+fraud {
		t.Errorf("plan target %q, want component/%s", plan.Plan.Target, fraud)
	}
	if string(plan.Plan.After) != `{"name":"Card testing alerts","status":"Planned"}` {
		t.Errorf("plan after %s, want the workspace's spelling of the status", plan.Plan.After)
	}
	made := call(t, px, binary, config, "execute", toolRequest("create_feature", params, plan.Plan.Precondition))
	if made.Error != "" {
		t.Fatalf("create_feature: %s", made.Error)
	}
	u := made.Result.Undo
	if u == nil || u.Tool != "delete_feature" || u.Params["feature_id"] != created {
		t.Fatalf("create_feature undo %+v, want delete_feature of %s with a receipt", made.Result.Undo, created)
	}
	receipt, _ := u.Params["receipt"].(string)
	if len(receipt) != 32 {
		t.Errorf("create_feature undo receipt %q, want 32 hex characters", receipt)
	}
	if f := call(t, px, binary, config, "plan", toolRequest("delete_feature", map[string]any{"feature_id": oneClick, "receipt": receipt}, "")); f.Code != "PermissionDenied" {
		t.Errorf("delete_feature with another feature's receipt answered %q (%s), want PermissionDenied", f.Code, f.Error)
	}
	dplan := call(t, px, binary, config, "plan", toolRequest("delete_feature", u.Params, ""))
	if dplan.Error != "" {
		t.Fatalf("planning delete_feature: %s", dplan.Error)
	}
	deleted := call(t, px, binary, config, "execute", toolRequest("delete_feature", u.Params, dplan.Plan.Precondition))
	if deleted.Error != "" {
		t.Fatalf("delete_feature: %s", deleted.Error)
	}
	if du := deleted.Result.Undo; du == nil || du.Tool != "create_feature" || du.Params["parent_id"] != fraud || du.Params["status"] != "Planned" {
		t.Errorf("delete_feature undo %+v, want create_feature under Fraud rules with status Planned", deleted.Result.Undo)
	}

	scoped := map[string]any{"token": token, "tools": map[string]any{"components": []string{checkout}}}
	sparams := map[string]any{"feature_id": oneClick, "status": "Done"}
	splan := call(t, px, binary, scoped, "plan", toolRequest("update_feature_status", sparams, ""))
	if splan.Error != "" {
		t.Fatalf("planning update_feature_status: %s", splan.Error)
	}
	if string(splan.Plan.Before) != `{"status":"In progress"}` {
		t.Errorf("plan before %s, want the current status", splan.Plan.Before)
	}
	stale := call(t, px, binary, scoped, "execute", toolRequest("update_feature_status", sparams, "status:00000000000000000000000000000000"))
	if stale.Code != "FailedPrecondition" {
		t.Errorf("update_feature_status on a stale plan answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	if missing := call(t, px, binary, scoped, "plan", toolRequest("update_feature_status", map[string]any{"feature_id": oneClick, "status": "Shipped"}, "")); missing.Code != "FailedPrecondition" {
		t.Errorf("update_feature_status to a status the workspace lacks answered %q (%s), want FailedPrecondition", missing.Code, missing.Error)
	}
	done := call(t, px, binary, scoped, "execute", toolRequest("update_feature_status", sparams, splan.Plan.Precondition))
	if done.Error != "" {
		t.Fatalf("update_feature_status: %s", done.Error)
	}
	if du := done.Result.Undo; du == nil || du.Tool != "update_feature_status" || du.Params["status"] != "In progress" {
		t.Errorf("update_feature_status undo %+v, want the previous status restored", done.Result.Undo)
	}
	px.RequireAllMatched(t, host)
}
