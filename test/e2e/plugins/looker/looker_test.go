//go:build e2e

// Package looker runs the looker plugin through Marmot against a WireMock fake of the Looker API 4.0 at https://looker.example.com, served by the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, then that a second run changes nothing, that a failing API leaves the catalog alone and that a deleted Look is removed.
package looker

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var (
	zone   = harness.UniqueName("e2e-looker")
	whZone = harness.UniqueName("e2e-looker-wh")
)

var fx = harness.NewFixture("looker")

const host = "looker.example.com"

func TestLooker(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	// Field SQL in Looker's answers holds LookML's own ${TABLE} reference, which is kept as it is.
	lookml := map[string]string{"TABLE": "${TABLE}"}
	px.Load(t, fx.Path("fixture/mappings"), lookml)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), lookml)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "WH_ZONE": whZone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-looker"), "looker", map[string]any{
		"base_url":       "https://" + host,
		"client_id":      "looker_e2e_client_id",
		"client_secret":  "looker_e2e_client_secret",
		"connection_map": map[string]string{"snowflake_prod": whZone},
		"zone":           zone, "tags": []string{"e2e"},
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

	// Source down: with Looker unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: the Look "Accounts by plan" is deleted, so it leaves the Look list; its asset and its edges go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/look/looker@" + zone + "/12"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a Look was deleted deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host)
}
