//go:build e2e

// Package datahub tests the datahub plugin against a WireMock fake of DataHub's GraphQL API built from DataHub's published schema (README.md): the fake serves fixture/mappings, the test runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing, that an unreachable DataHub leaves the catalog alone and that a chart DataHub stops listing loses its asset.
package datahub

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
var zone = harness.UniqueName("e2e-datahub")

var fx = harness.NewFixture("datahub")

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
const catchAllID = "5990cafe-0000-4000-8000-0000000d4799"

// requireAllMatched fails the test when the plugin sent the fake any request only the catch-all answered: a plugin that logged the failure and carried on would otherwise pass.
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
				Body   string `json:"body"`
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
			t.Errorf("the plugin called %s %s, which the fake does not serve (599): %.300s", r.Request.Method, r.Request.URL, r.Request.Body)
		}
	}
}

func TestDataHub(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "datahub", 8080)
	if harness.Breaking() {
		override(t, base, "fixture/break")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "BASE": base})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-datahub"), "datahub", map[string]any{
		"url": base, "token": "e2e-datahub-token", "zone": zone, "env_zones": map[string]string{"PROD": zone},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets and fields.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	requireAllMatched(t, base)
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

	// Source down: with DataHub unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: DataHub stops listing the look; its asset goes.
	override(t, base, "fixture/remove")
	gone := "mrn://asset/look/looker@" + zone + "/5"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after DataHub stopped listing the look deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	requireAllMatched(t, base)
}
