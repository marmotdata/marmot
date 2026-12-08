//go:build e2e

// Package vertexai tests the vertexai plugin against a WireMock fake of the Vertex AI API v1 built from the published discovery document (README.md): the fake serves fixture/mappings, the test runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that a model the API stops listing loses its asset.
package vertexai

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-vertexai")

var fx = harness.NewFixture("vertexai")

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

// seed creates assets the plugin's lineage points at, as the gcs and bigquery plugins would, so its FEEDS edges from them are written and can be asserted. Each entry is type, provider, name.
func seed(t *testing.T, c *harness.Client, assets ...[3]string) {
	t.Helper()
	for _, a := range assets {
		var out struct {
			ID string `json:"id"`
		}
		mrn := "mrn://asset/" + strings.ToLower(a[0]) + "/" + strings.ToLower(a[1]) + "/" + a[2]
		c.JSON(t, http.MethodPost, "/api/v1/assets/", map[string]any{"name": a[2], "mrn": mrn, "type": a[0], "providers": []string{a[1]}}, http.StatusCreated, &out)
		t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+out.ID, nil) })
	}
}

func TestVertexAI(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "vertexai", 8080)
	if harness.Breaking() {
		override(t, base, "fixture/break")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	seed(t, c, [3]string{"Bucket", "GCS", "e2e-models"}, [3]string{"Table", "BigQuery", "e2e-project.features.customers"})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-vertexai"), "vertexai", map[string]any{
		"project_id": "e2e-project", "locations": []string{"europe-west4"}, "endpoint": base, "disable_auth": true, "include_pipeline_jobs": true, "zone": zone,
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

	// Removal: the API stops listing model 112; its asset goes.
	override(t, base, "fixture/remove")
	gone := "mrn://asset/model/vertex-ai@" + zone + "/112"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after removing a model deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	requireAllMatched(t, base)
}

// TestVertexAITabularDataset scans us-central1, which holds one BigQuery-backed tabular dataset in the shape Google writes (inputConfig.bigquerySource.uri), and expects what the plugin documents for it: source_uris and a FEEDS edge from the BigQuery table (README lineage table).
func TestVertexAITabularDataset(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "vertexai", 8080)
	z := harness.UniqueName("e2e-vertexai-tab")
	want := harness.LoadExpected(t, fx.Path("expected_tabular.json"), map[string]string{"ZONE": z})
	seed(t, c, [3]string{"Table", "BigQuery", "e2e-project.vertex_src.orders"})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-vertexai-tab"), "vertexai", map[string]any{
		"project_id": "e2e-project", "locations": []string{"us-central1"}, "endpoint": base, "disable_auth": true, "zone": z,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	requireAllMatched(t, base)
	harness.AssertRunAssets(t, c, run, want)
	if run.AssetsCreated != *want.Run.AssetsCreated || run.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d assets and %d lineage edges, want %d and %d", run.AssetsCreated, run.LineageCreated, *want.Run.AssetsCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
}
