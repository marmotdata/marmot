//go:build e2e

// Package redshift runs the redshift plugin through Marmot against a WireMock fake of the Redshift Data API and the Redshift control plane, written from AWS's API references because no Redshift emulator exists, and reached through the stack's fail-closed HTTPS proxy at AWS's own host names. It checks what lands against expected.json, then that a second run changes nothing, that a run with AWS unreachable withdraws nothing and that a dropped view is removed with its edges.
package redshift

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = harness.NewFixture("redshift")

const (
	dataHost    = "redshift-data.us-east-1.amazonaws.com"
	controlHost = "redshift.us-east-1.amazonaws.com"
)

func TestRedshift(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)
	zone := harness.UniqueName("e2e-redshift")

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-redshift"), "redshift", map[string]any{
		"cluster_identifier": "e2e-analytics",
		"database":           "dev",
		"databases":          []string{"analytics", "sales_share"},
		"table_lineage":      true,
		"tags_to_metadata":   true,
		"credentials":        map[string]any{"id": "AKIAE2EREDSHIFT00001", "secret": "e2e-redshift-secret", "region": "us-east-1"},
		"zone":               zone,
		"tags":               []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, dataHost, controlHost)
	harness.AssertRunAssets(t, c, first, want)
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

	// Source down: with AWS unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, dataHost, controlHost))

	// Removal: the big_orders view is dropped; it goes, with its CONTAINS and DEPENDS_ON edges.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/view/redshift@" + zone + "/analytics.public.big_orders"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a view deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, dataHost, controlHost)
}
