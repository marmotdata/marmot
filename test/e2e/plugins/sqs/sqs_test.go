//go:build e2e

// Package sqs seeds a Moto server with the queues in fixture/seed.py, runs the sqs plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing, exercises the tools and the trigger through fixture/toolcall, and checks that deleting a queue removes its asset.
package sqs

import (
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = harness.NewFixture("sqs")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// seed empties Moto and loads fixture/seed.py.
func seed(t *testing.T) string {
	t.Helper()
	fx.Up(t)
	endpoint := "http://127.0.0.1:" + fx.Port(t, "moto", 5000)
	resp, err := http.Post(endpoint+"/moto-api/reset", "application/json", nil)
	if err != nil {
		t.Fatalf("resetting moto: %v", err)
	}
	resp.Body.Close()
	py(t, "fixture/seed.py")
	return endpoint
}

func py(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "moto", fx.File(t, file), "python", "-")
}

func TestSQS(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	endpoint := seed(t)
	if harness.Breaking() {
		py(t, "fixture/break.py")
	}

	zone := harness.UniqueName("e2e-sqs")
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-sqs"), "sqs", map[string]any{
		"credentials":      map[string]any{"id": "e2e", "secret": "e2e", "region": "us-east-1", "endpoint": endpoint},
		"tags":             []string{"e2e"},
		"tags_to_metadata": true,
		"discover_dlq":     true,
		"zone":             zone,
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

	// Tools and the trigger, over the plugin protocol (tools_test.go). Messages and purges change no catalogued metadata.
	testTools(t, endpoint)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete the FIFO queue; its asset goes.
	py(t, "fixture/remove.py")
	gone := "mrn://asset/queue/sqs@" + zone + "/e2e-ledger.fifo"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a queue deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
