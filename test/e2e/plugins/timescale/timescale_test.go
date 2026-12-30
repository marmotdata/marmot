//go:build e2e

// Package timescale tests the timescale plugin: it seeds a real TimescaleDB from fixture/seed.sql, runs the timescale plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that removing a table removes its asset and edges.
package timescale

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-ts")

var fx = harness.NewFixture("timescale")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func psql(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "timescale", fx.File(t, file), "psql", "-q", "-v", "ON_ERROR_STOP=1", "-U", "shop", "-d", "tsshop")
}

func TestTimescale(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	psql(t, "fixture/seed.sql")
	if harness.Breaking() {
		psql(t, "fixture/break.sql")
	}

	port := fx.Port(t, "timescale", 5432)
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": port, "ZONE": zone})

	portNum, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("published port %q: %v", port, err)
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-timescale"), "timescale", map[string]any{
		"host": "127.0.0.1", "port": portNum, "user": "catalog_reader", "password": "reader", "ssl_mode": "disable", "zone": zone,
		// The server's default postgres database is left out because the OpenLineage suite in the same stack catalogues it without a zone and a known Marmot zone-resolution issue lets a zoned run adopt that asset; see the trace in expected.json.
		"filter": map[string]any{"exclude": []string{"^postgres$"}},
	})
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

	// Second run over the same fixture: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Queries run in tsshop, the only database with tables of its own, without a setting that says so.
	q := c.CreateQueryable(t, "timescale", map[string]any{"host": "127.0.0.1", "port": portNum, "user": "catalog_reader", "password": "reader", "ssl_mode": "disable", "zone": zone})
	if got, failure := c.Query(t, q.Name, "SELECT count(*) > 0 FROM devices"); got != "[[true]]" {
		t.Errorf("a query with no database set answered %q %s, want [[true]]", got, failure)
	}

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: drop one table; its asset and every edge touching it go.
	psql(t, "fixture/remove.sql")
	gone := "mrn://asset/table/postgresql@" + zone + "/tsshop.public.customers"
	afterRemoval := want.Without(gone)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, afterRemoval, gone)
}
