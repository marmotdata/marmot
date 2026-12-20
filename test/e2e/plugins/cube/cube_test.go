//go:build e2e

// Package cube tests the cube plugin against Cube Core in development mode over a small PostgreSQL, with the data model in fixture/model. The postgresql plugin catalogues the same database in the same zone first, so the cube plugin's table edges land on real assets. It runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then a second run changes nothing, tools and a preview run over the plugin protocol with fixture/toolcall, the source going down fails a run without withdrawing anything, and removing a cube's model file removes its asset and edges.
package cube

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-cube")

var fx = harness.NewFixture("cube")

const apiSecret = "e2e-cube-api-secret-0123456789abcdef"

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-cube")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/cube")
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
		Target  string          `json:"target"`
		Summary string          `json:"summary"`
		After   json.RawMessage `json:"after"`
		Output  json.RawMessage `json:"output"`
	} `json:"result"`
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
	Error   string   `json:"error"`
	Code    string   `json:"code"`
}

// call runs one plugin call through fixture/toolcall, in a fresh plugin process as the host does.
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

func TestCube(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	pgPort, err := strconv.Atoi(fx.Port(t, "postgres", 5432))
	if err != nil {
		t.Fatal(err)
	}
	base := "http://127.0.0.1:" + fx.Port(t, "cube", 4000)

	if harness.Breaking() {
		// Break: the orders cube's description changes.
		fx.Exec(t, "cube", nil, "sed", "-i", "s/Orders placed in the shop, one row per order./Every order./", "/cube/conf/model/cubes/orders.yml")
		// Dev mode recompiles the model on the next request.
		time.Sleep(2 * time.Second)
	}

	// The warehouse's own pipeline, in the same zone, so the cube plugin's table edges resolve.
	wh := c.CreatePipeline(t, harness.UniqueName("e2e-cube-warehouse"), "postgresql", map[string]any{
		"host": "127.0.0.1", "port": pgPort, "user": "shop", "password": "shop", "ssl_mode": "disable", "zone": zone,
		"filter": map[string]any{"exclude": []string{"^postgres$"}},
	})
	t.Cleanup(func() { c.DeletePipeline(t, wh.ID) })
	harness.RequireSucceeded(t, c.RunPipeline(t, wh.ID, 3*time.Minute))

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	config := map[string]any{
		"base_url": base, "api_secret": apiSecret, "zone": zone,
		"db_type": "postgres", "db_name": "shop", "db_host": "postgres", "warehouse_zone": zone,
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-cube"), "cube", config)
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

	t.Run("Tools", func(t *testing.T) { testTools(t, config) })

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting line_items' model file drops the cube from Cube's meta, so its asset and every edge touching it go.
	fx.Exec(t, "cube", nil, "rm", "/cube/conf/model/cubes/line_items.yml")
	time.Sleep(2 * time.Second)
	gone := "mrn://asset/cube/cube@" + zone + "/line_items"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after removing a cube deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// testTools runs the two read tools, a pre-aggregation build planned and executed against Cube, and a preview, over the plugin protocol.
func testTools(t *testing.T, config map[string]any) {
	binary := buildPlugin(t)

	q := call(t, binary, config, "execute", toolRequest("run_semantic_query", map[string]any{
		"measures": "orders.count", "dimensions": "orders.status", "order_by": "orders.status", "limit": 10,
	}, ""), nil)
	if q.Error != "" {
		t.Fatalf("run_semantic_query: %s", q.Error)
	}
	var out struct {
		Rows [][]any `json:"rows"`
	}
	if err := json.Unmarshal(q.Result.Output, &out); err != nil {
		t.Fatal(err)
	}
	// fixture/seed.sql: one cancelled, two completed and one pending order. Cube returns PostgreSQL counts as strings.
	if wantRows := [][]any{{"cancelled", "1"}, {"completed", "2"}, {"pending", "1"}}; !reflect.DeepEqual(out.Rows, wantRows) {
		t.Errorf("run_semantic_query rows %v, want %v", out.Rows, wantRows)
	}

	bad := call(t, binary, config, "execute", toolRequest("run_semantic_query", map[string]any{"measures": "orders.revenue"}, ""), nil)
	if bad.Code != "FailedPrecondition" {
		t.Errorf("a query naming a measure the model lacks answered %q %q, want FailedPrecondition", bad.Code, bad.Error)
	}

	sql := call(t, binary, config, "execute", toolRequest("get_generated_sql", map[string]any{"measures": "customers.count", "dimensions": "customers.country"}, ""), nil)
	if sql.Error != "" {
		t.Fatalf("get_generated_sql: %s", sql.Error)
	}
	var gen struct {
		SQL string `json:"sql"`
	}
	if err := json.Unmarshal(sql.Result.Output, &gen); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(gen.SQL, "shop.customers") {
		t.Errorf("generated SQL %q does not read shop.customers", gen.SQL)
	}

	// Builds are refused until the pipeline allows them.
	build := toolRequest("build_pre_aggregation", map[string]any{"pre_aggregation": "orders.daily_by_status"}, "")
	if refused := call(t, binary, config, "plan", build, nil); refused.Code != "FailedPrecondition" {
		t.Errorf("a build without allow_pre_aggregation_builds answered %q %q, want FailedPrecondition", refused.Code, refused.Error)
	}
	allowed := map[string]any{"allow_pre_aggregation_builds": true}
	for k, v := range config {
		allowed[k] = v
	}
	plan := call(t, binary, allowed, "plan", build, nil)
	if plan.Error != "" {
		t.Fatalf("planning build_pre_aggregation: %s", plan.Error)
	}
	if stale := call(t, binary, allowed, "execute", toolRequest("build_pre_aggregation", map[string]any{"pre_aggregation": "orders.daily_by_status"}, "v1:stale"), nil); stale.Code != "FailedPrecondition" {
		t.Errorf("a build on a stale precondition answered %q %q, want FailedPrecondition", stale.Code, stale.Error)
	}
	done := call(t, binary, allowed, "execute", toolRequest("build_pre_aggregation", map[string]any{"pre_aggregation": "orders.daily_by_status"}, plan.Plan.Precondition), nil)
	if done.Error != "" {
		t.Fatalf("executing build_pre_aggregation: %s", done.Error)
	}
	// Four rows over two months build in well under the tool's wait.
	if !strings.Contains(done.Result.Summary, "1 done") {
		t.Errorf("build summary %q, want one job done", done.Result.Summary)
	}

	name := "orders"
	preview := call(t, binary, config, "preview", nil, map[string]any{"name": name, "metadata": map[string]any{"cube_name": name}})
	if preview.Error != "" {
		t.Fatalf("preview: %s", preview.Error)
	}
	// Public members only: status and created_at, then count and total_amount; one row per order, since each has its own created_at.
	if wantCols := []string{"status", "created_at", "count", "total_amount"}; !reflect.DeepEqual(preview.Columns, wantCols) {
		t.Errorf("preview columns %v, want %v", preview.Columns, wantCols)
	}
	if len(preview.Rows) != 4 {
		t.Errorf("preview returned %d rows, want 4", len(preview.Rows))
	}
}
