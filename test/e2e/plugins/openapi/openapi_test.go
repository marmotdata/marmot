//go:build e2e

// Package openapi runs the openapi plugin through Marmot over a copy of the checked-in specs in fixture/specs and checks what lands against expected.json, then that a second run changes nothing and that deleting one spec removes its service and endpoints.
package openapi

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-openapi")

var fx = harness.NewFixture("openapi")

// workDir makes a directory this run owns under the stack's files directory, the one path stack.sh lists in plugins.allowed_file_paths, because Marmot refuses plugin file settings outside it.
func workDir(t *testing.T) string {
	t.Helper()
	root := filepath.Join(filepath.Dir(harness.EnvPath()), "files")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("%s the stack has no files directory for plugins to read (%v)", harness.InfraPrefix, err)
	}
	dir, err := os.MkdirTemp(root, "openapi-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// copyDir copies the fixture specs to a directory this run owns, so the removal step never touches the checked-in files.
func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("reading %s: %v", src, err)
	}
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatalf("reading %s: %v", e.Name(), err)
		}
		if err := os.WriteFile(filepath.Join(dst, e.Name()), b, 0o644); err != nil {
			t.Fatalf("writing %s: %v", e.Name(), err)
		}
	}
}

func TestOpenAPI(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)

	dir := workDir(t)
	copyDir(t, fx.Path("fixture/specs"), dir)
	if harness.Breaking() {
		if err := os.WriteFile(filepath.Join(dir, "petstore.yaml"), fx.File(t, "fixture/break-petstore.yaml"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-openapi"), "openapi", map[string]any{
		"spec_path": dir, "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 2*time.Minute)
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

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.HideFile(dir))

	// Removal: delete the orders spec; its service and its one endpoint go.
	if err := os.Remove(filepath.Join(dir, "orders.yaml")); err != nil {
		t.Fatal(err)
	}
	gone := []string{
		"mrn://asset/service/openapi@" + zone + "/orders-e2e",
		"mrn://asset/endpoint/openapi@" + zone + "/orders-e2e.get--orders",
	}
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a spec deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}
