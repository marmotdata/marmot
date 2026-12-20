//go:build e2e

// Package temporal tests the temporal plugin against a real Temporal dev server, seeded through the temporal CLI in fixture/seed.sh.
package temporal

import (
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-temporal")

var fx = harness.NewFixture("temporal")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func seed(t *testing.T, mode string) {
	t.Helper()
	fx.Exec(t, "temporal", nil, "sh", "/fixture/seed.sh", mode)
}

func TestTemporal(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	if harness.Breaking() {
		seed(t, "break")
	} else {
		seed(t, "seed")
	}

	hostPort := "127.0.0.1:" + fx.Port(t, "temporal", 7233)
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-temporal"), "temporal", map[string]any{
		"host_port":               hostPort,
		"namespaces":              []string{"orders"},
		"include_nexus_endpoints": true,
		"zone":                    zone,
	})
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

	// Source down: with the server unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting the hourly-invoices schedule and the only RefundCleanup execution removes the schedule, the RefundCleanup workflow type and the maintenance task queue with their edges; InvoiceSync stays, as its execution still runs.
	seed(t, "remove")
	gone := []string{
		"mrn://asset/schedule/temporal@" + zone + "/orders.hourly-invoices",
		"mrn://asset/workflow/temporal@" + zone + "/orders.refundcleanup",
		"mrn://asset/task-queue/temporal@" + zone + "/orders.maintenance",
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after the removal deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}
