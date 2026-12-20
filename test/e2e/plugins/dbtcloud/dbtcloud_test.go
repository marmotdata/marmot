//go:build e2e

// Package dbtcloud tests the dbtcloud plugin against a WireMock fake of the dbt Cloud Administrative API built from the published OpenAPI documents (README.md): the fake serves one project's environments, jobs, latest successful runs and the dbt e2e artefacts, the test runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing, that a source outage fails the run without withdrawing anything and that a job the API stops listing loses its asset.
package dbtcloud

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

// zone and targetZone are unique per test run, so runs against a reused Marmot never see each other's assets: zone names the dbt Cloud account, targetZone the warehouse it builds into.
var (
	zone       = harness.UniqueName("e2e-dbtcloud")
	targetZone = harness.UniqueName("e2e-dbtcloud-wh")
)

var fx = harness.NewFixture("dbtcloud")

// token is the service token the fake's mappings require in the Authorization header.
const token = "e2e-dbt-cloud-token"

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// override posts each mapping in a fixture directory to WireMock's admin API; they carry a higher priority than fixture/mappings, so they replace the matching response.
func override(t *testing.T, base, dir string) {
	t.Helper()
	files, err := filepath.Glob(fx.Path(dir + "/*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no mappings in %s: %v", dir, err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("reading %s: %v", f, err)
		}
		resp, err := http.Post(base+"/__admin/mappings", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("posting %s: %v", f, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("posting %s: status %d: %s", f, resp.StatusCode, body)
		}
	}
}

// catchAllID is the id of fixture/mappings/zz-catch-all.json, the 599 answer to anything the fake does not serve.
const catchAllID = "5990cafe-0000-4000-8000-000000000599"

// requireAllMatched fails the test when the plugin sent the fake any request that only the catch-all answered: a plugin that logs a 599 and carries on would otherwise pass. The mappings also require the token, so a request without it is unmatched too.
func requireAllMatched(t *testing.T, base string) {
	t.Helper()
	resp, err := http.Get(base + "/__admin/requests")
	if err != nil {
		t.Fatalf("reading the fake's request journal: %v", err)
	}
	defer resp.Body.Close()
	var journal struct {
		Requests []struct {
			Request struct {
				Method string `json:"method"`
				URL    string `json:"url"`
			} `json:"request"`
			StubMapping struct {
				ID string `json:"id"`
			} `json:"stubMapping"`
			WasMatched bool `json:"wasMatched"`
		} `json:"requests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&journal); err != nil {
		t.Fatalf("decoding the fake's request journal: %v", err)
	}
	if len(journal.Requests) == 0 {
		t.Errorf("the fake's request journal is empty: the plugin never called it")
	}
	for _, r := range journal.Requests {
		if !r.WasMatched || r.StubMapping.ID == catchAllID {
			t.Errorf("the plugin called %s %s, which the fake does not serve (599)", r.Request.Method, r.Request.URL)
		}
	}
}

func TestDBTCloud(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "dbtcloud", 8080)
	if harness.Breaking() {
		// The project is renamed, so the project asset's name and every model's project_name differ.
		override(t, base, "fixture/break")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "TZONE": targetZone})

	// Every option is set, include_run_results on as in the dbt test, so the model metadata can be compared with that test's.
	p := c.CreatePipeline(t, harness.UniqueName("e2e-dbtcloud"), "dbtcloud", map[string]any{
		"access_url": base, "account_id": 1001, "api_token": token,
		"include_catalog": true, "include_run_results": true,
		"discover_models": true, "discover_sources": true, "discover_jobs": true,
		"zone": zone, "target_zone": targetZone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	requireAllMatched(t, base)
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

	// Second run over the same fixture: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the access URL pointing nowhere a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: the API stops listing the hourly job; its asset goes.
	override(t, base, "fixture/remove")
	gone := "mrn://asset/job/dbt-cloud@" + zone + "/1001.4002"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after removing a job deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	requireAllMatched(t, base)
}
