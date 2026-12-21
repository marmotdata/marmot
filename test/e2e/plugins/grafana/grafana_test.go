//go:build e2e

// Package grafana tests the grafana plugin against a real Grafana seeded through its HTTP API from fixture/: three data sources, a folder, a library panel, three dashboards and an alert rule. One data source points at a PostgreSQL warehouse the postgresql plugin catalogs first, so the Warehouse orders chart, its dashboard and the alert rule land on its orders table. Discovery signs in with a Viewer service account token, as the plugin's README documents; the tools sign in with an Editor's.
package grafana

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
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

// seed creates the fixture through Grafana's API and returns a Viewer and an Editor service account token.
func seed(t *testing.T, base string) (viewer, editor string) {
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
	// The rule group evaluates every 10 seconds, so the rule fires soon after seeding.
	api(t, base, http.MethodPut, "/api/v1/provisioning/folder/sales/rule-groups/warehouse", fx.File(t, "fixture/rule-group.json"), nil)

	return serviceToken(t, base, "marmot", "Viewer"), serviceToken(t, base, "marmot-tools", "Editor")
}

// serviceToken creates a service account with a role and returns a token of it.
func serviceToken(t *testing.T, base, name, role string) string {
	t.Helper()
	var account struct {
		ID int64 `json:"id"`
	}
	body, _ := json.Marshal(map[string]string{"name": name, "role": role})
	api(t, base, http.MethodPost, "/api/serviceaccounts", body, &account)
	var token struct {
		Key string `json:"key"`
	}
	// Token names are unique within the organisation, so each is named after its account.
	api(t, base, http.MethodPost, "/api/serviceaccounts/"+itoa(account.ID)+"/tokens", []byte(`{"name":"`+name+`"}`), &token)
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
	token, editor := seed(t, base)

	// The warehouse's own pipeline, in the test's zone. Grafana reaches the warehouse as postgres:5432 on the compose network, which is the host hint its edges carry, so that address is bound to the zone the way an operator pins one.
	pgPort, err := strconv.Atoi(fx.Port(t, "postgres", 5432))
	if err != nil {
		t.Fatal(err)
	}
	wh := c.CreatePipeline(t, harness.UniqueName("e2e-grafana-warehouse"), "postgresql", map[string]any{
		"host": "127.0.0.1", "port": pgPort, "user": "shop", "password": "shop", "ssl_mode": "disable", "zone": zone,
		"enable_metrics": false, "filter": map[string]any{"exclude": []string{"^postgres$"}},
	})
	t.Cleanup(func() { c.DeletePipeline(t, wh.ID) })
	harness.RequireSucceeded(t, c.RunPipeline(t, wh.ID, 3*time.Minute))
	c.JSON(t, http.MethodPut, "/api/v1/zone-bindings", map[string]any{"provider": "postgresql", "host": "postgres:5432", "zone": zone}, http.StatusOK, nil)
	t.Cleanup(func() {
		c.Do(t, http.MethodDelete, "/api/v1/zone-bindings"+harness.Q("provider", "postgresql", "host", "postgres:5432"), nil)
	})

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

	t.Run("Tools", func(t *testing.T) { testTools(t, base, editor) })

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
