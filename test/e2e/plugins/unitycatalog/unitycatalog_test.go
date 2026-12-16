//go:build e2e

// Package unitycatalog tests the unitycatalog plugin against the open-source Unity Catalog server: it seeds a catalog with tables, a view, a volume, a function and a registered model with two versions through the REST API from fixture/seed.json, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting a table removes its asset and edges.
package unitycatalog

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-uc")

var fx = harness.NewFixture("unitycatalog")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// apply sends the REST requests in a fixture file, in order, to the server's API.
func apply(t *testing.T, base, file string) {
	t.Helper()
	raw := string(fx.File(t, file))
	var reqs []struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Body   json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal([]byte(raw), &reqs); err != nil {
		t.Fatalf("decoding %s: %v", file, err)
	}
	for _, r := range reqs {
		var body io.Reader
		if r.Body != nil {
			body = bytes.NewReader(r.Body)
		}
		req, err := http.NewRequest(r.Method, base+r.Path, body)
		if err != nil {
			t.Fatalf("building %s %s: %v", r.Method, r.Path, err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", r.Method, r.Path, err)
		}
		out, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode >= 300 {
			t.Fatalf("%s %s: status %d: %s", r.Method, r.Path, resp.StatusCode, out)
		}
	}
}

func TestUnityCatalog(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	host := "http://127.0.0.1:" + fx.Port(t, "uc", 8080)
	uri := host + "/api/2.1/unity-catalog"
	apply(t, uri, "fixture/seed.json")
	if harness.Breaking() {
		apply(t, uri, "fixture/break.json")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	// Every switch takes its default; catalogs leaves out the sample catalog the server ships.
	p := c.CreatePipeline(t, harness.UniqueName("e2e-unitycatalog"), "unitycatalog", map[string]any{"host": host, "catalogs": []string{"shop"}, "zone": zone})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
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

	// Second run over the same server: nothing new, nothing deleted, same catalog.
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

	// Removal: delete one table; its asset and every edge touching it go, and the catalog counts one table fewer (assets.go catalogAsset writes table_count from what the run found).
	apply(t, uri, "fixture/remove.json")
	gone := "mrn://asset/table/unity-catalog@" + zone + "/shop.sales.customers"
	afterRemoval := want.Without(gone)
	for i, a := range afterRemoval.Assets {
		if a.MRN == "mrn://asset/catalog/unity-catalog@"+zone+"/shop" {
			meta := map[string]any{}
			for k, v := range a.Metadata {
				meta[k] = v
			}
			meta["table_count"] = json.Number("2")
			afterRemoval.Assets[i].Metadata = meta
		}
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, afterRemoval, gone)
}
