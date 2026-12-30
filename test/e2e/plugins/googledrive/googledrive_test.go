//go:build e2e

// Package googledrive runs the googledrive plugin through Marmot against WireMock fakes of the Google OAuth token endpoint, Drive v3 and Sheets v4, reached through the stack's fail-closed HTTPS proxy because the plugin has no endpoint setting, and checks what lands against expected.json, then that a second run changes nothing and that a file Drive stops listing is removed.
package googledrive

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-googledrive")

var fx = harness.NewFixture("googledrive")

// hosts are every Google endpoint the plugin calls: the token endpoint in the key, Drive and Sheets.
var hosts = []string{"oauth2.googleapis.com", "www.googleapis.com", "sheets.googleapis.com"}

func TestGoogleDrive(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-googledrive"), "googledrive", map[string]any{
		"credentials": map[string]any{"credentials_json": serviceAccountKey(t)}, "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, hosts...)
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
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, hosts[1:]...))

	// Removal: Drive stops listing notes.txt; its asset and its CONTAINS edge go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/file/googledrive@" + zone + "/notes.txt"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a file disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, hosts...)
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

// TestGoogleDriveWorksheets makes the forecast spreadsheet two sheets, Q1 and a hidden Scratch, served as the Sheets API documents (fixture/worksheets): a header-row range with no sheet name covers only the first visible sheet. The plugin documents one Table per sheet, so both must be catalogued.
func TestGoogleDriveWorksheets(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	z := harness.UniqueName("e2e-googledrive-ws")
	px.Load(t, fx.Path("fixture/mappings"), nil)
	px.Load(t, fx.Path("fixture/worksheets"), nil)
	want := harness.LoadExpected(t, fx.Path("expected_worksheets.json"), map[string]string{"ZONE": z})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-googledrive-ws"), "googledrive", map[string]any{
		"credentials": map[string]any{"credentials_json": serviceAccountKey(t)}, "zone": z, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	harness.AssertCatalog(t, c, want)
}

// TestGoogleDriveFolder sets folder_id to the Finance folder, which the plugin documents as "Only discover this folder and everything under it". Drive's files.list with '<id>' in parents "only returns direct child files and folders" (https://developers.google.com/workspace/drive/api/guides/search-files), and the fake answers that query for Finance and for its Reports subfolder (fixture/folder). budget.pdf sits in Reports, so it is under the folder and must be catalogued.
func TestGoogleDriveFolder(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	z := harness.UniqueName("e2e-googledrive-folder")
	px.Load(t, fx.Path("fixture/mappings"), nil)
	px.Load(t, fx.Path("fixture/folder"), nil)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-googledrive-folder"), "googledrive", map[string]any{
		"credentials": map[string]any{"credentials_json": serviceAccountKey(t)}, "folder_id": "1FinanceFolder", "zone": z, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, run)
	px.RequireAllMatched(t, "www.googleapis.com", "sheets.googleapis.com")
	var names []string
	found := false
	for _, ent := range c.RunEntities(t, run.ID) {
		if ent.EntityType != "asset" {
			continue
		}
		names = append(names, ent.EntityMRN)
		if strings.HasSuffix(ent.EntityMRN, "budget.pdf") {
			found = true
		}
	}
	if !found {
		t.Errorf("budget.pdf, in Finance/Reports, is not among the run's assets, so folder_id did not discover everything under the folder: %v", names)
	}
}
