//go:build e2e

// Package deltalake tests the deltalake plugin: it copies the checked-in Delta tables (transaction logs only, which is all the plugin reads) into the directory Marmot lets plugins read, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that a table dropped from the pipeline's table_paths is removed.
package deltalake

import (
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-delta")

var fx = harness.NewFixture("deltalake")

// copyTree copies the checked-in fixture directory src into dst.
func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o600)
	})
	if err != nil {
		t.Fatalf("copying %s to %s: %v", src, dst, err)
	}
}

func TestDeltaLake(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	files := c.T.Var("MARMOT_E2E_FILES_DIR")
	if files == "" {
		t.Fatalf("the target env file names no MARMOT_E2E_FILES_DIR, the directory Marmot lets plugins read")
	}

	dir, err := os.MkdirTemp(files, "deltalake-")
	if err != nil {
		t.Fatalf("making a fixture directory: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	copyTree(t, fx.Path("fixture/tables"), dir)
	if harness.Breaking() {
		// A later DELETE commit takes a data file out of orders, so its file count, size and version change.
		copyTree(t, fx.Path("fixture/break"), filepath.Join(dir, "orders", "_delta_log"))
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"DIR": dir, "ZONE": zone})

	name := harness.UniqueName("e2e-deltalake")
	config := map[string]any{"table_paths": []string{filepath.Join(dir, "orders"), filepath.Join(dir, "customers")}, "zone": zone}
	p := c.CreatePipeline(t, name, "deltalake", config)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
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
	if t.Failed() {
		return
	}

	// Second run over the same logs: nothing new, nothing deleted, same catalog.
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

	// Removal: the plugin only reads the paths it is given, so a table leaves the lake for this pipeline when its path leaves table_paths; its asset is withdrawn and deleted.
	config["table_paths"] = []string{filepath.Join(dir, "orders")}
	c.JSON(t, http.MethodPut, "/api/v1/ingestion/schedules/"+p.ID, map[string]any{
		"name": name, "plugin_id": "deltalake", "config": config, "cron_expression": "", "enabled": false,
	}, http.StatusOK, nil)
	gone := "mrn://asset/table/delta-lake@" + zone + "/customers"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a table path deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
