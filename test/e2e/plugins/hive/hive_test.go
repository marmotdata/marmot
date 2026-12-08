//go:build e2e

// Package hive tests the hive plugin: it seeds HiveServer2 (embedded metastore) from fixture/seed.sql with beeline, runs the plugin through Marmot as a pipeline run over binary Thrift and checks what lands against expected.json, then checks a second run changes nothing and that dropping a table removes its asset and edges.
package hive

import (
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-hive")

var fx = harness.NewFixture("hive")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func beeline(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "hive", fx.File(t, file), "beeline", "-u", "jdbc:hive2://localhost:10000/", "-n", "hive", "--silent=true", "--force=false")
}

func TestHive(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	beeline(t, "fixture/seed.sql")
	if harness.Breaking() {
		beeline(t, "fixture/break.sql")
	}

	port, err := strconv.Atoi(fx.Port(t, "hive", 10000))
	if err != nil {
		t.Fatalf("published port: %v", err)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": strconv.Itoa(port), "ZONE": zone})

	// Everything else takes the documented defaults; ssl is off because the fixture has no TLS.
	p := c.CreatePipeline(t, harness.UniqueName("e2e-hive"), "hive", map[string]any{
		"host": "127.0.0.1", "port": port, "ssl": false, "zone": zone,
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

	// Second run over the same server: nothing new, nothing deleted, same catalog.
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

	// Removal: drop one table; its asset and every edge touching it go, and its database counts one table fewer (source.go discoverDatabase writes table_count from what it found).
	beeline(t, "fixture/remove.sql")
	gone := "mrn://asset/table/hive@" + zone + "/shop.customers"
	afterRemoval := want.Without(gone)
	for i, a := range afterRemoval.Assets {
		if a.MRN == "mrn://asset/database/hive@"+zone+"/shop" {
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
