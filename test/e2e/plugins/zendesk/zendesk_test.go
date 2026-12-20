//go:build e2e

// Package zendesk runs the zendesk plugin through Marmot against a WireMock fake of the Zendesk Support and Help Center APIs, built from Zendesk's published OpenAPI descriptions and reached at the account's and a second brand's zendesk.com hosts through the stack's fail-closed HTTPS proxy. It checks what lands against expected.json, then that a second run changes nothing, that a run with Zendesk unreachable withdraws nothing and that a macro Zendesk stops listing is removed.
package zendesk

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-zendesk")

var fx = harness.NewFixture("zendesk")

const (
	accountHost = "e2e-acme.zendesk.com"
	docsHost    = "e2e-acme-docs.zendesk.com"
)

func TestZendesk(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-zendesk"), "zendesk", map[string]any{
		"subdomain": "e2e-acme", "email": "e2e-agent@acme.example", "api_token": "e2e-zendesk-token",
		"zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, accountHost, docsHost)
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

	// Source down: with Zendesk unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, accountHost, docsHost))

	// Removal: the Billing reply macro leaves the macro list and goes from the catalog.
	px.Load(t, fx.Path("fixture/remove"), nil)
	macro := "mrn://asset/macro/zendesk@" + zone + "/e2e-acme.360006003"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a macro disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(macro), macro)
	px.RequireAllMatched(t, accountHost, docsHost)
}
