//go:build e2e

// Package cloudrun tests the cloudrun plugin against a WireMock fake of the Cloud Run Admin API v2 built from the published discovery document (README.md): the fake serves fixture/mappings, the test runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that a service the API stops listing loses its asset.
package cloudrun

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

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-cloudrun")

var fx = harness.NewFixture("cloudrun")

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

// requireAllMatched fails the test when the plugin sent the fake any request that only the catch-all answered (P2-15): a plugin that logs a 599 and carries on would otherwise pass.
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
	for _, r := range journal.Requests {
		if !r.WasMatched || r.StubMapping.ID == catchAllID {
			t.Errorf("the plugin called %s %s, which the fake does not serve (599)", r.Request.Method, r.Request.URL)
		}
	}
}

// seedBuckets creates the GCS bucket assets the fixture's workloads mount, as the gcs plugin would, so the plugin's FEEDS edges from them are written and can be asserted.
func seedBuckets(t *testing.T, c *harness.Client, names ...string) {
	t.Helper()
	for _, name := range names {
		var out struct {
			ID string `json:"id"`
		}
		c.JSON(t, http.MethodPost, "/api/v1/assets/", map[string]any{"name": name, "mrn": "mrn://asset/bucket/gcs/" + name, "type": "Bucket", "providers": []string{"GCS"}}, http.StatusCreated, &out)
		t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+out.ID, nil) })
	}
}

func TestCloudRun(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "cloudrun", 8080)
	if harness.Breaking() {
		override(t, base, "fixture/break")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	seedBuckets(t, c, "e2e-orders-data", "e2e-exports")

	// Regions are named: Cloud Run refuses "-" as the services parent (TestCloudRunAllLocations covers the empty setting).
	p := c.CreatePipeline(t, harness.UniqueName("e2e-cloudrun"), "cloudrun", map[string]any{
		"project_id": "e2e-project", "locations": []string{"europe-west2", "us-central1"}, "endpoint": base, "disable_auth": true, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets and fields.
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

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: the API stops listing the hello service; its asset goes.
	override(t, base, "fixture/remove")
	gone := "mrn://asset/service/cloud-run@" + zone + "/us-central1-hello"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after removing a service deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	requireAllMatched(t, base)
}

// TestCloudRunAllLocations leaves locations empty, which the plugin documents as "every region is scanned" (source.go Locations). The plugin lists services under projects/<p>/locations/-, but the Cloud Run Admin API v2 says the services parent "cannot be the \"-\" wildcard" (projects.locations.services.list, discovery revision 20261113), so the fake answers 400 INVALID_ARGUMENT as Google documents. The project's regions are listed by run v1 projects.locations.list, which the fake serves. The expectation is the documented outcome: the one service in the project's one region.
func TestCloudRunAllLocations(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "cloudrun", 8080)
	z := harness.UniqueName("e2e-cloudrun-all")
	want := harness.LoadExpected(t, fx.Path("expected_all_locations.json"), map[string]string{"ZONE": z})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-cloudrun-all"), "cloudrun", map[string]any{
		"project_id": "e2e-wild", "endpoint": base, "disable_auth": true, "zone": z,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
	harness.AssertCatalog(t, c, want)
	requireAllMatched(t, base)
}
