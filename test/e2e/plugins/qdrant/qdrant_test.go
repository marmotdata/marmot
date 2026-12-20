//go:build e2e

// Package qdrant tests the qdrant plugin: it seeds collections, payload indexes, aliases, points and a snapshot from fixture/seed.json into a real Qdrant, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing, that a run with Qdrant down withdraws nothing, that the plugin's tools read, preview and switch an alias and back over the plugin protocol, and that deleting a collection removes it and its alias.
package qdrant

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-qdrant")

var fx = harness.NewFixture("qdrant")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// apply sends each request in a fixture file to Qdrant and fails the test on an error status.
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

func TestQdrant(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "qdrant", 6333)
	apply(t, base, "fixture/seed.json")
	if harness.Breaking() {
		apply(t, base, "fixture/break.json")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-qdrant"), "qdrant", map[string]any{"url": base, "zone": zone})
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

	// Source down: with Qdrant unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Tools and preview have no Marmot endpoint in OSS, so the plugin's own test drives the built binary against this Qdrant over the plugin protocol: read tools, a preview, and switch_alias with its undo.
	cmd := exec.Command("go", "test", "./qdrant", "-run", "^TestLiveQdrant$", "-count=1", "-v")
	cmd.Dir = fx.Path("../../../../plugins/qdrant")
	cmd.Env = append(os.Environ(), "GOWORK=off", "QDRANT_LIVE_URL="+base)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Errorf("plugin tools against Qdrant: %v\n%s", err, out)
	} else if !bytes.Contains(out, []byte("--- PASS: TestLiveQdrant")) {
		t.Errorf("plugin tools against Qdrant did not run:\n%s", out)
	}

	// Removal: deleting the reviews collection also deletes its alias, so both assets go.
	apply(t, base, "fixture/remove.json")
	goneCollection := "mrn://asset/collection/qdrant@" + zone + "/reviews"
	goneAlias := "mrn://asset/alias/qdrant@" + zone + "/reviews_current"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 2 {
		t.Errorf("run after deleting a collection deleted %d assets, want 2", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(goneCollection, goneAlias), goneCollection, goneAlias)
}
