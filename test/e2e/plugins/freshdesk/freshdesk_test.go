//go:build e2e

// Package freshdesk runs the freshdesk plugin through Marmot against a WireMock fake of the Freshdesk REST API v2, built from Freshdesk's API reference and reached at the account's freshdesk.com host through the stack's fail-closed HTTPS proxy. It checks what lands against expected.json, that nothing the fake carries about people, customers, mailboxes or webhooks reaches the catalog, then that a second run changes nothing, that a run with Freshdesk unreachable withdraws nothing and that an automation rule Freshdesk stops listing is removed.
package freshdesk

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-freshdesk")

var fx = harness.NewFixture("freshdesk")

const accountHost = "e2e-acme.freshdesk.com"

// privacyTraps are values the fixture puts in fields the plugin must never keep: agents' and customers' addresses and phone numbers, a customer company, mailbox and webhook credentials, and the text of an automation email.
var privacyTraps = []string{
	"@acme.example", "@customer.example", "+44", "Support engineer", "7099001", "e2e-mailbox-password",
	"e2e-webhook-password", "e2e-webhook-api-key", "hooks.acme.example", "Dear customer", "seo-keyword", "Half-written",
}

func TestFreshdesk(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-freshdesk"), "freshdesk", map[string]any{
		"domain": "e2e-acme", "api_key": "e2e-freshdesk-key", "include_group_agents": true,
		"zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	// The fake serves no ticket or contact endpoint, so a request for either would show here.
	px.RequireAllMatched(t, accountHost)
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
	for _, mrn := range want.MRNs() {
		a := c.AssetByMRN(t, mrn)
		if a == nil {
			continue
		}
		raw, _ := json.Marshal(a)
		for _, trap := range privacyTraps {
			if strings.Contains(string(raw), trap) {
				t.Errorf("%s holds %q, which the plugin must never keep", mrn, trap)
			}
		}
	}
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

	// Source down: with Freshdesk unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, accountHost))

	// Removal: the Escalate urgent updates rule leaves the ticket update rules and goes from the catalog.
	px.Load(t, fx.Path("fixture/remove"), nil)
	rule := "mrn://asset/automation/freshdesk@" + zone + "/e2e-acme.7072"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after an automation rule disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(rule), rule)
	px.RequireAllMatched(t, accountHost)
}
