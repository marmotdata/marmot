//go:build e2e

package airflow

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// fx3 is the Airflow 3.4.1 fixture in airflow3/, its own compose project so it never shares state with the Airflow 2 one.
var fx3 = &harness.Fixture{Dir: filepath.Join(harness.Root(), "plugins", "airflow", "airflow3"), Project: "e2e-airflow3"}

// api3 calls Airflow 3's REST API with a JWT from /auth/token for the admin and returns the status.
func api3(t *testing.T, base, method, path, body string) int {
	t.Helper()
	resp, err := http.Post(base+"/auth/token", "application/json", strings.NewReader(`{"username":"admin","password":"admin"}`))
	if err != nil {
		t.Fatalf("signing in to Airflow 3: %v", err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var tok struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(raw, &tok); err != nil || tok.AccessToken == "" {
		t.Fatalf("signing in to Airflow 3: status %d: %s", resp.StatusCode, raw)
	}
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, base+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+tok.AccessToken)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// TestAirflow3 runs the plugin against Airflow 3.4.1, which serves only /api/v2 and signs in with a JWT. With only the connection settings it must find the version itself and catalogue the same DAGs, tasks, assets and lineage as on Airflow 2 (expected_airflow3.json) plus the one recent DAG run the test triggers. A second run must change nothing and deleting DAG cleanup must remove its assets. Then the tools and the dag_run_failed trigger run against it.
func TestAirflow3(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	// Its own prefix: the PostgreSQL and S3 assets carry no zone, so sharing the Airflow 2 tests' prefix would hand them assets this test already created.
	prefix3 := harness.UniqueName("e2e-af3")
	t.Setenv("E2E_AIRFLOW3_PREFIX", prefix3)
	fx3.Up(t)
	// The Airflow 2 fixture is started by the tests after this one; bringing this one down first keeps the two from running at once.
	t.Cleanup(fx3.Down)
	base := "http://127.0.0.1:" + fx3.Port(t, "airflow", 8080)
	z := harness.UniqueName("e2e-airflow3")

	if harness.Breaking() {
		// Break: orders_etl is unpaused.
		if s := api3(t, base, http.MethodPatch, "/api/v2/dags/orders_etl", `{"is_paused": false}`); s != http.StatusOK {
			t.Fatalf("unpausing orders_etl: status %d", s)
		}
	}
	// Two finished runs of orders_etl: one due in January 2026, outside the default seven days of run history, and one due now, which failed. Airflow 3.4 sets a triggered run's run_after to the time of the trigger unless the request names it, so the old run names it.
	for _, r := range []struct{ id, logicalDate, state string }{{"e2e-old", `"2026-01-02T00:00:00Z"`, "success"}, {"e2e-run", "null", "failed"}} {
		if s := api3(t, base, http.MethodPost, "/api/v2/dags/orders_etl/dagRuns", `{"dag_run_id": "`+r.id+`", "logical_date": `+r.logicalDate+`, "run_after": `+r.logicalDate+`}`); s != http.StatusOK {
			t.Fatalf("triggering run %s: status %d", r.id, s)
		}
		if s := api3(t, base, http.MethodPatch, "/api/v2/dags/orders_etl/dagRuns/"+r.id, `{"state": "`+r.state+`"}`); s != http.StatusOK {
			t.Fatalf("setting run %s to %s: status %d", r.id, r.state, s)
		}
	}
	want := harness.LoadExpected(t, fx.Path("expected_airflow3.json"), map[string]string{"ZONE": z, "P": prefix3})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-airflow3"), "airflow", map[string]any{
		"host": base, "username": "admin", "password": "admin", "zone": z,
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
	assertRunHistory(t, c, "mrn://asset/pipeline/airflow@"+z+"/orders_etl")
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

	if s := api3(t, base, http.MethodDelete, "/api/v2/dags/cleanup", ""); s != http.StatusNoContent {
		t.Fatalf("deleting DAG cleanup: status %d", s)
	}
	gone := cleanupMRNs(z)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a DAG deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)

	// Tools and the trigger, after discovery is done so the run they trigger never reaches its expectations.
	testTools(t, base, rest3(base), "/api/v2")
}

// assertRunHistory checks the DAG's run history holds exactly the recent run the test triggered, failed, as the trace in expected_airflow3.json derives.
func assertRunHistory(t *testing.T, c *harness.Client, dagMRN string) {
	t.Helper()
	a := c.AssetByMRN(t, dagMRN)
	if a == nil {
		t.Errorf("asset %s is not in Marmot", dagMRN)
		return
	}
	var got struct {
		RunHistory []struct {
			RunID        string `json:"run_id"`
			JobNamespace string `json:"job_namespace"`
			JobName      string `json:"job_name"`
			Status       string `json:"status"`
		} `json:"run_history"`
		Total int `json:"total"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/run-history/"+a.ID, nil, http.StatusOK, &got)
	if got.Total != 1 || len(got.RunHistory) != 1 {
		t.Errorf("%s: run history has %d runs, want 1 (e2e-run): %+v", dagMRN, got.Total, got.RunHistory)
		return
	}
	r := got.RunHistory[0]
	if r.RunID != "e2e-run" || r.Status != "FAIL" || r.JobNamespace != "airflow" || r.JobName != "orders_etl" {
		t.Errorf("%s: run = %+v, want run_id e2e-run, status FAIL, job airflow/orders_etl", dagMRN, r)
	}
}
