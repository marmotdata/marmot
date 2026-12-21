//go:build e2e

// Package amplitude runs the amplitude plugin through Marmot against a WireMock fake of Amplitude's Taxonomy, Behavioral Cohorts and Developer APIs, reached through the stack's fail-closed HTTPS proxy at amplitude.com and developer-api.amplitude.com, the plugin's US hosts. It checks what lands against expected.json, that a second run changes nothing, that no people data reaches the catalog and no user endpoint is called, that a failing API leaves the catalog alone and that a cohort that disappears is removed.
package amplitude

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-amplitude")

var fx = harness.NewFixture("amplitude")

const (
	host    = "amplitude.com"
	devHost = "developer-api.amplitude.com"
)

// traps are values the fixture puts only in owner emails, cohort and chart filter values and the user endpoints; none may reach the catalog.
var traps = []string{"grace@kelp.example", "owner-trap@kelp.example", "viewer-trap@kelp.example", "trap-alice@private.example", "TRAP-USER-PROPERTY-VALUE"}

// forbidden are the paths the plugin must never call: user search and activity, chart results, cohort downloads and exports.
var forbidden = []string{"/api/2/usersearch", "/api/2/useractivity", "/api/3/chart/", "/api/5/cohorts/", "/api/2/export", "/query"}

func TestAmplitude(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)
	since := time.Now().UTC().Add(-time.Second)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-amplitude"), "amplitude", map[string]any{
		"project_id":   "424242",
		"api_key":      "e2e_api_key",
		"secret_key":   "e2e_secret_key",
		"access_token": "e2e_pat",
		"project_name": "Kelp web",
		"zone":         zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host, devHost)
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
	assertNothingForbiddenCalled(t, px, since)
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

	// Source down: with Amplitude unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Lapsed listeners is deleted in Amplitude, so its asset and its CONTAINS and DEPENDS_ON edges go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/cohort/amplitude@" + zone + "/424242.coh2"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a cohort was deleted deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host, devHost)
	assertNothingForbiddenCalled(t, px, since)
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
			t.Fatalf("reading asset %s: status %d", a.MRN, r.Status)
		}
		for _, trap := range traps {
			if strings.Contains(string(r.Body), trap) {
				t.Errorf("asset %s carries %q, which the plugin must drop", a.MRN, trap)
			}
		}
	}
}

// assertNothingForbiddenCalled reads the proxy's request journal and fails on any request to an Amplitude user, result, download or export endpoint, matched or not.
func assertNothingForbiddenCalled(t *testing.T, px *harness.Proxy, since time.Time) {
	t.Helper()
	resp, err := http.Get(px.URL + "/__admin/requests?since=" + since.Format(time.RFC3339))
	if err != nil {
		t.Fatalf("reading the proxy journal: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var journal struct {
		Requests []struct {
			Request struct {
				URL  string `json:"url"`
				Host string `json:"host"`
			} `json:"request"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(raw, &journal); err != nil {
		t.Fatalf("decoding the proxy journal: %v", err)
	}
	for _, r := range journal.Requests {
		h := strings.ToLower(r.Request.Host)
		if h != host && h != devHost {
			continue
		}
		for _, path := range forbidden {
			if strings.Contains(r.Request.URL, path) {
				t.Errorf("the plugin called %s%s, which it must never read", h, r.Request.URL)
			}
		}
	}
}
