//go:build e2e

// Package weaviate tests the weaviate plugin: it seeds collections with a cross-reference, named vectors, a multi-tenant collection with two tenants, an alias and objects with explicit vectors from fixture/seed.json into a real Weaviate, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json. It then checks a second run changes nothing, runs the plugin's live tool test against the same instance, and checks that deleting a collection removes its asset.
package weaviate

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// apiKey is the key compose.yml lets in; anonymous access is off, so every call proves the plugin sends it.
const apiKey = "e2e-key"

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-weaviate")

var fx = harness.NewFixture("weaviate")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// apply sends each request in a fixture file to Weaviate and fails the test on an error status.
func apply(t *testing.T, base, file string) {
	t.Helper()
	var reqs []struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Body   json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(fx.File(t, file), &reqs); err != nil {
		t.Fatalf("decoding %s: %v", file, err)
	}
	for _, r := range reqs {
		req, err := http.NewRequest(r.Method, base+r.Path, bytes.NewReader(r.Body))
		if err != nil {
			t.Fatalf("building %s %s: %v", r.Method, r.Path, err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+apiKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", r.Method, r.Path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("%s %s: status %d: %s", r.Method, r.Path, resp.StatusCode, raw)
		}
	}
}

// liveTools runs the plugin's TestLiveWeaviate against the seeded instance: tools and the preview have no path through Marmot's pipeline runs, so the compiled plugin is driven over its own protocol instead.
func liveTools(t *testing.T, base string) {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join("..", "..", "..", "..", "plugins", "weaviate"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("go", "test", "./weaviate", "-run", "^TestLiveWeaviate$", "-count=1", "-v")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOWORK=off", "WEAVIATE_LIVE_URL="+base, "WEAVIATE_LIVE_API_KEY="+apiKey)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("live tool test failed: %v\n%s", err, out)
	}
	if !bytes.Contains(out, []byte("--- PASS: TestLiveWeaviate")) {
		t.Fatalf("live tool test did not run:\n%s", out)
	}
}

func TestWeaviate(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "weaviate", 8080)
	apply(t, base, "fixture/seed.json")
	if harness.Breaking() {
		apply(t, base, "fixture/break.json")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-weaviate"), "weaviate", map[string]any{
		"url": base, "api_key": apiKey, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields, columns and lineage.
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

	// Tools and preview against the same instance. Every change they make is undone, and backups are not catalogued.
	liveTools(t, base)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete the Draft collection; its asset goes.
	apply(t, base, "fixture/remove.json")
	gone := "mrn://asset/collection/weaviate@" + zone + "/draft"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a collection deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
