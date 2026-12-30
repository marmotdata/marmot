//go:build e2e

// Package dbt tests the dbt plugin: it copies checked-in dbt 1.9 target artefacts (manifest.json v12, catalog.json, run_results.json for a postgres project) into the directory Marmot lets plugins read, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that a seed dropped from the manifest is removed.
package dbt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone and targetZone are unique per test run, so runs against a reused Marmot never see each other's assets: zone names the dbt project, targetZone the warehouse it builds into.
var (
	zone       = harness.UniqueName("e2e-dbt")
	targetZone = harness.UniqueName("e2e-dbt-wh")
)

var fx = harness.NewFixture("dbt")

// stage copies the checked-in target directory into a fresh directory under the stack's files directory and returns it.
func stage(t *testing.T, c *harness.Client) string {
	t.Helper()
	files := c.T.Var("MARMOT_E2E_FILES_DIR")
	if files == "" {
		t.Fatalf("the target env file names no MARMOT_E2E_FILES_DIR, the directory Marmot lets plugins read")
	}
	dir, err := os.MkdirTemp(files, "dbt-")
	if err != nil {
		t.Fatalf("making a fixture directory: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	for _, name := range []string{"manifest.json", "catalog.json", "run_results.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), fx.File(t, "fixture/target/"+name), 0o600); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}
	return dir
}

// editManifest decodes the staged manifest.json, lets fn change it and writes it back.
func editManifest(t *testing.T, dir string, fn func(m map[string]any)) {
	t.Helper()
	path := filepath.Join(dir, "manifest.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading manifest: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("decoding manifest: %v", err)
	}
	fn(m)
	out, _ := json.Marshal(m)
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatalf("writing manifest: %v", err)
	}
}

func vars(dir string) map[string]string {
	return map[string]string{"ZONE": zone, "TZONE": targetZone, "DIR": dir}
}

// assertDBTSchema checks schema.dbt of each asset in expected_schema.json exactly and in order: the plugin sorts columns by the catalog's index (source.go sortColumns), so the order is part of what it promises. Every placeholder must be one the test sets, and columns are compared as decoded JSON objects, so an extra key fails too.
func assertDBTSchema(t *testing.T, c *harness.Client, v map[string]string) {
	t.Helper()
	raw := os.Expand(string(fx.File(t, "expected_schema.json")), func(k string) string {
		val, ok := v[k]
		if !ok {
			t.Fatalf("expected_schema.json uses ${%s} but the test gives no value for it", k)
		}
		return val
	})
	var want map[string][]map[string]any
	if err := json.Unmarshal([]byte(raw), &want); err != nil {
		t.Fatalf("decoding expected_schema.json: %v", err)
	}
	for mrn, cols := range want {
		a := c.AssetByMRN(t, mrn)
		if a == nil {
			t.Errorf("asset %s is not in Marmot", mrn)
			continue
		}
		var got []map[string]any
		if err := json.Unmarshal([]byte(a.Schema["dbt"]), &got); err != nil {
			t.Errorf("%s: schema.dbt is not a JSON column list: %v (%q)", mrn, err, a.Schema["dbt"])
			continue
		}
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(cols)
		if string(g) != string(w) {
			t.Errorf("%s: schema.dbt differs\n got: %s\nwant: %s", mrn, g, w)
		}
	}
}

func checkFirstRun(t *testing.T, c *harness.Client, run *harness.JobRun, want *harness.Expected) {
	t.Helper()
	harness.AssertRunAssets(t, c, run, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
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
}

func TestDBT(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	dir := stage(t, c)
	if harness.Breaking() {
		// stg_orders becomes a table, so its warehouse asset changes type and MRN.
		editManifest(t, dir, func(m map[string]any) {
			node := m["nodes"].(map[string]any)["model.shop.stg_orders"].(map[string]any)
			node["config"].(map[string]any)["materialized"] = "table"
		})
	}

	v := vars(dir)
	want := harness.LoadExpected(t, fx.Path("expected.json"), v)

	// Every option is set: the documented true defaults are never applied (see TestDBTDocumentedDefaults).
	p := c.CreatePipeline(t, harness.UniqueName("e2e-dbt"), "dbt", map[string]any{
		"target_path": dir, "project_name": "shop", "environment": "ci",
		"include_manifest": true, "include_catalog": true, "include_run_results": true, "include_sources_json": false, "include_facts": true,
		"discover_models": true, "discover_sources": true, "discover_tests": false,
		"zone": zone, "target_zone": targetZone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	checkFirstRun(t, c, run, want)
	assertDBTSchema(t, c, v)
	if t.Failed() {
		return
	}

	// Second run over the same artefacts: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.HideFile(dir))

	// Removal: the seed leaves the project, so its asset is withdrawn and deleted.
	editManifest(t, dir, func(m map[string]any) {
		delete(m["nodes"].(map[string]any), "seed.shop.country_codes")
	})
	gone := "mrn://asset/table/postgresql@" + targetZone + "/warehouse.analytics.country_codes"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a seed deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// TestDBTDocumentedDefaults runs the plugin with only the required options and the zones, relying on the documented defaults (include_manifest, include_catalog, discover_models and discover_sources true, environment production, include_run_results false). It expects the same assets as TestDBT, each carrying environment production.
func TestDBTDocumentedDefaults(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	dir := stage(t, c)
	want := harness.LoadExpected(t, fx.Path("expected.json"), vars(dir))

	z := harness.UniqueName("e2e-dbt-defaults")
	tz := z + "-wh"
	rezone := func(m string) string {
		return strings.Replace(strings.Replace(m, "@"+zone+"/", "@"+z+"/", 1), "@"+targetZone+"/", "@"+tz+"/", 1)
	}
	for i := range want.Assets {
		want.Assets[i].MRN = rezone(want.Assets[i].MRN)
	}
	// AssertRunAssets compares the run's lineage entities too, so the edges move to the new zones with their assets.
	for i := range want.Lineage {
		want.Lineage[i].Source, want.Lineage[i].Target = rezone(want.Lineage[i].Source), rezone(want.Lineage[i].Target)
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-dbt-defaults"), "dbt", map[string]any{
		"target_path": dir, "project_name": "shop", "zone": z, "target_zone": tz,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	for _, a := range want.Assets {
		if _, ok := a.Metadata["environment"]; !ok {
			continue
		}
		got := c.AssetByMRN(t, a.MRN)
		if got == nil {
			continue
		}
		if env := got.Metadata["environment"]; env != "production" {
			t.Errorf("%s: metadata.environment = %v, want the documented default production", a.MRN, env)
		}
	}
}
