//go:build e2e

// Package azuredatafactory runs the azuredatafactory plugin through Marmot against a WireMock fake of Entra ID's token endpoint and the Azure Resource Manager Data Factory API, reached at their fixed hosts through the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, then that a second run changes nothing, that a run with the service down changes nothing and that a trigger the factory stops returning is removed.
package azuredatafactory

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-adf")

var fx = harness.NewFixture("azuredatafactory")

const (
	apiHost   = "management.azure.com"
	loginHost = "login.microsoftonline.com"
)

func TestAzureDataFactory(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-adf"), "azuredatafactory", map[string]any{
		"tenant_id": "7c1e0f2a-0000-4000-8000-0000000000aa", "client_id": "7c1e0f2a-0000-4000-8000-0000000000bb",
		"client_secret": "e2e-client-secret", "subscription_id": "7c1e0f2a-0000-4000-8000-0000000000cc",
		"resource_groups": []string{"rg-e2e-data"}, "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, apiHost, loginHost)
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
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with Azure Resource Manager unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, apiHost))

	// Removal: the factory stops returning the tr_daily trigger; its asset and its edges go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/trigger/azure-data-factory@" + zone + "/e2e-sales-adf.tr_daily"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a trigger disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, apiHost, loginHost)
}
