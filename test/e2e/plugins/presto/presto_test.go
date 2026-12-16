//go:build e2e

// Package presto tests the presto plugin: it seeds the memory catalog of a real PrestoDB coordinator from fixture/seed.sql, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that dropping a table removes its asset and edges.
package presto

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-presto")

var fx = harness.NewFixture("presto")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func sql(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "presto", fx.File(t, file), "presto-cli")
}

func TestPresto(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	sql(t, "fixture/seed.sql")
	if harness.Breaking() {
		sql(t, "fixture/break.sql")
	}

	port, err := strconv.Atoi(fx.Port(t, "presto", 8080))
	if err != nil {
		t.Fatalf("published port: %v", err)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": strconv.Itoa(port), "ZONE": zone})

	// Everything else takes the documented defaults; secure is off because the fixture has no TLS, and catalog keeps the image's tpch and tpcds catalogs out.
	p := c.CreatePipeline(t, harness.UniqueName("e2e-presto"), "presto", map[string]any{
		"host": "127.0.0.1", "port": port, "user": "marmot", "secure": false, "catalog": "memory", "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
	run := c.RunPipeline(t, p.ID, 5*time.Minute)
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

	// Second run over the same catalog: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 5*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: drop one table; its asset and every edge touching it go, and its catalog counts one table fewer (source.go createCatalogAsset writes table_count from what it found).
	sql(t, "fixture/remove.sql")
	gone := "mrn://asset/table/presto@" + zone + "/memory.shop.customers"
	afterRemoval := want.Without(gone)
	for i, a := range afterRemoval.Assets {
		if a.MRN == "mrn://asset/catalog/presto@"+zone+"/memory" {
			meta := map[string]any{}
			for k, v := range a.Metadata {
				meta[k] = v
			}
			meta["table_count"] = json.Number("1")
			afterRemoval.Assets[i].Metadata = meta
		}
	}
	third := c.RunPipeline(t, p.ID, 5*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, afterRemoval, gone)
}
