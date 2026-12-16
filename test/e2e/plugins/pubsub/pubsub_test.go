//go:build e2e

// Package pubsub tests the pubsub plugin against the Pub/Sub emulator: it seeds topics, subscriptions and an Avro schema through the emulator's REST API from fixture/seed.json, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting a topic removes its asset.
package pubsub

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-pubsub")

var fx = harness.NewFixture("pubsub")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// apply sends each request in a fixture file to the emulator and fails on any non-2xx answer.
func apply(t *testing.T, base, file string) {
	t.Helper()
	var reqs []struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Body   json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(fx.File(t, file), &reqs); err != nil {
		t.Fatalf("decoding %s: %v", file, err)
	}
	for _, r := range reqs {
		var body io.Reader
		if r.Body != nil {
			body = bytes.NewReader(r.Body)
		}
		req, err := http.NewRequest(r.Method, base+r.Path, body)
		if err != nil {
			t.Fatalf("%s %s: %v", r.Method, r.Path, err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", r.Method, r.Path, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode/100 != 2 {
			t.Fatalf("%s %s: status %d: %s", r.Method, r.Path, resp.StatusCode, raw)
		}
	}
}

func TestPubSub(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	host := "127.0.0.1:" + fx.Port(t, "pubsub", 8085)
	apply(t, "http://"+host, "fixture/seed.json")
	if harness.Breaking() {
		apply(t, "http://"+host, "fixture/break.json")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	// The assets the subscriptions deliver to, as the bigquery and gcs plugins would catalogue them, so the PRODUCES edges are written and asserted.
	for _, a := range [][3]string{{"Table", "BigQuery", "e2e-project.pubsub_sink.orders"}, {"Bucket", "GCS", "e2e-pubsub-archive"}} {
		var out struct {
			ID string `json:"id"`
		}
		mrn := "mrn://asset/" + strings.ToLower(a[0]) + "/" + strings.ToLower(a[1]) + "/" + a[2]
		c.JSON(t, http.MethodPost, "/api/v1/assets/", map[string]any{"name": a[2], "mrn": mrn, "type": a[0], "providers": []string{a[1]}}, http.StatusCreated, &out)
		t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+out.ID, nil) })
	}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-pubsub"), "pubsub", map[string]any{
		"project_id": "e2e-project", "emulator_host": host, "zone": zone,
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

	// A source-down run left going by the step's timeout (the known issuepubsub) must end before the removal step, or it does the removal itself.
	waitIdle(t, c, p.ID, 11*time.Minute)

	// Removal: delete a topic with no subscriptions; its asset goes.
	apply(t, "http://"+host, "fixture/remove.json")
	gone := "mrn://asset/topic/googlepubsub@" + zone + "/audit"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a topic deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// waitIdle waits until no run of the pipeline is still going. A source-down run that outlived the step's timeout keeps retrying until the plugin's own deadline and then finishes, so without this wait it can do the removal step's deletions itself and the removal run counts none. It waits on Marmot's job, never on an assertion.
func waitIdle(t *testing.T, c *harness.Client, pipelineID string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var out struct {
			Runs []harness.JobRun `json:"runs"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/ingestion/runs?schedule_id="+pipelineID+"&limit=50", nil, http.StatusOK, &out)
		busy := 0
		for i := range out.Runs {
			if !out.Runs[i].Done() {
				busy++
			}
		}
		if busy == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pipeline %s still has %d run(s) going after %s", pipelineID, busy, timeout)
		}
		time.Sleep(2 * time.Second)
	}
}
