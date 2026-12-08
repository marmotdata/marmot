//go:build e2e

// Package bigtable tests the bigtable plugin against the Bigtable emulator: it seeds tables, column families with GC rules and rows from fixture/seed.json through the seed command (the emulator speaks only gRPC), runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting a table removes its asset.
package bigtable

import (
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-bigtable")

var fx = harness.NewFixture("bigtable")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// apply runs the seed command, its own Go module under seed/, against the emulator with one fixture file.
func apply(t *testing.T, host, file string) {
	t.Helper()
	cmd := exec.Command("go", "run", ".", fx.Path(file))
	cmd.Dir = fx.Path("seed")
	cmd.Env = append(os.Environ(), "GOWORK=off", "BIGTABLE_EMULATOR_HOST="+host)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("seeding %s: %v\n%s", file, err, out)
	}
}

func TestBigtable(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	host := "127.0.0.1:" + fx.Port(t, "bigtable", 8086)
	apply(t, host, "fixture/seed.json")
	if harness.Breaking() {
		apply(t, host, "fixture/break.json")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-bigtable"), "bigtable", map[string]any{
		"project_id": "e2e-project", "emulator_host": host, "instances": []string{"e2e-inst"}, "zone": zone,
	})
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

	// Second run over the same fixture: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete table audit; its asset and edge go, and the instance now counts two tables.
	apply(t, host, "fixture/remove.json")
	gone := "mrn://asset/table/bigtable@" + zone + "/e2e-inst.audit"
	afterRemoval := want.Without(gone)
	for i := range afterRemoval.Assets {
		if afterRemoval.Assets[i].Type == "Instance" {
			md := map[string]any{}
			for k, v := range afterRemoval.Assets[i].Metadata {
				md[k] = v
			}
			md["table_count"] = 2
			afterRemoval.Assets[i].Metadata = md
		}
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, afterRemoval, gone)
}
