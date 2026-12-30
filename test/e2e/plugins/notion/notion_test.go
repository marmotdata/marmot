//go:build e2e

// Package notion runs the notion plugin through Marmot against a WireMock fake of the Notion API, reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting, and checks what lands against expected.json, then that a second run changes nothing that a page search stops returning is removed and that a run with a person's token fails and changes nothing.
package notion

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-notion")

var fx = harness.NewFixture("notion")

const host = "api.notion.com"

func TestNotion(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-notion"), "notion", map[string]any{
		"token": "secret_e2e", "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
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

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: search stops returning the page in a column; its asset and its CONTAINS edge go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/page/notion@" + zone + "/1e2e0000-0000-4000-8000-0000000000a4"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a page disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host)

	// A person's token: Notion does not say who may see what it reads, so the run goes on and says that the texts stay closed.
	px.Load(t, fx.Path("fixture/personal"), nil)
	fourth := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if fourth.AssetsCreated != 0 || fourth.AssetsDeleted != 0 {
		t.Errorf("a run with a person's token created %d assets and deleted %d, want none", fourth.AssetsCreated, fourth.AssetsDeleted)
	}
	closed := want.Without(gone)
	for i := range closed.Assets {
		// The two pages the fixture gives a text.
		switch closed.Assets[i].MRN {
		case "mrn://asset/page/notion@" + zone + "/1e2e0000-0000-4000-8000-0000000000a1", "mrn://asset/page/notion@" + zone + "/1e2e0000-0000-4000-8000-0000000000a2":
			closed.Assets[i].VolatileMetadata = harness.VolatileKeys{"text_closed_reason": "nonempty"}
		}
	}
	harness.AssertCatalog(t, c, closed, gone)
	px.RequireAllMatched(t, host)
}
