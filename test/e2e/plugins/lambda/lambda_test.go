//go:build e2e

// Package lambda seeds a Moto server with the functions in fixture/seed.py, runs the lambda plugin through Marmot as a pipeline run and checks what lands against expected.json, catalogues the queues, topic, stream and table the functions use with sqs, sns, kinesis and dynamodb pipelines in the same zone first so the lineage resolves, then checks a second run changes nothing, exercises the tools and the trigger through fixture/toolcall, and checks that deleting a function removes its asset and edges.
package lambda

import (
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = harness.NewFixture("lambda")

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

func TestLambda(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	endpoint := seed(t)
	if harness.Breaking() {
		py(t, "fixture/break.py")
	}

	zone := harness.UniqueName("e2e-lambda")
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "LATEST": "$LATEST"})
	creds := map[string]any{"id": "e2e", "secret": "e2e", "region": "us-east-1", "endpoint": endpoint}

	// The queues, topic, stream and table the functions read and write come from their own plugins in the same zone, so the edges to them resolve.
	for _, plugin := range []string{"sqs", "sns", "kinesis", "dynamodb"} {
		other := c.CreatePipeline(t, harness.UniqueName("e2e-lambda-"+plugin), plugin, map[string]any{"credentials": creds, "zone": zone})
		t.Cleanup(func() { c.DeletePipeline(t, other.ID) })
		harness.RequireSucceeded(t, c.RunPipeline(t, other.ID, 3*time.Minute))
	}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-lambda"), "lambda", map[string]any{
		"credentials":      creds,
		"tags":             []string{"e2e"},
		"tags_to_metadata": true,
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

	// Tools and the trigger, over the plugin protocol (tools_test.go). Reserved concurrency is not catalogued metadata.
	testTools(t, endpoint)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete the notify function; its asset goes.
	py(t, "fixture/remove.py")
	gone := "mrn://asset/function/lambda@" + zone + "/e2e-notify"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a function deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
