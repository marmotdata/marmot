//go:build e2e

// Package dremio tests the dremio plugin against Dremio OSS with a PostgreSQL source. The test seeds PostgreSQL, bootstraps Dremio's first user over its API and builds the catalog fixture/dremio.json describes, then runs the plugin through Marmot as a pipeline run and checks what lands against expected.json. A second run changes nothing, a data query through Marmot reads a view and names it as what the statement read, tools plan and execute over the plugin protocol with fixture/toolcall, the source going down fails a run without withdrawing anything, deleting a view removes its asset and edges, and deleting the last one in a folder keeps it with a warning.
package dremio

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-dremio")

var fx = harness.NewFixture("dremio")

const (
	dremioUser     = "marmot"
	dremioPassword = "marmot-e2e-1"
)

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// api is a signed-in Dremio REST client for the test's own setup.
type api struct {
	t     *testing.T
	base  string
	token string
}

func (a *api) call(method, path string, body any, out any) int {
	a.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			a.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, a.base+path, reader)
	if err != nil {
		a.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if a.token != "" {
		req.Header.Set("Authorization", "_dremio"+a.token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		a.t.Fatalf("calling Dremio %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && resp.StatusCode < 300 && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			a.t.Fatalf("decoding Dremio's answer to %s %s: %v: %s", method, path, err, raw)
		}
	}
	if resp.StatusCode >= 300 && out != nil {
		a.t.Logf("Dremio answered %s %s with %d: %s", method, path, resp.StatusCode, raw)
	}
	return resp.StatusCode
}

// must calls Dremio and fails the test on anything but a 2xx answer.
func (a *api) must(method, path string, body any, out any) {
	a.t.Helper()
	if out == nil {
		out = &json.RawMessage{}
	}
	if status := a.call(method, path, body, out); status >= 300 {
		a.t.Fatalf("Dremio answered %s %s with %d", method, path, status)
	}
}

// signIn bootstraps the first user on a fresh Dremio, or signs in on one already set up.
func signIn(t *testing.T, base string) *api {
	a := &api{t: t, base: base}
	var login struct {
		Token string `json:"token"`
	}
	creds := map[string]string{"userName": dremioUser, "password": dremioPassword}
	if a.call(http.MethodPost, "/apiv2/login", creds, &login) != http.StatusOK {
		a.token = "null"
		a.must(http.MethodPut, "/apiv2/bootstrap/firstuser", map[string]any{
			"userName": dremioUser, "firstName": "Marmot", "lastName": "E2E", "email": "marmot@example.com", "createdAt": 1700000000000, "password": dremioPassword,
		}, nil)
		a.token = ""
		a.must(http.MethodPost, "/apiv2/login", creds, &login)
	}
	a.token = login.Token
	return a
}

type entity struct {
	ID  string `json:"id"`
	Tag string `json:"tag"`
}

func byPath(path []string) string {
	parts := make([]string, len(path))
	for i, p := range path {
		parts[i] = url.PathEscape(p)
	}
	return "/api/v3/catalog/by-path/" + strings.Join(parts, "/")
}

// remove deletes a catalog object when it exists.
func (a *api) remove(path []string) {
	var e entity
	if a.call(http.MethodGet, byPath(path), nil, &e) == http.StatusOK {
		a.must(http.MethodDelete, "/api/v3/catalog/"+e.ID+"?tag="+url.QueryEscape(e.Tag), nil, nil)
	}
}

type fixtureCatalog struct {
	Source    map[string]any `json:"source"`
	Space     string         `json:"space"`
	SpaceWiki string         `json:"space_wiki"`
	Folders   [][]string     `json:"folders"`
	Views     []struct {
		Path       []string `json:"path"`
		SQL        string   `json:"sql"`
		SQLContext []string `json:"sqlContext"`
		Wiki       string   `json:"wiki"`
		Tags       []string `json:"tags"`
	} `json:"views"`
}

// build creates the catalog fixture/dremio.json describes, replacing what an earlier run left.
func (a *api) build() {
	var cat fixtureCatalog
	if err := json.Unmarshal(fx.File(a.t, "fixture/dremio.json"), &cat); err != nil {
		a.t.Fatal(err)
	}
	a.remove([]string{cat.Space})
	a.remove([]string{cat.Source["name"].(string)})
	a.must(http.MethodPost, "/api/v3/catalog", cat.Source, nil)
	var space entity
	a.must(http.MethodPost, "/api/v3/catalog", map[string]any{"entityType": "space", "name": cat.Space}, &space)
	a.must(http.MethodPost, "/api/v3/catalog/"+space.ID+"/collaboration/wiki", map[string]any{"text": cat.SpaceWiki}, nil)
	for _, f := range cat.Folders {
		a.must(http.MethodPost, "/api/v3/catalog", map[string]any{"entityType": "folder", "path": f}, nil)
	}
	for _, v := range cat.Views {
		body := map[string]any{"entityType": "dataset", "type": "VIRTUAL_DATASET", "path": v.Path, "sql": v.SQL}
		if len(v.SQLContext) > 0 {
			body["sqlContext"] = v.SQLContext
		}
		var e entity
		a.must(http.MethodPost, "/api/v3/catalog", body, &e)
		if v.Wiki != "" {
			a.must(http.MethodPost, "/api/v3/catalog/"+e.ID+"/collaboration/wiki", map[string]any{"text": v.Wiki}, nil)
		}
		if len(v.Tags) > 0 {
			a.must(http.MethodPost, "/api/v3/catalog/"+e.ID+"/collaboration/tag", map[string]any{"tags": v.Tags}, nil)
		}
	}
}

// buildPlugin builds the plugin binary from this tree for fixture/toolcall.
func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-dremio")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/dremio")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Target       string          `json:"target"`
		TargetKind   string          `json:"target_kind"`
		Before       json.RawMessage `json:"before"`
		After        json.RawMessage `json:"after"`
		Precondition string          `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		Target string          `json:"target"`
		Output json.RawMessage `json:"output"`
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

// call runs one plugin call through fixture/toolcall.
func call(t *testing.T, binary string, config map[string]any, op string, request, asset any) toolAnswer {
	t.Helper()
	in, err := json.Marshal(map[string]any{"binary": binary, "config": config, "op": op, "request": request, "asset": asset})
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

func TestDremio(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	fx.Exec(t, "postgres", fx.File(t, "fixture/seed.sql"), "psql", "-v", "ON_ERROR_STOP=1", "-q", "-U", "shop", "-d", "shop", "-f", "-")
	if harness.Breaking() {
		fx.Exec(t, "postgres", fx.File(t, "fixture/break.sql"), "psql", "-v", "ON_ERROR_STOP=1", "-q", "-U", "shop", "-d", "shop", "-f", "-")
	}
	base := "http://127.0.0.1:" + fx.Port(t, "dremio", 9047)
	dremio := signIn(t, base)
	dremio.build()

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	config := map[string]any{"url": base, "username": dremioUser, "password": dremioPassword, "zone": zone}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-dremio"), "dremio", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
	run := c.RunPipeline(t, p.ID, 5*time.Minute)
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

	// Second run over the same fixture: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 5*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	t.Run("Query", func(t *testing.T) { testQuery(t, c, config) })
	t.Run("Tools", func(t *testing.T) { testTools(t, dremio, config) })

	// Source down: with Dremio unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete one of the folder's two views; its asset and every edge touching it go.
	var removal struct {
		Delete []string `json:"delete"`
	}
	if err := json.Unmarshal(fx.File(t, "fixture/remove.json"), &removal); err != nil {
		t.Fatal(err)
	}
	dremio.remove(removal.Delete)
	gone := "mrn://asset/view/dremio@" + zone + "/" + strings.Join(removal.Delete, ".")
	third := c.RunPipeline(t, p.ID, 5*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a view deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	if t.Failed() {
		return
	}

	// Emptied: revenue_by_country is now the folder's only view. A Dremio with access control lists only what the user may see, so an empty folder may be one the user lost the right to, and Marmot keeps the view and says so.
	dremio.remove([]string{"analytics", "marts", "revenue_by_country"})
	last := c.RunPipeline(t, p.ID, 5*time.Minute)
	harness.RequireSucceeded(t, last)
	harness.AssertEmptiedKept(t, last)
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// testQuery runs a data query through Marmot against a queryable pipeline for the same Dremio. The plan names the view the statement reads, not the tables behind it, and a write is refused before it reaches Dremio.
func testQuery(t *testing.T, c *harness.Client, config map[string]any) {
	name := harness.UniqueName("e2e-dremio-query")
	var qp struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{
		"name": name, "plugin_id": "dremio", "config": config, "cron_expression": "", "enabled": false, "queryable": true,
	}, http.StatusCreated, &qp)
	t.Cleanup(func() { c.DeletePipeline(t, qp.ID) })

	var res struct {
		Columns []struct {
			Name string `json:"name"`
			Type string `json:"type"`
		} `json:"columns"`
		Rows           [][]any  `json:"rows"`
		RowCount       int64    `json:"row_count"`
		Truncated      bool     `json:"truncated"`
		ReferencedMRNs []string `json:"referenced_mrns"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/query/run", map[string]any{
		"source": name, "statement": "SELECT id, customer, amount FROM analytics.orders_enriched ORDER BY id", "max_rows": 2,
	}, http.StatusOK, &res)

	if len(res.Columns) != 3 || res.Columns[0].Name != "id" || res.Columns[1].Name != "customer" || !strings.HasPrefix(res.Columns[2].Type, "DECIMAL") {
		t.Errorf("columns %+v, want id, customer and amount as a DECIMAL", res.Columns)
	}
	if len(res.Rows) != 2 || !res.Truncated {
		t.Fatalf("query returned %d rows (truncated %v), want 2 of 3 and truncated", len(res.Rows), res.Truncated)
	}
	// DECIMAL values come back as strings, so no precision is lost to a float.
	for i, want := range []struct {
		id     float64
		amount float64
	}{{1, 12.5}, {2, 250}} {
		row := res.Rows[i]
		amount, ok := row[2].(string)
		got, err := strconv.ParseFloat(amount, 64)
		if len(row) != 3 || row[0] != want.id || row[1] != "Ada" || !ok || err != nil || got != want.amount {
			t.Errorf("row %d is %v, want [%v Ada %v] with the amount as a string", i, row, want.id, want.amount)
		}
	}
	wantMRN := "mrn://asset/view/dremio@" + zone + "/analytics.orders_enriched"
	if len(res.ReferencedMRNs) != 1 || res.ReferencedMRNs[0] != wantMRN {
		t.Errorf("referenced MRNs %v, want [%s]", res.ReferencedMRNs, wantMRN)
	}

	r := c.Do(t, http.MethodPost, "/api/v1/query/run", map[string]any{"source": name, "statement": "DROP VIEW analytics.orders_enriched"})
	if r.Status == http.StatusOK {
		t.Errorf("a DROP ran through Marmot")
	}
}

// testTools plans and executes tools over the plugin protocol against the real Dremio: a reflection is added to a view, read back with reflection_status, disabled on its planned state (a stale plan is refused) and enabled again through the result's undo; refresh_metadata runs on a table; a dataset outside tools.datasets is refused; and a table is previewed. The reflection is deleted at the end, so the removal run sees the catalog expected.json describes.
func testTools(t *testing.T, dremio *api, config map[string]any) {
	binary := buildPlugin(t)
	cfg := map[string]any{}
	for k, v := range config {
		cfg[k] = v
	}
	cfg["tools"] = map[string]any{"datasets": []any{"analytics", "shop_pg.sales.orders"}}

	var view entity
	dremio.must(http.MethodGet, byPath([]string{"analytics", "orders_enriched"}), nil, &view)
	var refl struct {
		ID string `json:"id"`
	}
	dremio.must(http.MethodPost, "/api/v3/reflection", map[string]any{
		"type": "RAW", "name": "orders_enriched_raw", "datasetId": view.ID, "enabled": true,
		"displayFields": []any{map[string]any{"name": "id"}, map[string]any{"name": "amount"}}, "partitionDistributionStrategy": "CONSOLIDATED",
	}, &refl)
	t.Cleanup(func() { dremio.call(http.MethodDelete, "/api/v3/reflection/"+refl.ID, nil, nil) })

	status := call(t, binary, cfg, "execute", toolRequest("reflection_status", map[string]any{"dataset": "analytics.orders_enriched"}, ""), nil)
	if status.Error != "" {
		t.Fatalf("reflection_status: %s", status.Error)
	}
	if !strings.Contains(string(status.Result.Output), `"reflection_id":"`+refl.ID+`"`) || !strings.Contains(string(status.Result.Output), `"enabled":true`) {
		t.Errorf("reflection_status output %s, want reflection %s enabled", status.Result.Output, refl.ID)
	}

	disable := map[string]any{"reflection_id": refl.ID}
	plan := call(t, binary, cfg, "plan", toolRequest("disable_reflection", disable, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning disable_reflection: %s", plan.Error)
	}
	if plan.Plan.Target != "mrn://asset/view/dremio@"+zone+"/analytics.orders_enriched" || plan.Plan.TargetKind != "dremio/reflection" {
		t.Errorf("disable_reflection targets %s (%s), want the orders_enriched view", plan.Plan.Target, plan.Plan.TargetKind)
	}
	stale := call(t, binary, cfg, "execute", toolRequest("disable_reflection", disable, "sha256:0000"), nil)
	if stale.Code != "FailedPrecondition" {
		t.Errorf("executing on a stale precondition answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	done := call(t, binary, cfg, "execute", toolRequest("disable_reflection", disable, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("executing disable_reflection: %s", done.Error)
	}
	var after struct {
		Enabled bool `json:"enabled"`
	}
	dremio.must(http.MethodGet, "/api/v3/reflection/"+refl.ID, nil, &after)
	if after.Enabled {
		t.Errorf("the reflection is still enabled after disable_reflection")
	}
	if done.Result.Undo == nil || done.Result.Undo.Tool != "enable_reflection" {
		t.Fatalf("disable_reflection undo %+v, want enable_reflection", done.Result.Undo)
	}
	undoPlan := call(t, binary, cfg, "plan", toolRequest(done.Result.Undo.Tool, done.Result.Undo.Params, ""), nil)
	if undoPlan.Error != "" {
		t.Fatalf("planning the undo: %s", undoPlan.Error)
	}
	undone := call(t, binary, cfg, "execute", toolRequest(done.Result.Undo.Tool, done.Result.Undo.Params, undoPlan.Plan.Precondition), nil)
	if undone.Error != "" {
		t.Fatalf("executing the undo: %s", undone.Error)
	}
	dremio.must(http.MethodGet, "/api/v3/reflection/"+refl.ID, nil, &after)
	if !after.Enabled {
		t.Errorf("the reflection is still disabled after its undo")
	}

	refresh := map[string]any{"dataset": "shop_pg.sales.orders"}
	rplan := call(t, binary, cfg, "plan", toolRequest("refresh_metadata", refresh, ""), nil)
	if rplan.Error != "" {
		t.Fatalf("planning refresh_metadata: %s", rplan.Error)
	}
	if r := call(t, binary, cfg, "execute", toolRequest("refresh_metadata", refresh, rplan.Plan.Precondition), nil); r.Error != "" {
		t.Errorf("executing refresh_metadata: %s", r.Error)
	}
	denied := call(t, binary, cfg, "plan", toolRequest("refresh_metadata", map[string]any{"dataset": "shop_pg.sales.customers"}, ""), nil)
	if denied.Code != "PermissionDenied" {
		t.Errorf("planning on a table outside tools.datasets answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	preview := call(t, binary, cfg, "preview", nil, map[string]any{
		"type": "Table", "metadata": map[string]any{"qualified_name": `"shop_pg"."sales"."customers"`},
	})
	if preview.Error != "" {
		t.Fatalf("previewing customers: %s", preview.Error)
	}
	if fmt.Sprint(preview.Columns) != "[id name country]" || len(preview.Rows) != 2 {
		t.Errorf("preview of customers: columns %v rows %v", preview.Columns, preview.Rows)
	}

	dremio.must(http.MethodDelete, "/api/v3/reflection/"+refl.ID, nil, nil)
}
