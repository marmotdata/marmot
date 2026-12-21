//go:build e2e

// Package dagster tests the dagster plugin against a real Dagster webserver serving the checked-in code location fixture/defs.py: two software-defined assets, an asset job and an op job with a schedule and a sensor.
package dagster

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-dagster")

var fx = harness.NewFixture("dagster")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// reload touches a marker file the code location reads and asks the webserver to reload the location, the documented way to pick up changed definitions.
func reload(t *testing.T, base, marker string) {
	t.Helper()
	fx.Exec(t, "dagster", nil, "touch", marker)
	reloadLocation(t, base)
}

// reloadLocation asks the webserver to load the code location again.
func reloadLocation(t *testing.T, base string) {
	t.Helper()
	body := []byte(`{"query":"mutation { reloadRepositoryLocation(repositoryLocationName: \"shop\") { __typename ... on WorkspaceLocationEntry { locationOrLoadError { __typename ... on PythonError { message } } } } }"}`)
	resp, err := http.Post(base+"/graphql", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("reloading the code location: %v", err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(out, []byte(`"RepositoryLocation"`)) {
		t.Fatalf("reloading the code location: %d %s", resp.StatusCode, out)
	}
}

func TestDagster(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "dagster", 3000)
	if harness.Breaking() {
		reload(t, base, "/tmp/e2e-break")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"URL": base, "ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-dagster"), "dagster", map[string]any{"host": base, "zone": zone})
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

	// Removal: cleanup_job leaves the code location, so its pipeline and both of its ops go with their edges.
	reload(t, base, "/tmp/e2e-remove")
	gone := []string{
		"mrn://asset/pipeline/dagster@" + zone + "/cleanup_job",
		"mrn://asset/task/dagster@" + zone + "/cleanup_job.list_files",
		"mrn://asset/task/dagster@" + zone + "/cleanup_job.delete_files",
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after removing cleanup_job deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}
