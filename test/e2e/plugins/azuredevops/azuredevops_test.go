//go:build e2e

// Package azuredevops runs the azuredevops plugin through Marmot against a WireMock fake of the Azure DevOps REST API 7.1 and the Microsoft Entra token endpoint, reached at their default hosts through the stack's fail-closed HTTPS proxy and its test CA. It signs in as a service principal, checks what lands against expected.json, then that a second run changes nothing, that an unreachable source withdraws nothing, that a deleted repository is removed and that a wiki only some may read from now on goes. A repository that only some may read is there from the start and never arrives.
package azuredevops

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-azuredevops")

var fx = harness.NewFixture("azuredevops")

var hosts = []string{"dev.azure.com", "vsrm.dev.azure.com", "feeds.dev.azure.com", "login.microsoftonline.com"}

func pageMRN(id string) string {
	return "mrn://asset/page/azure-devops@" + zone + `/marmot-e2e.retail."retail.wiki".` + id
}

func TestAzureDevOps(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-azuredevops"), "azuredevops", map[string]any{
		"organization":     "marmot-e2e",
		"tenant_id":        "6f1c2d3e-4b5a-4c6d-8e7f-90a1b2c3d4e5",
		"client_id":        "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d",
		"client_secret":    "e2e-secret",
		"include_releases": true,
		"include_feeds":    true,
		"zone":             zone,
		"tags":             []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, hosts...)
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

	// Source down: with Azure DevOps unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, hosts...))

	// Removal: dbt-models is deleted from Retail, so its asset goes, and with it its CONTAINS edge and the edges it fed.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/repository/azure-devops@" + zone + "/marmot-e2e.retail.dbt-models"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a repository was deleted deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)

	// Only some of Retail's people may read its wiki from now on, so it goes with both of its pages.
	px.Load(t, fx.Path("fixture/limit"), nil)
	wiki := "mrn://asset/wiki/azure-devops@" + zone + `/marmot-e2e.retail."retail.wiki"`
	onboarding, setup := pageMRN("21"), pageMRN("22")
	fourth := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if fourth.AssetsDeleted != 3 {
		t.Errorf("run after a wiki was limited deleted %d assets, want 3", fourth.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone, wiki, onboarding, setup), gone, wiki, onboarding, setup)
	px.RequireAllMatched(t, hosts...)
}
