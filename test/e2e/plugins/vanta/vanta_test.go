//go:build e2e

// Package vanta runs the vanta plugin through Marmot against a WireMock fake of the Manage Vanta REST API, built from Vanta's published OpenAPI spec and reached at api.vanta.com through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, that nothing the fake carries about owners' and vendors' contacts, contracts, custom fields or connection errors reaches the catalog, that the people, monitored computer and evidence file endpoints are never called, then that a second run changes nothing, that a run with Vanta unreachable withdraws nothing and that a policy Vanta stops listing is removed.
package vanta

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-vanta")

var fx = harness.NewFixture("vanta")

const apiHost = "api.vanta.com"

// privacyTraps are values the fixture puts in fields the plugin must never keep: owners' email addresses, a vendor's account manager, notes, contract and sign-in details, custom fields, a connection error, and the people, device and evidence records behind endpoints the plugin never calls.
var privacyTraps = []string{
	"@e2e-acme.example", "@vendor-trap.example", "Jeff Vendorperson", "e2e-vendor-notes-secret", "4242424", "O_AUTH", "e2e-custom-field-secret",
	"e2e-secret-org", "e2e-deprecated-category", "PROC-7", "e2e-job-title-trap", "e2e-serial-trap", "e2e-evidence-trap", "Replaced by SSO",
}

// forbidden are paths the plugin must never request.
var forbidden = []string{"/v1/people", "/v1/monitored-computers", "/v1/documents", "/v1/users", "/v1/background-checks"}

func TestVanta(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)
	since := time.Now().UTC().Add(-time.Second)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-vanta"), "vanta", map[string]any{
		"client_id": "e2e-vanta-client", "client_secret": "e2e-vanta-secret",
		"zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, apiHost)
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
	// Documentation: ctl-crypto's implementation, and the failure and remediation text of aws-s3-encrypted and github-branch-protection.
	if first.DocumentationAdded != 3 {
		t.Errorf("first run added documentation to %d assets, want 3", first.DocumentationAdded)
	}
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
	assertNeverRequested(t, px, since)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with Vanta unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, apiHost))

	// Removal: the Acceptable Use Policy leaves the policy list and goes from the catalog.
	px.Load(t, fx.Path("fixture/remove"), nil)
	policy := "mrn://asset/policy/vanta@" + zone + "/e2e0a1b2c3d4e5f6a7b8c9d0.acceptable-use-policy"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a policy disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(policy), policy)
	px.RequireAllMatched(t, apiHost)
	assertNeverRequested(t, px, since)
}

// assertNeverRequested fails when the plugin sent any request to Vanta for a forbidden path, read from the proxy's request journal.
func assertNeverRequested(t *testing.T, px *harness.Proxy, since time.Time) {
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
	seen := 0
	for _, r := range journal.Requests {
		if strings.ToLower(r.Request.Host) != apiHost {
			continue
		}
		seen++
		for _, path := range forbidden {
			if strings.HasPrefix(r.Request.URL, path) {
				t.Errorf("the plugin called %s%s, which it must never read", apiHost, r.Request.URL)
			}
		}
	}
	if seen == 0 {
		t.Errorf("the proxy journal holds no request to %s: the plugin never called the fake", apiHost)
	}
}
