//go:build e2e

// Package airflow tests the airflow plugin against a real Airflow 2.10 webserver whose DAGs come from fixture/dags/shop.py: two DAGs joined by a dataset, a standalone DAG, and datasets pointing at PostgreSQL, S3 and Airflow itself.
package airflow

import (
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var (
	zone = harness.UniqueName("e2e-airflow")
	// prefix makes the dataset URIs that name other systems unique to the run; compose passes it to the DAG file as E2E_PREFIX.
	prefix = harness.UniqueName("e2e-af")
)

var fx = harness.NewFixture("airflow")

func TestMain(m *testing.M) {
	os.Setenv("E2E_AIRFLOW_PREFIX", prefix)
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// api calls Airflow's REST API as the admin and returns the status.
func api(t *testing.T, method, url string, body string) int {
	t.Helper()
	var req *http.Request
	var err error
	if body != "" {
		req, err = http.NewRequest(method, url, stringsReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req, err = http.NewRequest(method, url, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", "admin")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func setup(t *testing.T) (*harness.Client, string) {
	t.Helper()
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	return c, "http://127.0.0.1:" + fx.Port(t, "airflow", 8080)
}

func cleanupMRNs(z string) []string {
	return []string{"mrn://asset/pipeline/airflow@" + z + "/cleanup", "mrn://asset/task/airflow@" + z + "/cleanup.purge"}
}

func TestAirflow(t *testing.T) {
	c, base := setup(t)
	if harness.Breaking() {
		// Break: orders_etl is unpaused.
		if s := api(t, http.MethodPatch, base+"/api/v1/dags/orders_etl", `{"is_paused": false}`); s != http.StatusOK {
			t.Fatalf("unpausing orders_etl: status %d", s)
		}
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "P": prefix})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-airflow"), "airflow", map[string]any{
		"host": base, "username": "admin", "password": "admin", "zone": zone,
		"discover_dags": true, "discover_tasks": true, "discover_datasets": true, "include_run_history": true, "only_active": true,
	})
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

	// Removal: deleting DAG cleanup removes its Pipeline and Task with their edges.
	if s := api(t, http.MethodDelete, base+"/api/v1/dags/cleanup", ""); s != http.StatusNoContent {
		t.Fatalf("deleting DAG cleanup: status %d", s)
	}
	gone := cleanupMRNs(zone)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a DAG deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}

// TestAirflowDefaults runs the plugin with only the connection settings: the discovery flags are documented as defaulting to true, so it must find the same assets as the explicit configuration.
func TestAirflowDefaults(t *testing.T) {
	c, base := setup(t)
	defaultsZone := harness.UniqueName("e2e-airflow-defaults")
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": defaultsZone, "P": prefix})
	// TestAirflow deletes DAG cleanup when it gets that far; expect whatever Airflow still has.
	if api(t, http.MethodGet, base+"/api/v1/dags/cleanup", "") == http.StatusNotFound {
		want = want.Without(cleanupMRNs(defaultsZone)...)
	}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-airflow-defaults"), "airflow", map[string]any{
		"host": base, "username": "admin", "password": "admin", "zone": defaultsZone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
}

// TestAirflowTools runs the tools and the dag_run_failed trigger against the Airflow 2 webserver, after the discovery tests so the run it triggers never reaches their expectations.
func TestAirflowTools(t *testing.T) {
	_, base := setup(t)
	testTools(t, base, rest2(base), "/api/v1")
}
