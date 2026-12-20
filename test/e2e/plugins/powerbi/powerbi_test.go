//go:build e2e

// Package powerbi runs the powerbi plugin through Marmot against a WireMock fake of Entra ID's token endpoint and the Power BI admin scanner API, reached at their fixed hosts through the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, then that a second run changes nothing, that a run with the service down changes nothing and that a dashboard the scan stops returning is removed.
package powerbi

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-powerbi")

var fx = harness.NewFixture("powerbi")

const (
	apiHost   = "api.powerbi.com"
	loginHost = "login.microsoftonline.com"
)

func TestPowerBI(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	// The scan reports Running once, then Succeeded; the scenario is named per run so a reused proxy starts it afresh.
	px.Load(t, fx.Path("fixture/mappings"), map[string]string{"RUN": zone})
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-powerbi"), "powerbi", map[string]any{
		"tenant_id": "5f0d0a1e-0000-4000-8000-0000000000aa", "client_id": "5f0d0a1e-0000-4000-8000-0000000000bb",
		"client_secret": "e2e-client-secret", "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, apiHost, loginHost)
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

	// Source down: with Power BI unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, apiHost))

	// Removal: the scan stops returning the Sales overview dashboard; its asset and its edges go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/dashboard/power-bi@" + zone + "/5f0d0a1e-4444-4444-8444-000000000001"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a dashboard disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, apiHost, loginHost)
}
