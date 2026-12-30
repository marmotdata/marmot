//go:build e2e

// Package databricks runs the databricks plugin through Marmot against a WireMock fake of a Databricks workspace's REST API (Unity Catalog, Jobs, Pipelines, SQL Warehouses, Lakeview and lineage tracking), reached at an https host through the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, then that a second run changes nothing, that a run with the workspace unreachable withdraws nothing and that a deleted job is removed.
package databricks

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-databricks")

var fx = harness.NewFixture("databricks")

const host = "e2e-test.cloud.databricks.com"

func TestDatabricks(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	// A service principal signs in at the workspace's token endpoint; every switch takes its default but column lineage, which the test turns on.
	p := c.CreatePipeline(t, harness.UniqueName("e2e-databricks"), "databricks", map[string]any{
		"host": "https://" + host, "client_id": "e2e-client", "client_secret": "e2e-secret",
		"include_column_lineage": true, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host)
	harness.AssertRunAssets(t, c, first, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if first.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
	}
	if first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	// The first line of the error of the task's last try, which only runs/get-output has.
	harness.AssertRunError(t, c, "mrn://asset/job/databricks@"+zone+"/1001", "5002", "AnalysisException: [TABLE_OR_VIEW_NOT_FOUND] The table or view `shop`.`raw`.`orders` cannot be found.")
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the workspace unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: job 1002 is deleted from the workspace; its asset and its RUNS edge to the pipeline go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/job/databricks@" + zone + "/1002"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a job was deleted deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host)
}
