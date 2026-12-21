//go:build e2e

// Package mixpanel runs the mixpanel plugin through Marmot against a WireMock fake of Mixpanel's app and query APIs, built from Mixpanel's published OpenAPI documents and reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, including each event's property schema, that no contact email, example value or cohort size from the fixture reaches the catalog and that the profile, property value, JQL and export endpoints are never called, that a second run changes nothing, that a run with Mixpanel unreachable withdraws nothing and that an event Lexicon stops listing is removed.
package mixpanel

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-mixpanel")

var fx = harness.NewFixture("mixpanel")

const (
	host       = "mixpanel.com"
	exportHost = "data.mixpanel.com"
	username   = "e2e-marmot.mp-service-account"
	secret     = "e2e-mixpanel-secret"
)

// traps are values the fixture puts in Lexicon contacts, property examples, cohort sizes and endpoints the plugin must never call; none may reach the catalog.
var traps = []string{"@e2e-private.example", "E2E-TRAP-SAMPLE", "1337.42", "987654", "24681", "e2e-tracking-plan", "E2E-TRAP-PROFILE", "E2E-TRAP-PROPERTY-VALUE", "E2E-TRAP-JQL", "E2E-TRAP-EXPORT"}

func TestMixpanel(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-mixpanel"), "mixpanel", map[string]any{
		"project_id": "4242", "username": username, "secret": secret, "project_name": "Web app", "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host, exportHost)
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
	assertNoTraps(t, c, want)
	for _, path := range []string{"/api/query/engage", "/api/query/events/properties/values", "/api/query/jql", "/api/2.0/export"} {
		assertNeverRequested(t, px, path)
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

	// Source down: with Mixpanel unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Lexicon stops listing Checkout Completed; its asset goes with its CONTAINS edge.
	px.Load(t, fx.Path("fixture/remove"), nil)
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after an event disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	gone := "mrn://asset/event-type/mixpanel@" + zone + "/4242.checkout-completed"
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host, exportHost)
}

// assertNoTraps reads every expected asset as Marmot serves it and fails on any trap value.
func assertNoTraps(t *testing.T, c *harness.Client, want *harness.Expected) {
	t.Helper()
	for _, a := range want.Assets {
		id := c.Resolve(t, a.MRN)
		if id == "" {
			continue
		}
		r := c.Do(t, http.MethodGet, "/api/v1/assets/"+id, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("reading %s: status %d", a.MRN, r.Status)
		}
		for _, trap := range traps {
			if strings.Contains(string(r.Body), trap) {
				t.Errorf("%s carries %q, which the plugin must never catalogue", a.MRN, trap)
			}
		}
	}
}

// assertNeverRequested fails when the plugin sent any request to Mixpanel whose path holds fragment, read from the proxy's request journal.
func assertNeverRequested(t *testing.T, px *harness.Proxy, fragment string) {
	t.Helper()
	resp, err := http.Get(px.URL + "/__admin/requests")
	if err != nil {
		t.Fatalf("reading the proxy journal: %v", err)
	}
	defer resp.Body.Close()
	var journal struct {
		Requests []struct {
			Request struct {
				URL  string `json:"url"`
				Host string `json:"host"`
			} `json:"request"`
		} `json:"requests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&journal); err != nil {
		t.Fatalf("decoding the proxy journal: %v", err)
	}
	for _, r := range journal.Requests {
		h := strings.ToLower(r.Request.Host)
		if (h == host || h == exportHost) && strings.Contains(r.Request.URL, fragment) {
			t.Errorf("the plugin called %s%s, which it must never read", h, r.Request.URL)
		}
	}
}
