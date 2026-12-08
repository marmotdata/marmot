//go:build e2e

// Package clickhouse tests the clickhouse plugin: it seeds a real ClickHouse from fixture/seed.sql, runs the plugin through Marmot as a pipeline run over the native protocol and checks what lands against expected.json, then checks a second run changes nothing and that dropping a table removes its asset and edge.
package clickhouse

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-ch")

var fx = harness.NewFixture("clickhouse")

var seeded bool

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func sql(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "clickhouse", fx.File(t, file), "clickhouse-client", "-u", "marmot", "--password", "marmot", "--multiquery")
}

// setup starts and seeds ClickHouse once per test binary and returns the published native port.
func setup(t *testing.T) (*harness.Client, int) {
	t.Helper()
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	if !seeded {
		sql(t, "fixture/seed.sql")
		if harness.Breaking() {
			sql(t, "fixture/break.sql")
		}
		seeded = true
	}
	port, err := strconv.Atoi(fx.Port(t, "clickhouse", 9000))
	if err != nil {
		t.Fatalf("published port: %v", err)
	}
	return c, port
}

func checkFirstRun(t *testing.T, c *harness.Client, run *harness.JobRun, want *harness.Expected) {
	t.Helper()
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
}

// TestClickHouseDocumentedDefaults runs the plugin with only the connection settings, relying on the documented true defaults of include_columns, enable_metrics and exclude_system_tables, and expects the same catalog as TestClickHouse. secure is set off because the fixture has no TLS. It runs first so the removal step of TestClickHouse has not happened yet.
func TestClickHouseDocumentedDefaults(t *testing.T) {
	c, port := setup(t)
	z := harness.UniqueName("e2e-ch-defaults")
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": strconv.Itoa(port), "ZONE": z})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-clickhouse-defaults"), "clickhouse", map[string]any{
		"host": "127.0.0.1", "port": port, "user": "marmot", "password": "marmot", "secure": false, "zone": z,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	checkFirstRun(t, c, run, want)
}

func TestClickHouse(t *testing.T) {
	c, port := setup(t)
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": strconv.Itoa(port), "ZONE": zone})

	// The discovery switches are set because their documented true defaults are never applied (see TestClickHouseDocumentedDefaults).
	p := c.CreatePipeline(t, harness.UniqueName("e2e-clickhouse"), "clickhouse", map[string]any{
		"host": "127.0.0.1", "port": port, "protocol": "native", "user": "marmot", "password": "marmot", "secure": false,
		"include_databases": true, "include_columns": true, "enable_metrics": true, "exclude_system_tables": true, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	checkFirstRun(t, c, run, want)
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

	// Removal: drop one table; its asset and its CONTAINS edge go.
	sql(t, "fixture/remove.sql")
	gone := "mrn://asset/table/clickhouse@" + zone + "/shop.customers"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
