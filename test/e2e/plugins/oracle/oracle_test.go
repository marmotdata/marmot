//go:build e2e

// Package oracle tests the oracle plugin: it seeds a real Oracle Database Free from fixture/seed.sql, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that removing a function removes its asset and edge.
package oracle

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-oracle")

var fx = harness.NewFixture("oracle")

// systemPassword is the fixture's throwaway SYSTEM password, the same as in compose.yml.
const systemPassword = "E2eFixturePass1"

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func sql(t *testing.T, file string) {
	t.Helper()
	// Each fixture file sets WHENEVER SQLERROR EXIT FAILURE, so sqlplus fails the step on the first error.
	fx.Exec(t, "oracle", fx.File(t, file), "sqlplus", "-s", "-L", "system/"+systemPassword+"@//localhost/FREEPDB1")
}

func TestOracle(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	sql(t, "fixture/seed.sql")
	if harness.Breaking() {
		sql(t, "fixture/break.sql")
	}

	port := fx.Port(t, "oracle", 1521)
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": port, "ZONE": zone, "DOLLAR": "$"})

	portNum, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("published port %q: %v", port, err)
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-oracle"), "oracle", map[string]any{
		"host": "127.0.0.1", "port": portNum, "user": "system", "password": systemPassword, "service_name": "FREEPDB1", "ssl": false, "zone": zone,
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

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: drop one function; its asset and its CONTAINS edge go.
	sql(t, "fixture/remove.sql")
	gone := "mrn://asset/function/oracle@" + zone + "/freepdb1.shop.order_count"
	afterRemoval := want.Without(gone)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a function deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, afterRemoval, gone)
}
