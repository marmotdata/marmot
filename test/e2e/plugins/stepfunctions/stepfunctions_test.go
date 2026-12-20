//go:build e2e

// Package stepfunctions seeds a Moto server with the state machines, activity, EventBridge rules and schedules in fixture/seed.py, catalogues the function, queue, topic and table the workflow uses with lambda, sqs, sns and dynamodb pipelines in the same zone, runs the stepfunctions plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting a rule removes its asset and edges.
package stepfunctions

import (
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = harness.NewFixture("stepfunctions")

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

func TestStepFunctions(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	endpoint := seed(t)
	if harness.Breaking() {
		py(t, "fixture/break.py")
	}

	creds := map[string]any{"id": "e2e", "secret": "e2e", "region": "us-east-1", "endpoint": endpoint}
	zone := harness.UniqueName("e2e-stepfunctions")

	// The function, queue, topic and table the workflow uses come from their own plugins in the same zone, so the edges to them resolve.
	for _, plugin := range []string{"lambda", "sqs", "sns", "dynamodb"} {
		p := c.CreatePipeline(t, harness.UniqueName("e2e-stepfunctions-"+plugin), plugin, map[string]any{"credentials": creds, "zone": zone})
		t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
		harness.RequireSucceeded(t, c.RunPipeline(t, p.ID, 3*time.Minute))
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-stepfunctions"), "stepfunctions", map[string]any{
		"credentials":            creds,
		"tags":                   []string{"e2e"},
		"tags_to_metadata":       true,
		"include_lambda_targets": true,
		"zone":                   zone,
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

	// Removal: delete the hourly rule; its asset and both its edges go.
	py(t, "fixture/remove.py")
	gone := "mrn://asset/rule/eventbridge@" + zone + "/default.e2e-hourly"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a rule deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
