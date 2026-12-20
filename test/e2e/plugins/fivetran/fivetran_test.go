//go:build e2e

// Package fivetran runs the fivetran plugin through Marmot against a WireMock fake of the Fivetran REST API, reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting, and checks what lands against expected.json, then that a second run changes nothing, that a failing API leaves the catalog alone and that a table the connection stops syncing is removed.
package fivetran

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var (
	zone   = harness.UniqueName("e2e-fivetran")
	whZone = harness.UniqueName("e2e-fivetran-wh")
)

var fx = harness.NewFixture("fivetran")

const host = "api.fivetran.com"

func TestFivetran(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "WH_ZONE": whZone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-fivetran"), "fivetran", map[string]any{
		"api_key": "fivetran_e2e_key", "api_secret": "fivetran_e2e_secret",
		"destination_map": map[string]string{"warehouse": whZone},
		"zone":            zone, "tags": []string{"e2e"},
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

	// Source down: with Fivetran unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: customers is disabled in the PostgreSQL connection's schema config, so its destination table and its edges go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/table/snowflake@" + whZone + "/analytics.shop_pg_public.customers"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a table stopped syncing deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host)
}
