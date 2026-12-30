//go:build e2e

// Package prefect tests the prefect plugin against a real self-hosted Prefect server, seeded by running the checked-in flows in fixture/flows.py and creating a scheduled deployment through the Prefect client.
package prefect

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-prefect")

var fx = harness.NewFixture("prefect")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func seed(t *testing.T, mode string) {
	t.Helper()
	fx.Exec(t, "prefect", nil, "python", "/fixture/seed.py", mode)
}

func TestPrefect(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	if harness.Breaking() {
		seed(t, "break")
	} else {
		seed(t, "seed")
	}

	host := "http://127.0.0.1:" + fx.Port(t, "prefect", 4200) + "/api"
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-prefect"), "prefect", map[string]any{"host": host, "zone": zone})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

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

	// Removal: deleting the cleanup flow removes its Pipeline and its Task with their edges.
	seed(t, "remove")
	gone := []string{"mrn://asset/pipeline/prefect@" + zone + "/cleanup", "mrn://asset/task/prefect@" + zone + "/cleanup.purge"}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting the cleanup flow deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
	if t.Failed() {
		return
	}

	// The broken flow fails, and its run has the exception it raised.
	out := fx.Exec(t, "prefect", nil, "python", "/fixture/seed.py", "fail")
	_, failed, ok := strings.Cut(out, "FAILED_RUN ")
	if !ok {
		t.Fatalf("seed.py fail printed no run ID: %s", out)
	}
	harness.RequireSucceeded(t, c.RunPipeline(t, p.ID, 3*time.Minute))
	harness.AssertRunError(t, c, "mrn://asset/pipeline/prefect@"+zone+"/broken", strings.Fields(failed)[0], "Flow run encountered an exception: RuntimeError: the load step failed after 3 rows")

	// Tools and the trigger, over the plugin protocol, after the catalog checks so the deployment they add changes none of them.
	testTools(t, host)
}
