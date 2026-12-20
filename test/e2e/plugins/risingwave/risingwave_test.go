//go:build e2e

// Package risingwave tests the risingwave plugin against RisingWave in single-node mode, seeded from fixture/seed.sql with tables, a datagen and a Kafka source, chained materialized views and sinks into PostgreSQL, Kafka and a blackhole. The postgresql plugin catalogues the warehouse database the PostgreSQL sink writes in the same zone first, so that sink's edge lands on a real asset. It runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then a second run changes nothing, a data query runs through Marmot, tools and a preview run over the plugin protocol with fixture/toolcall, the source going down fails a run without withdrawing anything, and dropping a sink removes its asset and edges.
package risingwave

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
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

var zone = harness.UniqueName("e2e-rw")

var fx = harness.NewFixture("risingwave")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// rwsql runs a SQL file against a RisingWave database through the PostgreSQL container's psql, since the RisingWave image has none.
func rwsql(t *testing.T, database string, stdin []byte, args ...string) string {
	t.Helper()
	cmd := append([]string{"psql", "-q", "-v", "ON_ERROR_STOP=1", "-h", "risingwave", "-p", "4566", "-U", "root", "-d", database}, args...)
	return fx.Exec(t, "postgres", stdin, cmd...)
}

func buildPlugin(t *testing.T) string {
	t.Helper()
	out := filepath.Join(t.TempDir(), "marmot-plugin-risingwave")
	cmd := exec.Command("go", "build", "-o", out, ".")
	cmd.Dir = fx.Path("../../../../plugins/risingwave")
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
		Before       json.RawMessage `json:"before"`
		After        json.RawMessage `json:"after"`
		Precondition string          `json:"precondition"`
	} `json:"plan"`
	Result *struct {
		Target  string          `json:"target"`
		Summary string          `json:"summary"`
		After   json.RawMessage `json:"after"`
		Output  json.RawMessage `json:"output"`
		Undo    *struct {
			Tool   string         `json:"tool"`
			Params map[string]any `json:"params"`
		} `json:"undo"`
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

func TestRisingWave(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	// The Kafka source and sink validate their topics when they are created.
	fx.Exec(t, "redpanda", nil, "rpk", "topic", "create", "rw_events", "rw_clicks_out")
	rwsql(t, "dev", fx.File(t, "fixture/seed.sql"))
	rwsql(t, "dev", nil, "-c", "CREATE DATABASE analytics")
	rwsql(t, "analytics", fx.File(t, "fixture/seed_analytics.sql"))
	if harness.Breaking() {
		rwsql(t, "dev", fx.File(t, "fixture/break.sql"))
	}

	pgPort, err := strconv.Atoi(fx.Port(t, "postgres", 5432))
	if err != nil {
		t.Fatal(err)
	}
	port := fx.Port(t, "risingwave", 4566)
	rwPort, err := strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}

	// The warehouse's own pipeline, in the same zone, so the PostgreSQL sink's edge resolves.
	wh := c.CreatePipeline(t, harness.UniqueName("e2e-rw-warehouse"), "postgresql", map[string]any{
		"host": "127.0.0.1", "port": pgPort, "user": "warehouse", "password": "warehouse", "ssl_mode": "disable", "zone": zone,
		"filter": map[string]any{"exclude": []string{"^postgres$"}},
	})
	t.Cleanup(func() { c.DeletePipeline(t, wh.ID) })
	harness.RequireSucceeded(t, c.RunPipeline(t, wh.ID, 3*time.Minute))

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": port, "ZONE": zone})
	// RisingWave reaches PostgreSQL and Redpanda by their compose names, which no pipeline binds, so connector_zones maps them.
	config := map[string]any{
		"host": "127.0.0.1", "port": rwPort, "user": "root", "zone": zone,
		"connector_zones": map[string]any{"postgres:5432": zone, "redpanda:9092": zone},
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-risingwave"), "risingwave", config)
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

	// Removal: dropping a sink removes its asset and every edge touching it.
	rwsql(t, "dev", fx.File(t, "fixture/remove.sql"))
	gone := "mrn://asset/sink/risingwave@" + zone + "/dev.shop.order_totals_blackhole"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a sink deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// testQuery runs a data query through Marmot against a queryable pipeline for the same cluster: the join reads a table and a materialized view, which the EXPLAIN plan names, and a write is refused.
func testQuery(t *testing.T, c *harness.Client, config map[string]any) {
	name := harness.UniqueName("e2e-risingwave-query")
	var qp struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/ingestion/schedules", map[string]any{
		"name": name, "plugin_id": "risingwave", "config": config, "cron_expression": "", "enabled": false, "queryable": true,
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
		"source": name, "statement": "SELECT c.name, t.orders FROM shop.customers c JOIN shop.order_totals t ON t.customer_id = c.id ORDER BY c.name",
	}, http.StatusOK, &res)

	if len(res.Columns) != 2 || res.Columns[0].Name != "name" || res.Columns[1].Name != "orders" {
		t.Errorf("columns %+v, want name and orders", res.Columns)
	}
	// fixture/seed.sql: Ada placed two orders, Grace one and Edsger none.
	if got := fmt.Sprint(res.Rows); got != "[[Ada 2] [Grace 1]]" {
		t.Errorf("rows %s, want [[Ada 2] [Grace 1]]", got)
	}
	wantMRNs := []string{
		"mrn://asset/materialized-view/risingwave@" + zone + "/dev.shop.order_totals",
		"mrn://asset/table/risingwave@" + zone + "/dev.shop.customers",
	}
	got := map[string]bool{}
	for _, m := range res.ReferencedMRNs {
		got[m] = true
	}
	if len(res.ReferencedMRNs) != len(wantMRNs) || !got[wantMRNs[0]] || !got[wantMRNs[1]] {
		t.Errorf("referenced MRNs %v, want %v from the EXPLAIN plan", res.ReferencedMRNs, wantMRNs)
	}

	r := c.Do(t, http.MethodPost, "/api/v1/query/run", map[string]any{"source": name, "statement": "DELETE FROM shop.customers"})
	if r.Status == http.StatusOK {
		t.Errorf("a DELETE ran through Marmot")
	}
	if n := strings.TrimSpace(rwsql(t, "dev", nil, "-At", "-c", "SELECT count(*) FROM shop.customers")); n != "3" {
		t.Errorf("shop.customers holds %s rows after the refused DELETE, want 3", n)
	}
}

// testTools runs a read tool, a source pause that is refused without an allow-list entry and on a stale precondition, runs on the planned one and is undone by its inverse, and a preview, over the plugin protocol against the real cluster.
func testTools(t *testing.T, config map[string]any) {
	binary := buildPlugin(t)
	clicks := map[string]any{"database": "dev", "schema": "shop", "name": "clicks"}

	desc := call(t, binary, config, "execute", toolRequest("describe_streaming_job", map[string]any{"database": "dev", "schema": "shop", "name": "page_views"}, ""), nil)
	if desc.Error != "" {
		t.Fatalf("describe_streaming_job: %s", desc.Error)
	}
	var job struct {
		Type      string `json:"type"`
		Status    string `json:"status"`
		Fragments []struct {
			Kinds []string `json:"kinds"`
		} `json:"fragments"`
	}
	if err := json.Unmarshal(desc.Result.Output, &job); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, f := range job.Fragments {
		for _, k := range f.Kinds {
			kinds[k] = true
		}
	}
	// page_views reads the clicks source itself, so its job has a source fragment and a materialized view fragment.
	if job.Type != "materialized view" || job.Status != "CREATED" || !kinds["SOURCE"] || !kinds["MVIEW"] {
		t.Errorf("describe_streaming_job answered %s", desc.Result.Output)
	}

	if refused := call(t, binary, config, "plan", toolRequest("pause_source", clicks, ""), nil); refused.Code != "FailedPrecondition" {
		t.Errorf("pausing a source not in tools.sources answered %q %q, want FailedPrecondition", refused.Code, refused.Error)
	}
	allowed := map[string]any{"tools": map[string]any{"sources": []string{"dev.shop.clicks"}}}
	for k, v := range config {
		allowed[k] = v
	}
	plan := call(t, binary, allowed, "plan", toolRequest("pause_source", clicks, ""), nil)
	if plan.Error != "" {
		t.Fatalf("planning pause_source: %s", plan.Error)
	}
	if stale := call(t, binary, allowed, "execute", toolRequest("pause_source", clicks, "v1:stale"), nil); stale.Code != "FailedPrecondition" {
		t.Errorf("a pause on a stale precondition answered %q %q, want FailedPrecondition", stale.Code, stale.Error)
	}
	paused := call(t, binary, allowed, "execute", toolRequest("pause_source", clicks, plan.Plan.Precondition), nil)
	if paused.Error != "" {
		t.Fatalf("executing pause_source: %s", paused.Error)
	}
	// Both jobs reading clicks, page_views and clicks_kafka, now hold their source fragments at 0.
	if limits := strings.Fields(rwsql(t, "dev", nil, "-At", "-c", "SELECT rate_limit FROM rw_catalog.rw_rate_limit WHERE node_name LIKE '%SOURCE%' ORDER BY fragment_id")); !reflect.DeepEqual(limits, []string{"0", "0"}) {
		t.Errorf("source rate limits after the pause are %v, want two at 0", limits)
	}
	if paused.Result.Undo == nil || paused.Result.Undo.Tool != "resume_source" {
		t.Fatalf("pause_source returned undo %+v, want resume_source", paused.Result.Undo)
	}
	resumePlan := call(t, binary, allowed, "plan", toolRequest("resume_source", paused.Result.Undo.Params, ""), nil)
	if resumePlan.Error != "" {
		t.Fatalf("planning resume_source: %s", resumePlan.Error)
	}
	resumed := call(t, binary, allowed, "execute", toolRequest("resume_source", paused.Result.Undo.Params, resumePlan.Plan.Precondition), nil)
	if resumed.Error != "" {
		t.Fatalf("executing resume_source: %s", resumed.Error)
	}
	if limits := strings.TrimSpace(rwsql(t, "dev", nil, "-At", "-c", "SELECT count(*) FROM rw_catalog.rw_rate_limit")); limits != "0" {
		t.Errorf("%s rate limits remain after resuming, want none", limits)
	}

	preview := call(t, binary, config, "preview", nil, map[string]any{"name": "customers", "metadata": map[string]any{"database": "dev", "schema": "shop", "table_name": "customers", "object_type": "table"}})
	if preview.Error != "" {
		t.Fatalf("preview: %s", preview.Error)
	}
	if wantCols := []string{"id", "name", "country"}; !reflect.DeepEqual(preview.Columns, wantCols) {
		t.Errorf("preview columns %v, want %v", preview.Columns, wantCols)
	}
	if len(preview.Rows) != 3 {
		t.Errorf("preview returned %d rows, want 3", len(preview.Rows))
	}
}
