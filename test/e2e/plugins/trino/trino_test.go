//go:build e2e

// Package trino tests the trino plugin: it seeds two Hive catalogs on file metastores inside a real Trino, runs the plugin through Marmot as pipeline runs and checks what lands against expected.json and expected_transforms.json, then checks a second run changes nothing and that dropping a table removes its asset and edges.
package trino

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = harness.NewFixture("trino")

var seeded bool

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func sql(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "trino", fx.File(t, file), "trino")
}

// setup starts and seeds Trino once per test binary and returns the published port.
func setup(t *testing.T) (*harness.Client, int) {
	t.Helper()
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	if !seeded {
		sql(t, "fixture/seed.sql")
		sql(t, "fixture/transforms.sql")
		if harness.Breaking() {
			sql(t, "fixture/break.sql")
		}
		seeded = true
	}
	port, err := strconv.Atoi(fx.Port(t, "trino", 8080))
	if err != nil {
		t.Fatalf("published port: %v", err)
	}
	return c, port
}

// pipeline creates a pipeline over one catalog with otherwise the documented minimum: include_catalogs, include_columns and exclude_catalogs take their defaults. secure is set off because the fixture has no TLS.
func pipeline(t *testing.T, c *harness.Client, port int, catalog, zone string) *harness.Pipeline {
	t.Helper()
	p := c.CreatePipeline(t, harness.UniqueName("e2e-trino"), "trino", map[string]any{
		"host": "127.0.0.1", "port": port, "user": "marmot", "secure": false, "catalog": catalog, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	return p
}

func checkFirstRun(t *testing.T, c *harness.Client, run *harness.JobRun, want *harness.Expected) {
	t.Helper()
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
}

func TestTrino(t *testing.T) {
	c, port := setup(t)
	zone := harness.UniqueName("e2e-trino")
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": strconv.Itoa(port), "ZONE": zone})
	p := pipeline(t, c, port, "lake", zone)

	// First run: exactly the expected assets, fields and lineage.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	checkFirstRun(t, c, run, want)
	if t.Failed() {
		return
	}

	// Second run over the same catalog: nothing new, nothing deleted, same catalog.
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
	gone := "mrn://asset/table/trino@" + zone + "/lake.shop.customers"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// TestTrinoViewTransforms checks the column lineage of a view that computes a column (an aggregate), kept in its own catalog so the main test does not depend on it.
func TestTrinoViewTransforms(t *testing.T) {
	c, port := setup(t)
	zone := harness.UniqueName("e2e-trino-calc")
	want := harness.LoadExpected(t, fx.Path("expected_transforms.json"), map[string]string{"HOST": "127.0.0.1", "PORT": strconv.Itoa(port), "ZONE": zone})
	p := pipeline(t, c, port, "calc", zone)
	checkFirstRun(t, c, c.RunPipeline(t, p.ID, 3*time.Minute), want)
}
