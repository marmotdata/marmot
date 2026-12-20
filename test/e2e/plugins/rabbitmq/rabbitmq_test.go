//go:build e2e

// Package rabbitmq tests the rabbitmq plugin: a real RabbitMQ broker imports fixture/definitions.json at boot (virtual hosts, exchanges, queues, a stream, bindings, policies, a shovel and a federation upstream), the plugin runs through Marmot as a pipeline run and what lands is checked against expected.json, then a second run must change nothing, the source going down must withdraw nothing and deleting a queue must remove its asset.
package rabbitmq

import (
	"bytes"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-rabbitmq")

var fx = harness.NewFixture("rabbitmq")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// The fixture's user, from fixture/definitions.json.
const user, password = "marmot", "marmot"

// api calls the broker's management API and fails the test on an unexpected status.
func api(t *testing.T, base, method, path string, body []byte, want int) {
	t.Helper()
	req, err := http.NewRequest(method, base+"/api"+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building %s %s: %v", method, path, err)
	}
	req.SetBasicAuth(user, password)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	resp.Body.Close()
	if resp.StatusCode != want {
		t.Fatalf("%s %s answered %d, want %d", method, path, resp.StatusCode, want)
	}
}

func TestRabbitMQ(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	base := "http://127.0.0.1:" + fx.Port(t, "rabbitmq", 15672)
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	if harness.Breaking() {
		// One more queue than expected.json knows about.
		api(t, base, http.MethodPost, "/definitions", fx.File(t, "fixture/break.json"), http.StatusNoContent)
	}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-rabbitmq"), "rabbitmq", map[string]any{
		"url": base, "username": user, "password": password, "zone": zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets and fields.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertRunAssets(t, c, run, want)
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

	// Second run over the same broker: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the broker unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: delete one queue; its asset goes.
	api(t, base, http.MethodDelete, "/queues/"+url.PathEscape("/")+"/orders.shipped", nil, http.StatusNoContent)
	gone := `mrn://asset/queue/rabbitmq@` + zone + `/-."orders.shipped"`
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a queue deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
