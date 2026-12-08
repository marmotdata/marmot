//go:build e2e

// Package sqlite tests the sqlite plugin: it builds a database file from fixture/seed.sql in a temporary directory, runs the plugin through Marmot as a pipeline run against that file and checks what lands against expected.json, then checks a second run changes nothing and that dropping objects removes their assets and edges.
package sqlite

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-sqlite")

var fx = harness.NewFixture("sqlite")

// apply runs SQL files against the database file through the fixture/mkdb helper, which carries its own SQLite driver so the suite needs no sqlite3 binary.
func apply(t *testing.T, db string, files ...string) {
	t.Helper()
	args := []string{"run", "."}
	args = append(args, db)
	for _, f := range files {
		args = append(args, fx.Path(f))
	}
	cmd := exec.Command("go", args...)
	cmd.Dir = fx.Path("fixture/mkdb")
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("applying %v to %s: %v\n%s", files, db, err, out)
	}
}

// filesDir is a directory Marmot lets plugins read files from (plugins.allowed_file_paths): the target's MARMOT_E2E_FILES_DIR when it names one, otherwise the directory stack.env beside this test allows, which the runner passes to the stack.
func filesDir(t *testing.T, c *harness.Client) string {
	t.Helper()
	if dir := c.T.Var("MARMOT_E2E_FILES_DIR"); dir != "" {
		return dir
	}
	for _, line := range strings.Split(string(fx.File(t, "stack.env")), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "MARMOT_PLUGINS_ALLOWED_FILE_PATHS="); ok && v != "" {
			if err := os.MkdirAll(v, 0o700); err != nil {
				t.Fatalf("making %s: %v", v, err)
			}
			return v
		}
	}
	t.Fatalf("neither the target env file (MARMOT_E2E_FILES_DIR) nor stack.env names a directory Marmot lets plugins read files from")
	return ""
}

func TestSQLite(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)

	dir, err := os.MkdirTemp(filesDir(t, c), "sqlite-")
	if err != nil {
		t.Fatalf("making a fixture directory: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	db := filepath.Join(dir, "shop.db")
	apply(t, db, "fixture/seed.sql")
	if harness.Breaking() {
		apply(t, db, "fixture/break.sql")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"DBPATH": db, "ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-sqlite"), "sqlite", map[string]any{"path": db, "zone": zone})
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

	// Second run over the same file: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.HideFile(db))

	// Removal: drop the view and the table it reads; their assets and every edge touching them go.
	apply(t, db, "fixture/remove.sql")
	gone := []string{
		"mrn://asset/view/sqlite@" + zone + "/shop.order_totals",
		"mrn://asset/table/sqlite@" + zone + "/shop.order_items",
	}
	afterRemoval := want.Without(gone...)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after dropping a view and a table deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, afterRemoval, gone...)
}
