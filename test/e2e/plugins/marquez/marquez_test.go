//go:build e2e

// Package marquez tests the marquez plugin against a real Marquez API server and its PostgreSQL database, seeded by posting the OpenLineage events in fixture/events.json to Marquez and tagging two datasets through its API.
package marquez

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-marquez")

var fx = harness.NewFixture("marquez")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func call(t *testing.T, method, u string, body []byte) {
	t.Helper()
	req, err := http.NewRequest(method, u, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, u, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		t.Fatalf("%s %s: %d %s", method, u, resp.StatusCode, raw)
	}
}

// seed posts the fixture's events in order and applies the fixture's tags. Marquez upserts on run id, so seeding a reused stack again changes nothing, and it lists a deleted job again once an event names it.
func seed(t *testing.T, base string) {
	t.Helper()
	var events []json.RawMessage
	if err := json.Unmarshal(fx.File(t, "fixture/events.json"), &events); err != nil {
		t.Fatalf("fixture/events.json: %v", err)
	}
	for _, ev := range events {
		call(t, http.MethodPost, base+"/api/v1/lineage", ev)
	}
	shop := url.PathEscape("postgres://shop-db:5432")
	call(t, http.MethodPost, base+"/api/v1/namespaces/"+shop+"/datasets/shop.public.orders/tags/SENSITIVE", nil)
	call(t, http.MethodPost, base+"/api/v1/namespaces/"+shop+"/datasets/shop.public.customers/fields/region/tags/PII", nil)
}

func TestMarquez(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "marquez", 5000)
	seed(t, base)
	if harness.Breaking() {
		// Break: a later run of the summary job writes a new column, so order_summary's current schema has three columns.
		call(t, http.MethodPost, base+"/api/v1/lineage", fx.File(t, "fixture/break.json"))
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-marquez"), "marquez", map[string]any{"url": base, "zone": zone})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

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

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with Marquez unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: deleting orders_stream in Marquez hides it from the job list, so its asset and the edges touching it go. The topic it wrote stays, because Marquez still lists the dataset.
	call(t, http.MethodDelete, base+"/api/v1/namespaces/shop-etl/jobs/orders_stream", nil)
	gone := fmt.Sprintf("mrn://asset/job/flink@%s/shop-etl.orders_stream", zone)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting orders_stream deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
