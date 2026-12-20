//go:build e2e

// Package airbyte tests the airbyte plugin against a WireMock fake of the Airbyte public API built from its published OpenAPI description (README.md): the fake serves fixture/mappings, the test runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing, that a run with the API unreachable withdraws nothing and that a connection the API stops listing loses its asset.
package airbyte

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-airbyte")

var fx = harness.NewFixture("airbyte")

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

// requireAllMatched fails the test when the plugin sent the fake any request that only the catch-all answered: a plugin that logs a 599 and carries on would otherwise pass.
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

// stub is a table asset another plugin would catalogue, created so the plugin's edges to it are written.
type stub struct {
	name, mrn, provider string
}

// seedTables creates the stubs and returns their ids by MRN.
func seedTables(t *testing.T, c *harness.Client, stubs ...stub) map[string]string {
	t.Helper()
	ids := map[string]string{}
	for _, s := range stubs {
		var out struct {
			ID string `json:"id"`
		}
		c.JSON(t, http.MethodPost, "/api/v1/assets/", map[string]any{"name": s.name, "mrn": s.mrn, "type": "Table", "providers": []string{s.provider}}, http.StatusCreated, &out)
		ids[s.mrn] = out.ID
		t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+out.ID, nil) })
	}
	return ids
}

type columnPair struct {
	From []string
	To   string
}

func columnPairs(from func(i int) ([]string, string), n int) []columnPair {
	out := make([]columnPair, n)
	for i := range n {
		f, to := from(i)
		out[i] = columnPair{f, to}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].To < out[j].To })
	return out
}

// requireColumnLineage checks the column lineage of the DEPENDS_ON edge between two stubs, which the catalog comparison does not reach because neither end is a plugin asset.
func requireColumnLineage(t *testing.T, c *harness.Client, sourceID string, want harness.ExpectedLineage) {
	t.Helper()
	var got *harness.LineageEdge
	for _, e := range c.Lineage(t, sourceID, 1).Edges {
		if e.Source == want.Source && e.Target == want.Target && e.Type == want.Type {
			e := e
			got = &e
		}
	}
	if got == nil {
		t.Errorf("missing lineage edge %s -[%s]-> %s", want.Source, want.Type, want.Target)
		return
	}
	g := columnPairs(func(i int) ([]string, string) { return got.ColumnLineage[i].FromColumns, got.ColumnLineage[i].ToColumn }, len(got.ColumnLineage))
	w := columnPairs(func(i int) ([]string, string) {
		return want.ColumnLineage[i].FromColumns, want.ColumnLineage[i].ToColumn
	}, len(want.ColumnLineage))
	gj, _ := json.Marshal(g)
	wj, _ := json.Marshal(w)
	if !bytes.Equal(gj, wj) {
		t.Errorf("column lineage %s -[%s]-> %s differs\n got: %s\nwant: %s", want.Source, want.Type, want.Target, gj, wj)
	}
}

// catalogView keeps the edges that touch one of the plugin's assets, which are the ones AssertCatalog reads; the table-to-table DEPENDS_ON edge joins two stubs, so requireColumnLineage checks it instead (the run checks still compare every edge).
func catalogView(e *harness.Expected) *harness.Expected {
	mine := map[string]bool{}
	for _, a := range e.Assets {
		mine[a.MRN] = true
	}
	out := *e
	out.Lineage = nil
	for _, l := range e.Lineage {
		if mine[l.Source] || mine[l.Target] {
			out.Lineage = append(out.Lineage, l)
		}
	}
	return &out
}

func TestAirbyte(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "airbyte", 8080)
	if harness.Breaking() {
		override(t, base, "fixture/break")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	const pgOrders = "mrn://asset/table/postgresql/shop.public.orders"
	ids := seedTables(t, c,
		stub{"orders", pgOrders, "PostgreSQL"},
		stub{"customers", "mrn://asset/table/postgresql/shop.public.customers", "PostgreSQL"},
		stub{"SHOP_ORDERS", "mrn://asset/table/snowflake/analytics.raw.shop_orders", "Snowflake"},
		stub{"SHOP_CUSTOMERS", "mrn://asset/table/snowflake/analytics.raw.shop_customers", "Snowflake"},
		stub{"charges", "mrn://asset/table/bigquery/e2e-project.lake.charges", "BigQuery"},
	)

	p := c.CreatePipeline(t, harness.UniqueName("e2e-airbyte"), "airbyte", map[string]any{
		"api_url": base + "/api/public/v1", "client_id": "e2e-client", "client_secret": "e2e-secret",
		"workspaces": []string{"6f1c2a3b-0d4e-4f5a-8b6c-7d8e9f0a1b2c"}, "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets and fields.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	requireAllMatched(t, base)
	harness.AssertRunAssets(t, c, run, want)
	// expected.json gives the first run's counters: both are required and checked.
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if run.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", run.AssetsCreated, *want.Run.AssetsCreated)
	}
	if run.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", run.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, catalogView(want))
	for _, l := range want.Lineage {
		if l.Type == "DEPENDS_ON" {
			requireColumnLineage(t, c, ids[pgOrders], l)
		}
	}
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
	harness.AssertCatalog(t, c, catalogView(want))

	// Source down: with the API unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, catalogView(want), harness.CloseSource(c, p))

	// Removal: the API stops listing the Payments to lake connection; its asset goes.
	override(t, base, "fixture/remove")
	gone := "mrn://asset/pipeline/airbyte@" + zone + "/5abc8e6d-7f9b-4d3a-8c6e-8b0d2f4a6c7e"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after removing a connection deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, catalogView(want.Without(gone)), gone)
	requireAllMatched(t, base)
}
