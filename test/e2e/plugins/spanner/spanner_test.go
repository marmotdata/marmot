//go:build e2e

// Package spanner tests the spanner plugin against the Cloud Spanner emulator: it seeds an instance, a GoogleSQL database and a PostgreSQL-dialect database from fixture/seed.json through the emulator's REST API, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing, data queries in both dialects run through Marmot and a write is refused, tools and a preview answer over the plugin protocol with fixture/toolcall, the source going down fails a run without withdrawing anything, and dropping a table removes its asset.
package spanner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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
var zone = harness.UniqueName("e2e-spanner")

var fx = harness.NewFixture("spanner")

const project = "e2e-project"

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

type fixture struct {
	Instances []struct {
		ID          string            `json:"id"`
		DisplayName string            `json:"display_name"`
		NodeCount   int               `json:"node_count"`
		Labels      map[string]string `json:"labels"`
	} `json:"instances"`
	Databases []struct {
		Instance string   `json:"instance"`
		ID       string   `json:"id"`
		Dialect  string   `json:"dialect"`
		DDL      []string `json:"ddl"`
		Rows     []struct {
			Table   string   `json:"table"`
			Columns []string `json:"columns"`
			Values  [][]any  `json:"values"`
		} `json:"rows"`
	} `json:"databases"`
	DDL []struct {
		Instance   string   `json:"instance"`
		Database   string   `json:"database"`
		Statements []string `json:"statements"`
	} `json:"ddl"`
}

// rest calls the emulator's REST gateway and decodes the answer, waiting out a long-running operation that is not yet done.
func rest(t *testing.T, base, method, path string, body any) map[string]any {
	t.Helper()
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+"/v1/"+path, payload)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, raw)
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%s %s answered %s: %v", method, path, raw, err)
	}
	if name, ok := out["name"].(string); ok && strings.Contains(name, "/operations/") {
		for i := 0; out["done"] != true; i++ {
			if i > 100 {
				t.Fatalf("operation %s did not finish", name)
			}
			time.Sleep(100 * time.Millisecond)
			out = rest(t, base, http.MethodGet, name, nil)
		}
		if e, ok := out["error"]; ok {
			t.Fatalf("operation %s failed: %v", name, e)
		}
	}
	return out
}

// apply seeds the emulator with one fixture file.
func apply(t *testing.T, base, file string) {
	t.Helper()
	raw, err := os.ReadFile(fx.Path(file))
	if err != nil {
		t.Fatal(err)
	}
	var f fixture
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	p := "projects/" + project
	for _, in := range f.Instances {
		rest(t, base, http.MethodPost, p+"/instances", map[string]any{"instanceId": in.ID, "instance": map[string]any{
			"config": p + "/instanceConfigs/emulator-config", "displayName": in.DisplayName, "nodeCount": in.NodeCount, "labels": in.Labels,
		}})
	}
	for _, db := range f.Databases {
		parent := p + "/instances/" + db.Instance + "/databases"
		create := map[string]any{"createStatement": "CREATE DATABASE `" + db.ID + "`"}
		if db.Dialect == "POSTGRESQL" {
			create = map[string]any{"createStatement": `CREATE DATABASE "` + db.ID + `"`, "databaseDialect": "POSTGRESQL"}
		}
		rest(t, base, http.MethodPost, parent, create)
		if len(db.DDL) > 0 {
			rest(t, base, http.MethodPatch, parent+"/"+db.ID+"/ddl", map[string]any{"statements": db.DDL})
		}
		if len(db.Rows) > 0 {
			session := rest(t, base, http.MethodPost, parent+"/"+db.ID+"/sessions", map[string]any{})["name"].(string)
			var mutations []any
			for _, r := range db.Rows {
				mutations = append(mutations, map[string]any{"insertOrUpdate": map[string]any{"table": r.Table, "columns": r.Columns, "values": r.Values}})
			}
			rest(t, base, http.MethodPost, session+":commit", map[string]any{"singleUseTransaction": map[string]any{"readWrite": map[string]any{}}, "mutations": mutations})
		}
	}
	for _, d := range f.DDL {
		rest(t, base, http.MethodPatch, p+"/instances/"+d.Instance+"/databases/"+d.Database+"/ddl", map[string]any{"statements": d.Statements})
	}
}

func TestSpanner(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	grpcHost := "127.0.0.1:" + fx.Port(t, "spanner", 9010)
	restBase := "http://127.0.0.1:" + fx.Port(t, "spanner", 9020)
	apply(t, restBase, "fixture/seed.json")
	if harness.Breaking() {
		apply(t, restBase, "fixture/break.json")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	config := map[string]any{"project_id": project, "emulator_host": grpcHost, "instances": []string{"e2e-inst"}, "zone": zone}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-spanner"), "spanner", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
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

	// Second run over the same fixture: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	t.Run("Query", func(t *testing.T) { testQuery(t, c, grpcHost) })
	t.Run("Tools", func(t *testing.T) { testTools(t, grpcHost) })

	// Source down: with the emulator unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: drop table Audit; its asset and its CONTAINS edge go.
	apply(t, restBase, "fixture/remove.json")
	gone := "mrn://asset/table/spanner@" + zone + "/e2e-project.e2e-inst.shop.audit"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

type queryResult struct {
	Columns []struct {
		Name string `json:"name"`
		Type string `json:"type"`
	} `json:"columns"`
	Rows           [][]any  `json:"rows"`
	RowCount       int64    `json:"row_count"`
	Truncated      bool     `json:"truncated"`
	ReferencedMRNs []string `json:"referenced_mrns"`
}

func querySource(t *testing.T, c *harness.Client, grpcHost, database string) string {
	t.Helper()
	name := harness.UniqueName("e2e-spanner-query-" + database)
	var qp struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{
		"name": name, "plugin_id": "spanner", "cron_expression": "", "enabled": false, "queryable": true,
		"config": map[string]any{"project_id": project, "emulator_host": grpcHost, "zone": zone, "instances": []string{"e2e-inst"}, "query_database": database},
	}, http.StatusCreated, &qp)
	t.Cleanup(func() { c.DeletePipeline(t, qp.ID) })
	return name
}

// testQuery runs data queries through Marmot in both dialects, with the preview statements the dataquery locator writes for each, and checks a write is refused. The emulator returns no query plans, so each query is planned as incomplete and covers the whole source.
func testQuery(t *testing.T, c *harness.Client, grpcHost string) {
	shop := querySource(t, c, grpcHost, "shop")
	var res queryResult
	c.JSON(t, http.MethodPost, "/api/v1/query/run", map[string]any{
		"source": shop, "statement": "SELECT CustomerId, Name FROM Customers ORDER BY CustomerId", "max_rows": 2,
	}, http.StatusOK, &res)
	if len(res.Columns) != 2 || res.Columns[0].Name != "CustomerId" || res.Columns[0].Type != "INT64" || res.Columns[1].Type != "STRING" {
		t.Errorf("columns %+v, want CustomerId INT64 and Name STRING", res.Columns)
	}
	if len(res.Rows) != 2 || !res.Truncated || fmt.Sprint(res.Rows) != "[[1 Ada] [2 Grace]]" {
		t.Errorf("rows %v (truncated %v), want [[1 Ada] [2 Grace]] and truncated", res.Rows, res.Truncated)
	}
	if len(res.ReferencedMRNs) != 1 || res.ReferencedMRNs[0] != "mrn://source/"+strings.ToLower(shop) {
		t.Errorf("referenced MRNs %v, want the whole source as the emulator gives no plan", res.ReferencedMRNs)
	}

	res = queryResult{}
	c.JSON(t, http.MethodPost, "/api/v1/query/run", map[string]any{"source": shop, "statement": "SELECT *\nFROM `Orders`\nLIMIT 10"}, http.StatusOK, &res)
	if len(res.Rows) != 3 {
		t.Errorf("GoogleSQL preview statement returned %d rows, want the 3 seeded orders", len(res.Rows))
	}

	ledger := querySource(t, c, grpcHost, "ledger")
	res = queryResult{}
	c.JSON(t, http.MethodPost, "/api/v1/query/run", map[string]any{"source": ledger, "statement": "SELECT *\nFROM \"regions\"\nLIMIT 10"}, http.StatusOK, &res)
	if fmt.Sprint(res.Rows) != "[[eu Europe]]" {
		t.Errorf("PostgreSQL preview statement returned %v, want [[eu Europe]]", res.Rows)
	}

	// A write is refused before it reaches Spanner.
	r := c.Do(t, http.MethodPost, "/api/v1/query/run", map[string]any{"source": shop, "statement": "DELETE FROM Orders WHERE true"})
	if r.Status == http.StatusOK {
		t.Errorf("a DELETE ran through Marmot")
	}
}

// buildPlugin builds the plugin binary from this tree for fixture/toolcall.
func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-spanner")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/spanner")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("building the plugin: %v\n%s", err, b)
	}
	return out
}

type toolAnswer struct {
	Plan *struct {
		Target       string `json:"target"`
		Precondition string `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		Target string          `json:"target"`
		Output json.RawMessage `json:"output"`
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

func toolRequest(tool string, params map[string]any) map[string]any {
	return map[string]any{"tool": tool, "params": params, "identity": "e2e@example.com", "origin": "task_run:e2e"}
}

// testTools reads a database's DDL from the emulator, previews a table, and checks a backup of a database outside tools.backup_databases is refused. The emulator implements neither backups nor database operations, so the backup itself and the other reads are covered by the plugin's unit tests.
func testTools(t *testing.T, grpcHost string) {
	binary := buildPlugin(t)
	config := map[string]any{"project_id": project, "emulator_host": grpcHost, "zone": zone, "instances": []string{"e2e-inst"}}
	shop := map[string]any{"instance": "e2e-inst", "database": "shop"}

	ddl := call(t, binary, config, "execute", toolRequest("get_database_ddl", shop), nil)
	if ddl.Error != "" {
		t.Fatalf("get_database_ddl: %s", ddl.Error)
	}
	var out struct {
		Statements []string `json:"statements"`
	}
	if err := json.Unmarshal(ddl.Result.Output, &out); err != nil {
		t.Fatalf("get_database_ddl output %s: %v", ddl.Result.Output, err)
	}
	joined := strings.Join(out.Statements, "\n")
	for _, want := range []string{"CREATE TABLE Customers", "INTERLEAVE IN PARENT Customers ON DELETE CASCADE", "CREATE CHANGE STREAM OrdersStream"} {
		if !strings.Contains(joined, want) {
			t.Errorf("get_database_ddl has no %q in %s", want, joined)
		}
	}
	if ddl.Result.Target != "mrn://asset/database/spanner@"+zone+"/e2e-project.e2e-inst.shop" {
		t.Errorf("get_database_ddl targets %s", ddl.Result.Target)
	}

	refused := call(t, binary, config, "plan", toolRequest("create_backup", shop), nil)
	if refused.Code != "PermissionDenied" {
		t.Errorf("planning a backup outside tools.backup_databases answered %q (%s), want PermissionDenied", refused.Code, refused.Error)
	}

	preview := call(t, binary, config, "preview", nil, map[string]any{"type": "Table", "providers": []string{"Spanner"}, "metadata": map[string]any{
		"instance_id": "e2e-inst", "database_id": "shop", "table_name": "Products", "dialect": "GOOGLE_STANDARD_SQL",
	}})
	if preview.Error != "" {
		t.Fatalf("preview: %s", preview.Error)
	}
	if strings.Join(preview.Columns, ",") != "ProductId,Title" || fmt.Sprint(preview.Rows) != "[[p-1 Kettle] [p-2 Toaster]]" {
		t.Errorf("preview of Products: %v %v", preview.Columns, preview.Rows)
	}
}
