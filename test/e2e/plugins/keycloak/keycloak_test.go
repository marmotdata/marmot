//go:build e2e

// Package keycloak tests the keycloak plugin against a real Keycloak that imports fixture/acme-realm.json at start-up: nested groups with role assignments and attributes, realm and client roles with composites, clients with secrets and users with attributes that must not reach the catalog. The plugin signs in as the marmot client's service account with read-only realm-management roles, as its README documents.
package keycloak

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-keycloak")

var fx = harness.NewFixture("keycloak")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// deleteGroup removes a group as the bootstrap admin, through the Admin REST API.
func deleteGroup(t *testing.T, base, id string) {
	t.Helper()
	resp, err := http.PostForm(base+"/realms/master/protocol/openid-connect/token", url.Values{
		"grant_type": {"password"}, "client_id": {"admin-cli"}, "username": {"admin"}, "password": {"admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	raw, _ := io.ReadAll(resp.Body)
	if err := json.Unmarshal(raw, &tok); err != nil || tok.AccessToken == "" {
		t.Fatalf("admin sign-in: %d %s", resp.StatusCode, raw)
	}
	req, _ := http.NewRequest(http.MethodDelete, base+"/admin/realms/acme/groups/"+id, nil)
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	del, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer del.Body.Close()
	if del.StatusCode != http.StatusNoContent {
		t.Fatalf("deleting group %s: %d", id, del.StatusCode)
	}
}

const (
	contractors = "e2e00000-0000-4000-8000-00000000d006"
	finance     = "e2e00000-0000-4000-8000-00000000d005"
)

func TestKeycloak(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "keycloak", 8080)
	if harness.Breaking() {
		// Break: the finance group disappears, so its asset and its edges go.
		deleteGroup(t, base, finance)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"URL": base, "ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-keycloak"), "keycloak", map[string]any{
		"url": base, "realm": "acme", "client_id": "marmot", "client_secret": "e2e-marmot-secret",
		"include_members": true, "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if run.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", run.AssetsCreated, *want.Run.AssetsCreated)
	}
	if run.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", run.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	if raw, err := json.Marshal(want); err == nil && strings.Contains(string(raw), "must-not-appear") {
		t.Fatal("expected.json names a secret the plugin must not read")
	}
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with Keycloak unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting the contractors group removes its asset and the realm's edge to it; nothing else changes.
	deleteGroup(t, base, contractors)
	gone := "mrn://asset/group/keycloak@" + zone + "/" + contractors
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a group deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
