//go:build e2e

// Package hightouch runs the hightouch plugin through Marmot against a WireMock fake of the Hightouch REST API, reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting, and checks what lands against expected.json, then that a second run changes nothing, that a failing API leaves the catalog alone and that a sync that is deleted is removed with the object only it wrote.
package hightouch

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var (
	zone    = harness.UniqueName("e2e-hightouch")
	whZone  = harness.UniqueName("e2e-hightouch-wh")
	dbtZone = harness.UniqueName("e2e-hightouch-dbt")
)

var fx = harness.NewFixture("hightouch")

const host = "api.hightouch.com"

func TestHightouch(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "WH_ZONE": whZone, "DBT_ZONE": dbtZone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-hightouch"), "hightouch", map[string]any{
		"api_key":      "hightouch_e2e_key",
		"source_zones": map[string]string{"warehouse": whZone},
		"dbt_zone":     dbtZone,
		"zone":         zone, "tags": []string{"e2e"},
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

	// Source down: with Hightouch unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: sync 33 is deleted, so its pipeline and the Lead object only it wrote go; model 13 stays.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := []string{
		"mrn://asset/pipeline/hightouch@" + zone + "/33",
		"mrn://asset/object/hightouch@" + zone + "/20.lead",
	}
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 2 {
		t.Errorf("run after a sync was deleted deleted %d assets, want 2", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
	px.RequireAllMatched(t, host)
}
