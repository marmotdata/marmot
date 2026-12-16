//go:build e2e

// Package cassandra tests the cassandra plugin: it seeds keyspaces, a user type, tables, an index and a materialized view from fixture/seed.cql into a real Cassandra node, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that dropping a table removes its asset.
package cassandra

import (
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-cassandra")

var fx = harness.NewFixture("cassandra")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func cqlsh(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "cassandra", fx.File(t, file), "cqlsh")
}

func TestCassandra(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	cqlsh(t, "fixture/seed.cql")
	if harness.Breaking() {
		cqlsh(t, "fixture/break.cql")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	p := c.CreatePipeline(t, harness.UniqueName("e2e-cassandra"), "cassandra", map[string]any{
		"hosts": []string{"127.0.0.1:" + fx.Port(t, "cassandra", 9042)}, "ssl": false, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields, columns and lineage.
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

	// The view carries the CQL that defines it, which the harness's asset type does not read.
	view := "mrn://asset/view/cassandra@" + zone + "/shop.orders_by_status"
	if id := c.Resolve(t, view); id != "" {
		var raw struct {
			Query         string `json:"query"`
			QueryLanguage string `json:"query_language"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/assets/"+id, nil, http.StatusOK, &raw)
		wantQuery := "SELECT status, customer_id, order_date, order_id FROM shop.orders WHERE status IS NOT NULL AND customer_id IS NOT NULL AND order_date IS NOT NULL AND order_id IS NOT NULL"
		if raw.Query != wantQuery || raw.QueryLanguage != "CQL" {
			t.Errorf("%s: query %q (%s), want %q (CQL)", view, raw.Query, raw.QueryLanguage, wantQuery)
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
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: drop audit.events; its asset and edge go and the audit keyspace counts no tables.
	cqlsh(t, "fixture/remove.cql")
	gone := "mrn://asset/table/cassandra@" + zone + "/audit.events"
	after := want.Without(gone)
	audit := "mrn://asset/keyspace/cassandra@" + zone + "/audit"
	for i := range after.Assets {
		if after.Assets[i].MRN == audit {
			md := map[string]any{}
			for k, v := range after.Assets[i].Metadata {
				md[k] = v
			}
			md["table_count"] = 0
			after.Assets[i].Metadata = md
		}
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, after, gone)
}
