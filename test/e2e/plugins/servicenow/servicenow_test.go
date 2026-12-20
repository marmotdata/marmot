//go:build e2e

// Package servicenow runs the servicenow plugin through Marmot against a WireMock fake of a ServiceNow instance's Table API, built from ServiceNow's REST API reference and reached through the stack's fail-closed HTTPS proxy, since an instance URL is always HTTPS on the vendor's domain. It checks what lands against expected.json, then that a second run changes nothing, that a run with the instance unreachable withdraws nothing and that a cluster the CMDB stops listing is removed with its edge.
package servicenow

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-servicenow")

var fx = harness.NewFixture("servicenow")

const host = "e2e-shop.service-now.com"

func TestServiceNow(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-servicenow"), "servicenow", map[string]any{
		"instance_url": "https://" + host, "username": "e2e.integration", "password": "e2e-servicenow-pass",
		"zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host)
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

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the instance unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: payments-k8s leaves the cluster list, and the relationship read no longer names it; the cluster goes with its CONTAINS edge to web-01.
	px.Load(t, fx.Path("fixture/remove"), nil)
	cluster := "mrn://asset/cluster/servicenow@" + zone + "/e2a39fb1ae136da94cf3a4b5c6d7e890"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a cluster disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(cluster), cluster)
	px.RequireAllMatched(t, host)
}
