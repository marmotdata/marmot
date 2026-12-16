//go:build e2e

// Package elasticsearch tests the elasticsearch plugin: it seeds indices, aliases and a data stream from fixture/seed.json into a real Elasticsearch, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting an index removes its asset.
package elasticsearch

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-es")

var fx = harness.NewFixture("elasticsearch")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// apply sends each request in a fixture file to the cluster and fails the test on an error status.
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

// splitColumns takes the columns out of the expectation so they can be compared without regard to order: the plugin builds them by ranging over a map.
func splitColumns(e *harness.Expected) map[string][]map[string]any {
	cols := map[string][]map[string]any{}
	for i := range e.Assets {
		if e.Assets[i].Columns != nil {
			cols[e.Assets[i].MRN] = e.Assets[i].Columns
			e.Assets[i].Columns = nil
			// The harness fails on an undeclared schema key (P2-12), so the columns stay declared as an array; assertColumns checks their content.
			if e.Assets[i].VolatileSchema == nil {
				e.Assets[i].VolatileSchema = harness.VolatileKeys{}
			}
			e.Assets[i].VolatileSchema["columns"] = "array"
		}
	}
	return cols
}

func byName(cols []map[string]any) []map[string]any {
	out := append([]map[string]any(nil), cols...)
	sort.Slice(out, func(i, j int) bool { return out[i]["name"].(string) < out[j]["name"].(string) })
	return out
}

func assertColumns(t *testing.T, c *harness.Client, want map[string][]map[string]any) {
	t.Helper()
	for m, cols := range want {
		a := c.AssetByMRN(t, m)
		if a == nil {
			continue // AssertCatalog reports the missing asset.
		}
		var got []map[string]any
		if err := json.Unmarshal([]byte(a.Schema["columns"]), &got); err != nil {
			t.Errorf("%s: schema.columns is not JSON: %v", m, err)
			continue
		}
		g, _ := json.Marshal(byName(got))
		w, _ := json.Marshal(byName(cols))
		var gv, wv any
		_ = json.Unmarshal(g, &gv)
		_ = json.Unmarshal(w, &wv)
		if !reflect.DeepEqual(gv, wv) {
			t.Errorf("%s: columns differ (sorted by name)\n got: %s\nwant: %s", m, g, w)
		}
	}
}

func TestElasticsearch(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "elasticsearch", 9200)
	apply(t, base, "fixture/seed.json")
	if harness.Breaking() {
		apply(t, base, "fixture/break.json")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	cols := splitColumns(want)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-elasticsearch"), "elasticsearch", map[string]any{
		"addresses": []string{base}, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields, columns and lineage.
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
	assertColumns(t, c, cols)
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
	assertColumns(t, c, cols)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete the orders index; its asset goes.
	apply(t, base, "fixture/remove.json")
	gone := "mrn://asset/table/elasticsearch@" + zone + "/orders"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting an index deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
