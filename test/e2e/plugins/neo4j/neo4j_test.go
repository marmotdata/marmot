//go:build e2e

// Package neo4j tests the neo4j plugin against a real Neo4j 5 Community seeded from fixture/graph.cypher. It runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then a second run changes nothing, a data query runs through Marmot and a write is refused, tools and a preview run over the plugin protocol with fixture/toolcall, the source going down fails a run without withdrawing anything, and removing the Tag nodes removes the Tag label's asset.
package neo4j

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-neo4j")

var fx = harness.NewFixture("neo4j")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func cypher(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "neo4j", fx.File(t, file), "cypher-shell", "-u", "neo4j", "-p", "e2e-password")
}

func TestNeo4j(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	cypher(t, "fixture/graph.cypher")
	if harness.Breaking() {
		cypher(t, "fixture/break.cypher")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	config := map[string]any{
		"uri": "bolt://127.0.0.1:" + fx.Port(t, "neo4j", 7687), "username": "neo4j", "password": "e2e-password", "zone": zone,
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-neo4j"), "neo4j", config)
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
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	t.Run("Query", func(t *testing.T) { testQuery(t, c, config) })
	t.Run("Tools", func(t *testing.T) { testTools(t, config) })

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: the Tag label leaves the graph, so its asset and its CONTAINS edge go.
	cypher(t, "fixture/remove.cypher")
	gone := "mrn://asset/node-label/neo4j@" + zone + "/neo4j.tag"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after removing the Tag nodes deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// testQuery runs Cypher through Marmot against a queryable pipeline for the same server: a read returns its rows and the labels and relationship types its plan reads, and writes are refused.
func testQuery(t *testing.T, c *harness.Client, config map[string]any) {
	name := harness.UniqueName("e2e-neo4j-query")
	var qp struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{
		"name": name, "plugin_id": "neo4j", "config": config, "cron_expression": "", "enabled": false, "queryable": true,
	}, http.StatusCreated, &qp)
	t.Cleanup(func() { c.DeletePipeline(t, qp.ID) })

	var res struct {
		Columns []struct {
			Name string `json:"name"`
		} `json:"columns"`
		Rows           [][]any  `json:"rows"`
		ReferencedMRNs []string `json:"referenced_mrns"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/query/run", map[string]any{
		"source": name, "statement": "MATCH (c:Company)-[:MAKES]->(p:Product) RETURN c.name AS company, p.sku AS sku, p.price AS price ORDER BY sku",
	}, http.StatusOK, &res)
	if len(res.Columns) != 3 || res.Columns[0].Name != "company" || res.Columns[1].Name != "sku" || res.Columns[2].Name != "price" {
		t.Errorf("columns %+v, want company, sku and price", res.Columns)
	}
	if fmt.Sprint(res.Rows) != "[[Acme S1 9.5] [Acme S2 3.25]]" {
		t.Errorf("rows %v, want Acme's two products", res.Rows)
	}
	base := "mrn://asset/"
	wantMRNs := []string{
		base + "node-label/neo4j@" + zone + "/neo4j.company",
		base + "node-label/neo4j@" + zone + "/neo4j.product",
		base + "relationship-type/neo4j@" + zone + "/neo4j.makes",
	}
	if fmt.Sprint(res.ReferencedMRNs) != fmt.Sprint(wantMRNs) {
		t.Errorf("referenced MRNs %v, want %v from the EXPLAIN plan", res.ReferencedMRNs, wantMRNs)
	}

	for _, stmt := range []string{"MATCH (n:Product) DETACH DELETE n", "CALL db.createLabel('Injected')"} {
		r := c.Do(t, http.MethodPost, "/api/v1/query/run", map[string]any{"source": name, "statement": stmt})
		if r.Status == http.StatusOK {
			t.Errorf("%q ran through Marmot", stmt)
		}
	}
	// The writes never reached the graph.
	out := fx.Exec(t, "neo4j", nil, "cypher-shell", "-u", "neo4j", "-p", "e2e-password", "--format", "plain", "MATCH (n:Product) RETURN count(n) AS n")
	if !strings.Contains(out, "\n2") {
		t.Errorf("Product count after refused writes: %q, want 2", out)
	}
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-neo4j")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/neo4j")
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

func indexNames(t *testing.T) string {
	t.Helper()
	return fx.Exec(t, "neo4j", nil, "cypher-shell", "-u", "neo4j", "-p", "e2e-password", "--format", "plain", "SHOW INDEXES YIELD name RETURN name ORDER BY name")
}

// testTools reads a label's indexes, creates an index on a writable database, refuses it on a stale precondition and undoes it, all against the real server, and previews a label.
func testTools(t *testing.T, base map[string]any) {
	binary := buildPlugin(t)
	config := map[string]any{}
	for k, v := range base {
		config[k] = v
	}
	sku := map[string]any{"database": "neo4j", "label": "Product", "property": "sku"}

	// Without writable_databases, no change is planned.
	denied := call(t, binary, base, "plan", toolRequest("create_index", sku, ""), nil)
	if denied.Code != "PermissionDenied" {
		t.Errorf("create_index without writable_databases answered %q (%s), want PermissionDenied", denied.Code, denied.Error)
	}

	config["writable_databases"] = []any{"neo4j"}
	status := call(t, binary, config, "execute", toolRequest("index_status", map[string]any{"database": "neo4j", "entity": "node_label", "name": "Product"}, ""), nil)
	if status.Error != "" {
		t.Fatalf("index_status: %s", status.Error)
	}
	if !strings.Contains(string(status.Result.Output), `"name":"product_title"`) || !strings.Contains(string(status.Result.Output), `"state":"ONLINE"`) {
		t.Errorf("index_status for Product: %s, want product_title online", status.Result.Output)
	}

	plan := call(t, binary, config, "plan", toolRequest("create_index", sku, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning create_index: %s", plan.Error)
	}
	if plan.Plan.Target != "mrn://asset/node-label/neo4j@"+zone+"/neo4j.product" {
		t.Errorf("create_index targets %s, want the Product label", plan.Plan.Target)
	}
	stale := call(t, binary, config, "execute", toolRequest("create_index", sku, "sha256:0000"), nil)
	if stale.Code != "FailedPrecondition" {
		t.Errorf("executing on a stale precondition answered %q (%s), want FailedPrecondition", stale.Code, stale.Error)
	}
	if strings.Contains(indexNames(t), "marmot_Product_sku") {
		t.Fatalf("the index exists before the planned execution")
	}
	done := call(t, binary, config, "execute", toolRequest("create_index", sku, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("executing create_index: %s", done.Error)
	}
	if !strings.Contains(indexNames(t), "marmot_Product_sku") {
		t.Errorf("after create_index the server has no marmot_Product_sku index")
	}
	explain := call(t, binary, config, "execute", toolRequest("explain_property_lookup", sku, ""), nil)
	if explain.Error != "" {
		t.Fatalf("explain_property_lookup: %s", explain.Error)
	}
	if done.Result.Undo == nil || done.Result.Undo.Tool != "drop_index" {
		t.Fatalf("create_index undo %+v, want drop_index", done.Result.Undo)
	}
	undoPlan := call(t, binary, config, "plan", toolRequest(done.Result.Undo.Tool, done.Result.Undo.Params, ""), nil)
	if undoPlan.Error != "" {
		t.Fatalf("planning the undo: %s", undoPlan.Error)
	}
	undone := call(t, binary, config, "execute", toolRequest(done.Result.Undo.Tool, done.Result.Undo.Params, undoPlan.Plan.Precondition), nil)
	if undone.Error != "" {
		t.Fatalf("executing the undo: %s", undone.Error)
	}
	if strings.Contains(indexNames(t), "marmot_Product_sku") {
		t.Errorf("after the undo the server still has marmot_Product_sku")
	}

	preview := call(t, binary, config, "preview", nil, map[string]any{
		"type": "Node Label", "metadata": map[string]any{"database": "neo4j", "label": "Product"},
	})
	if preview.Error != "" {
		t.Fatalf("previewing Product: %s", preview.Error)
	}
	if fmt.Sprint(preview.Columns) != "[price sku title]" || len(preview.Rows) != 2 {
		t.Errorf("preview of Product: columns %v rows %v, want price, sku and title for two nodes", preview.Columns, preview.Rows)
	}
}
