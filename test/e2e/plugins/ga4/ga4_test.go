//go:build e2e

// Package ga4 runs the ga4 plugin through Marmot against WireMock fakes of Google's OAuth token endpoint and the Analytics Admin API, built from Google's published discovery documents and reached through the stack's fail-closed HTTPS proxy, since the plugin has no endpoint setting. It checks what lands against expected.json, that a second run changes nothing, that no access binding, Measurement Protocol secret, report or link creator reaches the catalog or is even requested, that a failing API leaves the catalog alone and that an audience that disappears is removed.
package ga4

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-ga4")

var fx = harness.NewFixture("ga4")

const adminHost = "analyticsadmin.googleapis.com"

// hosts are every Google endpoint the plugin calls in a run: the token endpoint in the key and the Admin API.
var hosts = []string{"oauth2.googleapis.com", adminHost}

// traps are values the fixture puts only in fields the plugin must not request and endpoints it must not call.
var traps = []string{"trap-creator@kelp.example", "TRAP-MP-SECRET-VALUE", "debug_ping", "marketingplatformadmin"}

// forbidden are request paths the plugin must never send: user access, Measurement Protocol secrets and access reports. Any request to the Data API host is forbidden too.
var forbidden = []string{"accessBindings", "userLinks", "measurementProtocolSecrets", ":runAccessReport"}

func TestGA4(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)
	since := time.Now().UTC().Add(-time.Second)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-ga4"), "ga4", map[string]any{
		"credentials":       map[string]any{"credentials_json": serviceAccountKey(t)},
		"bigquery_projects": map[string]any{"987654321012": "kelp-analytics"},
		"bigquery_zone":     zone,
		"zone":              zone,
		"tags":              []string{"e2e"},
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

	// Source down: with Google unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, adminHost))

	// Removal: the Engaged readers audience is deleted in Google Analytics, so its asset and its CONTAINS edge go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/cohort/google-analytics@" + zone + "/2001.42"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after an audience was deleted deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, hosts...)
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

// assertNothingForbiddenCalled reads the proxy's request journal and fails on any request to a user access, secret or report endpoint, matched or not, and on any request to the Data API.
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
		if h == "analyticsdata.googleapis.com" {
			t.Errorf("the plugin called the Data API at %s%s, which it must never read", h, r.Request.URL)
			continue
		}
		if h != adminHost {
			continue
		}
		for _, path := range forbidden {
			if strings.Contains(r.Request.URL, path) {
				t.Errorf("the plugin called %s%s, which it must never read", h, r.Request.URL)
			}
		}
	}
}

// serviceAccountKey makes a throwaway service account key for this run. Its token_uri is Google's real one, which the proxy answers, so nothing is checked in that looks like a credential.
func serviceAccountKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{
		"type":           "service_account",
		"project_id":     "e2e-project",
		"private_key_id": "e2e-key",
		"private_key":    string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
		"client_email":   "marmot-e2e@e2e-project.iam.gserviceaccount.com",
		"client_id":      "100000000000000000001",
		"auth_uri":       "https://accounts.google.com/o/oauth2/auth",
		"token_uri":      "https://oauth2.googleapis.com/token",
	})
	return string(raw)
}
