//go:build e2e

// Package grafana tests the grafana plugin against a real Grafana seeded through its HTTP API from fixture/: two data sources, a folder, a library panel and two dashboards. The plugin signs in with a Viewer service account token, as its README documents.
package grafana

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-grafana")

var fx = harness.NewFixture("grafana")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// api calls Grafana's HTTP API as the admin and decodes the reply into out when it is not nil.
func api(t *testing.T, base, method, path string, body []byte, out any) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", "admin")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, raw)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			t.Fatalf("%s %s: decoding %s: %v", method, path, raw, err)
		}
	}
}

// seed creates the fixture through Grafana's API and returns a Viewer service account token.
func seed(t *testing.T, base string) string {
	t.Helper()
	var sources []json.RawMessage
	if err := json.Unmarshal(fx.File(t, "fixture/datasources.json"), &sources); err != nil {
		t.Fatal(err)
	}
	for _, ds := range sources {
		api(t, base, http.MethodPost, "/api/datasources", ds, nil)
	}
	api(t, base, http.MethodPost, "/api/folders", fx.File(t, "fixture/folder.json"), nil)
	api(t, base, http.MethodPost, "/api/library-elements", fx.File(t, "fixture/library-panel.json"), nil)
	dashboards, err := filepath.Glob(fx.Path("fixture/dashboards/*.json"))
	if err != nil || len(dashboards) == 0 {
		t.Fatalf("no dashboards in fixture: %v", err)
	}
	for _, d := range dashboards {
		api(t, base, http.MethodPost, "/api/dashboards/db", fx.File(t, "fixture/dashboards/"+filepath.Base(d)), nil)
	}

	var account struct {
		ID int64 `json:"id"`
	}
	api(t, base, http.MethodPost, "/api/serviceaccounts", []byte(`{"name":"marmot","role":"Viewer"}`), &account)
	var token struct {
		Key string `json:"key"`
	}
	api(t, base, http.MethodPost, "/api/serviceaccounts/"+itoa(account.ID)+"/tokens", []byte(`{"name":"e2e"}`), &token)
	if token.Key == "" {
		t.Fatal("Grafana returned no service account token")
	}
	return token.Key
}

func itoa(i int64) string { b, _ := json.Marshal(i); return string(b) }

func TestGrafana(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "grafana", 3000)
	token := seed(t, base)
	if harness.Breaking() {
		// Break: the Metrics data source disappears, so its asset and every chart's link to it go.
		api(t, base, http.MethodDelete, "/api/datasources/uid/metrics", nil, nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"URL": base, "ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-grafana"), "grafana", map[string]any{"host": base, "api_key": token, "zone": zone})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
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

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting the Platform health dashboard removes it and both of its charts with their edges.
	api(t, base, http.MethodDelete, "/api/dashboards/uid/platform-health", nil, nil)
	gone := []string{
		"mrn://asset/dashboard/grafana@" + zone + "/platform-health",
		"mrn://asset/chart/grafana@" + zone + "/platform-health-cpu",
		"mrn://asset/chart/grafana@" + zone + "/platform-health-cpu-(panel-2)",
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a dashboard deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}
