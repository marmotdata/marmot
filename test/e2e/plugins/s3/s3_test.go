//go:build e2e

// Package s3 seeds a Moto server with the buckets in fixture/seed.py, runs the s3 plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting a bucket removes its asset.
package s3

import (
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = harness.NewFixture("s3")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// seed empties Moto and loads fixture/seed.py, so each test starts from the same buckets.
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

func pluginConfig(endpoint, zone string, tagsToMetadata bool) map[string]any {
	return map[string]any{
		"credentials":      map[string]any{"id": "e2e", "secret": "e2e", "region": "us-east-1", "endpoint": endpoint},
		"tags":             []string{"e2e", "${region}"},
		"tags_to_metadata": tagsToMetadata,
		"zone":             zone,
	}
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

func TestS3(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	endpoint := seed(t)
	if harness.Breaking() {
		py(t, "fixture/break.py")
	}

	zone := harness.UniqueName("e2e-s3")
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-s3"), "s3", pluginConfig(endpoint, zone, false))
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected buckets and fields.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	checkFirstRun(t, c, run, want)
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

	// Removal: delete one bucket; its asset goes.
	py(t, "fixture/remove.py")
	gone := "mrn://asset/bucket/s3@" + zone + "/e2e-logs"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a bucket deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// TestS3TagsToMetadata runs the same fixture with tags_to_metadata on. The plugin's docs say each AWS tag becomes a tag_<key> metadata entry, so a tagged bucket must keep every other field and gain its tags; untagged e2e-site is unchanged.
func TestS3TagsToMetadata(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	endpoint := seed(t)

	zone := harness.UniqueName("e2e-s3-tags")
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	tagged := map[string]map[string]any{
		"mrn://asset/bucket/s3@" + zone + "/e2e-landing": {"tag_team": "data", "tag_env": "e2e"},
		"mrn://asset/bucket/s3@" + zone + "/e2e-logs":    {"tag_team": "platform"},
	}
	for i, a := range want.Assets {
		for k, v := range tagged[a.MRN] {
			want.Assets[i].Metadata[k] = v
		}
	}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-s3-tags"), "s3", pluginConfig(endpoint, zone, true))
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	checkFirstRun(t, c, run, want)
}
