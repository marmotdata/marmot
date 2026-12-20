//go:build e2e

// Package entraid runs the entraid plugin through Marmot against a WireMock fake of the Microsoft identity platform and Microsoft Graph v1.0, built from Microsoft's published Graph OpenAPI description and reached at the US Government cloud's fixed hosts through the stack's fail-closed HTTPS proxy and its test CA. It checks what lands against expected.json, then that a second run changes nothing, that a run with Graph unreachable withdraws nothing and that an enterprise application Graph stops listing is removed.
package entraid

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-entraid")

var fx = harness.NewFixture("entraid")

// The US Government cloud's hosts, which the plugin's national cloud settings select, keep this fake apart from the other Microsoft fakes on the shared proxy.
const (
	graphHost = "graph.microsoft.us"
	loginHost = "login.microsoftonline.us"
)

func TestEntraID(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-entraid"), "entraid", map[string]any{
		"tenant_id": "e17a0000-0000-4000-8000-0000000000aa", "client_id": "e17a0000-0000-4000-8000-0000000000bb",
		"client_secret": "e2e-client-secret", "authority_host": loginHost, "graph_host": graphHost,
		"include_members": true, "include_administrative_units": true,
		"zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, graphHost, loginHost)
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

	// Source down: with Graph unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, graphHost))

	// Removal: Expense tool leaves the enterprise application list and is removed with its DEPENDS_ON edge; nothing else changes.
	px.Load(t, fx.Path("fixture/remove"), nil)
	app := "mrn://asset/application/entra-id@" + zone + "/e2e00000-0000-4000-8000-0000000005a2"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after an application disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(app), app)
	px.RequireAllMatched(t, graphHost, loginHost)
}
