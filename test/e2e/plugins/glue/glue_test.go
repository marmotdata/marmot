//go:build e2e

// Package glue seeds a Moto server with the Glue catalogue, jobs and crawler in fixture/seed.py and a bucket, catalogues the bucket with a zoneless s3 pipeline, runs the glue plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing, that a database emptied of its last table keeps that table's asset with a warning, that deleting a job removes its asset, and finally runs the tools against Moto.
package glue

import (
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = harness.NewFixture("glue")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// seed empties Moto and loads fixture/seed.py with the run's prefix.
func seed(t *testing.T, prefix string) string {
	t.Helper()
	fx.Up(t)
	endpoint := "http://127.0.0.1:" + fx.Port(t, "moto", 5000)
	resp, err := http.Post(endpoint+"/moto-api/reset", "application/json", nil)
	if err != nil {
		t.Fatalf("resetting moto: %v", err)
	}
	resp.Body.Close()
	py(t, "fixture/seed.py", prefix)
	return endpoint
}

func py(t *testing.T, file, prefix string) {
	t.Helper()
	fx.Exec(t, "moto", fx.File(t, file), "python", "-", prefix)
}

func TestGlue(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	prefix := fmt.Sprintf("e2e%d", time.Now().UnixNano()%1_000_000_000)
	endpoint := seed(t, prefix)
	if harness.Breaking() {
		py(t, "fixture/break.py", prefix)
	}
	creds := map[string]any{"id": "e2e", "secret": "e2e", "region": "us-east-1", "endpoint": endpoint}

	// The bucket a table reads, catalogued without a zone because the glue plugin names buckets without one.
	s3 := c.CreatePipeline(t, harness.UniqueName("e2e-glue-s3"), "s3", map[string]any{"credentials": creds})
	t.Cleanup(func() { c.DeletePipeline(t, s3.ID) })
	harness.RequireSucceeded(t, c.RunPipeline(t, s3.ID, 3*time.Minute))

	zone := harness.UniqueName("e2e-glue")
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "P": prefix})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-glue"), "glue", map[string]any{
		"credentials": creds,
		"tags":        []string{"e2e"},
		"zone":        zone,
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

	// Emptied: delete daily_revenue, the only table e2e_marts gave. Lake Formation leaves out what a login may not see without an error, so an empty database may be one it lost the right to, and Marmot keeps the table and says so.
	py(t, "fixture/remove.py", prefix)
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	harness.AssertEmptiedKept(t, third)
	harness.AssertCatalog(t, c, want)

	// Removal: delete one of the two jobs; its asset goes.
	py(t, "fixture/remove_job.py", prefix)
	gone := "mrn://asset/job/glue@" + zone + "/e2e-cleanup"
	fourth := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if fourth.AssetsDeleted != 1 {
		t.Errorf("run after deleting a job deleted %d assets, want 1", fourth.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	if t.Failed() {
		return
	}

	// Last, because starting a crawl changes the crawler's state and last crawl in the catalog.
	testTools(t, endpoint, creds)
}
