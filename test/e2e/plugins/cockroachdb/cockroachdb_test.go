//go:build e2e

// Package cockroachdb tests the cockroachdb plugin: it seeds a single-node CockroachDB from fixture/seed.sql, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that removing a table removes its asset and edges.
package cockroachdb

import (
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-crdb")

var fx = harness.NewFixture("cockroachdb")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func sql(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "cockroach", fx.File(t, file), "cockroach", "sql", "--insecure")
}

// waitForStatistics waits until the statistics cache reports the row estimates ANALYZE collected for the six fixture tables, because CockroachDB fills that cache asynchronously and the plugin reads it. This waits for the fixture to settle; it never retries an assertion.
func waitForStatistics(t *testing.T) {
	t.Helper()
	const query = `SELECT count(*) FROM crdb_internal.table_row_statistics s JOIN crdb_internal.tables t ON t.table_id = s.table_id WHERE t.database_name = 'shop' AND t.state = 'PUBLIC' AND s.estimated_row_count > 0`
	deadline := time.Now().Add(60 * time.Second)
	for {
		out := fx.Exec(t, "cockroach", nil, "cockroach", "sql", "--insecure", "-d", "shop", "--format=csv", "-e", query)
		lines := strings.Split(strings.TrimSpace(out), "\n")
		if lines[len(lines)-1] == "6" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("the fixture's table statistics did not settle within 60s: %s", out)
		}
		time.Sleep(time.Second)
	}
}

func TestCockroachDB(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	sql(t, "fixture/seed.sql")
	if harness.Breaking() {
		sql(t, "fixture/break.sql")
	}
	waitForStatistics(t)

	port := fx.Port(t, "cockroach", 26257)
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": port, "ZONE": zone})

	portNum, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("published port %q: %v", port, err)
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-cockroachdb"), "cockroachdb", map[string]any{
		"host": "127.0.0.1", "port": portNum, "user": "root", "zone": zone,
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

	// Queries run in shop, the only database with tables, without a setting that says so.
	q := c.CreateQueryable(t, "cockroachdb", map[string]any{"host": "127.0.0.1", "port": portNum, "user": "root", "zone": zone})
	if got, failure := c.Query(t, q.Name, "SELECT count(*) FROM orders"); got != "[[3]]" {
		t.Errorf("a query with no database set answered %q %s, want [[3]]", got, failure)
	}

	// With tables in more databases, each query runs in the one that has them.
	do := func(statements string) {
		t.Helper()
		fx.Exec(t, "cockroach", nil, "cockroach", "sql", "--insecure", "-e", statements)
	}
	do("CREATE DATABASE billing; CREATE TABLE billing.public.invoices (id INT); INSERT INTO billing.public.invoices VALUES (1), (2); CREATE DATABASE hr; CREATE TABLE hr.public.salaries (id INT)")
	many := c.CreateQueryable(t, "cockroachdb", map[string]any{"host": "127.0.0.1", "port": portNum, "user": "root", "zone": zone + "-many", "exclude_databases": []string{"system", "hr"}})
	harness.RequireSucceeded(t, c.RunPipeline(t, many.ID, 3*time.Minute))
	for statement, rows := range map[string]string{
		"SELECT count(*) FROM orders":                                                 "[[3]]",
		"SELECT count(*) FROM invoices":                                               "[[2]]",
		"SELECT count(*) FROM billing.public.invoices":                                "[[2]]",
		"SELECT count(*) FROM shop.public.orders o, billing.public.invoices i":        "[[6]]",
		"WITH orders AS (SELECT id FROM invoices WHERE id = 1) SELECT id FROM orders": "[[1]]",
	} {
		if got, failure := c.Query(t, many.Name, statement); got != rows {
			t.Errorf("%s: rows %q %s, want %s", statement, got, failure, rows)
		}
	}
	for statement, why := range map[string]string{
		"SELECT 1 FROM orders, invoices": "these tables are in different databases: invoices is in billing; orders is in shop. Write the database of each too, as in billing.public.invoices.",
		"SELECT id FROM salaries":        "does not exist",
	} {
		if got, failure := c.Query(t, many.Name, statement); got != "" || !strings.Contains(failure, why) {
			t.Errorf("%s: rows %q %q, want %q", statement, got, failure, why)
		}
	}
	do("DROP DATABASE billing CASCADE; DROP DATABASE hr CASCADE")

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: drop one table; its asset and every edge touching it go.
	sql(t, "fixture/remove.sql")
	gone := "mrn://asset/table/cockroachdb@" + zone + "/shop.inventory.stock_levels"
	afterRemoval := want.Without(gone)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, afterRemoval, gone)
}
