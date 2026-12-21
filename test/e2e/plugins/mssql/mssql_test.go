//go:build e2e

// Package mssql tests the mssql plugin: it seeds a real SQL Server 2025 Developer edition from fixture/seed.sql, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing, a data query runs through Marmot, tools, a preview and the schema_changed trigger run over the plugin protocol with fixture/toolcall, and removing a function removes its asset and edge.
package mssql

import (
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-mssql")

var fx = harness.NewFixture("mssql")

// saPassword is the fixture's throwaway sa password, the same as in compose.yml.
const saPassword = "E2e-Fixture-Pass1"

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func sql(t *testing.T, file string) {
	t.Helper()
	// -I turns QUOTED_IDENTIFIER on, which a persisted computed column needs; -b stops at the first error.
	fx.Exec(t, "mssql", fx.File(t, file), "/opt/mssql-tools18/bin/sqlcmd", "-C", "-I", "-b", "-S", "localhost", "-U", "sa", "-P", saPassword, "-i", "/dev/stdin")
}

func TestMSSQL(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	sql(t, "fixture/seed.sql")
	if harness.Breaking() {
		sql(t, "fixture/break.sql")
	}

	port := fx.Port(t, "mssql", 1433)
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": port, "ZONE": zone})

	portNum, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("published port %q: %v", port, err)
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-mssql"), "mssql", map[string]any{
		"host": "127.0.0.1", "port": portNum, "user": "sa", "password": saPassword, "trust_server_certificate": true, "zone": zone,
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

	t.Run("Query", func(t *testing.T) { testQuery(t, c, portNum) })
	t.Run("Tools", func(t *testing.T) { testTools(t, portNum) })

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: drop one function; its asset and its CONTAINS edge go.
	sql(t, "fixture/remove.sql")
	gone := "mrn://asset/function/sql-server@" + zone + "/shop.dbo.domain_of"
	afterRemoval := want.Without(gone)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a function deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, afterRemoval, gone)
}
