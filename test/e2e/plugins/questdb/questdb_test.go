//go:build e2e

// Package questdb tests the questdb plugin: it seeds a real QuestDB from fixture/seed.sql over the HTTP /exec endpoint, runs the plugin through Marmot as a pipeline run over the PostgreSQL wire port and checks what lands against expected.json, then checks a second run changes nothing and that removing a table removes its asset.
package questdb

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-qdb")

var fx = harness.NewFixture("questdb")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// exec runs one statement through QuestDB's HTTP endpoint and returns the decoded response.
func exec(t *testing.T, statement string) map[string]any {
	t.Helper()
	u := "http://127.0.0.1:" + fx.Port(t, "questdb", 9000) + "/exec?query=" + url.QueryEscape(statement)
	resp, err := http.Get(u)
	if err != nil {
		t.Fatalf("running %q: %v", statement, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || resp.StatusCode != http.StatusOK || out["error"] != nil {
		t.Fatalf("running %q: status %d: %s", statement, resp.StatusCode, raw)
	}
	return out
}

// apply runs each statement of a fixture file; statements end with a semicolon at the end of a line and lines starting with -- are comments.
func apply(t *testing.T, file string) {
	t.Helper()
	for _, line := range strings.Split(string(fx.File(t, file)), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "--") {
			continue
		}
		exec(t, strings.TrimSuffix(line, ";"))
	}
}

// count returns the single number a SELECT count() statement answers.
func count(t *testing.T, statement string) int {
	t.Helper()
	data, _ := exec(t, statement)["dataset"].([]any)
	if len(data) != 1 {
		return -1
	}
	row, _ := data[0].([]any)
	n, _ := row[0].(float64)
	return int(n)
}

// waitForFixture waits until QuestDB has applied the WAL writes to trades and refreshed the materialized view, both of which happen asynchronously after the statements return. This waits for the fixture to settle; it never retries an assertion.
func waitForFixture(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for count(t, "SELECT count() FROM trades") != 3 || count(t, "SELECT count() FROM trades_hourly") != 3 ||
		count(t, "SELECT count() FROM materialized_views() WHERE last_refresh_finish_timestamp IS NOT NULL") != 1 {
		if time.Now().After(deadline) {
			t.Fatalf("QuestDB did not apply the fixture's WAL writes and refresh trades_hourly within 60s")
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func TestQuestDB(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	apply(t, "fixture/seed.sql")
	waitForFixture(t)
	if harness.Breaking() {
		apply(t, "fixture/break.sql")
	}

	port := fx.Port(t, "questdb", 8812)
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"HOST": "127.0.0.1", "PORT": port, "ZONE": zone})

	portNum, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("published port %q: %v", port, err)
	}
	p := c.CreatePipeline(t, harness.UniqueName("e2e-questdb"), "questdb", map[string]any{
		"host": "127.0.0.1", "port": portNum, "user": "admin", "password": "quest", "zone": zone,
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

	// Removal: drop one table; its asset goes.
	apply(t, "fixture/remove.sql")
	gone := "mrn://asset/table/questdb@" + zone + "/instruments"
	afterRemoval := want.Without(gone)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping a table deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, afterRemoval, gone)
}
