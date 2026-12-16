//go:build e2e

// Package amundsen tests the amundsen plugin against a real Neo4j holding an Amundsen metadata graph seeded from fixture/graph.cypher, which follows Amundsen's databuilder model.
package amundsen

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// prefix makes the graph's cluster and dashboard group names unique to the run: the plugin projects Amundsen tables onto their source systems' MRNs, which carry no zone.
var prefix = harness.UniqueName("e2e-amd")

var fx = harness.NewFixture("amundsen")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func cypher(t *testing.T, file string) {
	t.Helper()
	script := strings.ReplaceAll(string(fx.File(t, file)), "${P}", prefix)
	fx.Exec(t, "neo4j", []byte(script), "cypher-shell", "-u", "neo4j", "-p", "e2e-password")
}

func TestAmundsen(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	cypher(t, "fixture/graph.cypher")
	if harness.Breaking() {
		cypher(t, "fixture/break.cypher")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"P": prefix})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-amundsen"), "amundsen", map[string]any{
		"uri": "bolt://127.0.0.1:" + fx.Port(t, "neo4j", 7687), "username": "neo4j", "password": "e2e-password",
		"encrypted": false, "amundsen_url": "http://amundsen.example.com",
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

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

	// Removal: the customers table leaves the graph, so its asset and its edge to order_summary go.
	cypher(t, "fixture/remove.cypher")
	gone := "mrn://asset/table/postgresql/" + prefix + ".public.customers"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after removing a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
