//go:build e2e

// Package sharepoint runs the sharepoint plugin through Marmot against a WireMock fake of Entra ID's token endpoint and Microsoft Graph, reached at their fixed hosts through the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, then that a second run changes nothing, that a run with Graph down changes nothing, that a file the library stops listing is removed and that a folder closed to some is withdrawn with what is in it.
package sharepoint

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-sharepoint")

var fx = harness.NewFixture("sharepoint")

const (
	graphHost = "graph.microsoft.com"
	loginHost = "login.microsoftonline.com"
)

func TestSharePoint(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-sharepoint"), "sharepoint", map[string]any{
		"tenant_id": "5f0d0a1e-0000-4000-8000-0000000000aa", "client_id": "5f0d0a1e-0000-4000-8000-0000000000bb",
		"client_secret": "e2e-client-secret",
		"sites":         []string{"https://contoso.sharepoint.com/sites/Finance"},
		"teams":         []string{"5e1f0000-0000-4000-8000-000000000010"},
		"zone":          zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, graphHost, loginHost)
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

	// Source down: with Graph unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, graphHost))

	// Removal: the Finance library stops listing README.md; its asset and its CONTAINS edge go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/file/sharepoint@" + zone + "/b!financedocs01.01file000001"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a file disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)

	// Limiting: the site's visitors may no longer see Reports, so it and the document in it go.
	px.Load(t, fx.Path("fixture/limit"), nil)
	left := []string{gone, "mrn://asset/folder/sharepoint@" + zone + "/b!financedocs01.01folder0001", "mrn://asset/file/sharepoint@" + zone + "/b!financedocs01.01file000002"}
	fourth := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if fourth.AssetsDeleted != 2 {
		t.Errorf("run after a folder was limited deleted %d assets, want 2", fourth.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(left...), left...)
	px.RequireAllMatched(t, graphHost, loginHost)
}
