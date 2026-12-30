//go:build e2e

// Package googleworkspace runs the googleworkspace plugin through Marmot against WireMock fakes of Google's OAuth token endpoint, the Admin SDK Directory API and the Drive API, built from Google's published discovery documents and reached through the stack's fail-closed HTTPS proxy, since the plugin has no endpoint setting. It checks what lands against expected.json, then that a second run changes nothing, that a run with Google unreachable withdraws nothing and that a shared drive Google stops listing is removed.
package googleworkspace

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-googleworkspace")

var fx = harness.NewFixture("googleworkspace")

// hosts are every Google endpoint the plugin calls in a run: the token endpoint in the key, the Directory API and the Drive API.
var hosts = []string{"oauth2.googleapis.com", "admin.googleapis.com", "www.googleapis.com"}

func TestGoogleWorkspace(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-googleworkspace"), "googleworkspace", map[string]any{
		"admin_email":           "it-admin@e2e-example.com",
		"credentials":           map[string]any{"credentials_json": serviceAccountKey(t)},
		"include_members":       true,
		"include_drive_folders": true,
		"zone":                  zone,
		"tags":                  []string{"e2e"},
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
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, hosts[1:]...))

	// Removal: the Finance shared drive leaves the drive list and is removed; nothing else changes.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/shareddrive/googleworkspace@" + zone + "/0ae2efindrive01"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a shared drive disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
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
