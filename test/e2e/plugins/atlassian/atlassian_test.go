//go:build e2e

// Package atlassian runs the atlassian plugin through Marmot against a WireMock fake of the Jira Cloud and Confluence Cloud REST APIs, reached at an https site_url through the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, then that a second run changes nothing and that a deleted page is removed.
package atlassian

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-atlassian")

var fx = harness.NewFixture("atlassian")

const host = "e2e-test.atlassian.net"

func TestAtlassian(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-atlassian"), "atlassian", map[string]any{
		"site_url": "https://" + host, "email": "e2e@example.test", "token": "atl-e2e-token", "zone": zone, "tags": []string{"e2e"},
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

	// Removal: the Guide page is deleted from Confluence; its asset and its CONTAINS edge go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/page/confluence@" + zone + `/"e2e-test.atlassian.net".docs.101`
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a page was deleted deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host)
}
