//go:build e2e

// Package kafkaconnect tests the kafkaconnect plugin: it starts a Kafka broker and a Connect worker, creates the connectors in fixture/connectors, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting a connector removes its pipeline, its task and the topic's record of it. Last it runs the tools and the task_failed trigger against the worker (tools_test.go).
package kafkaconnect

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets; kafkaZone is the zone the broker's host hint resolves to.
var (
	zone      = harness.UniqueName("e2e-kconnect")
	kafkaZone = harness.UniqueName("e2e-kconnect-kafka")
)

var fx = harness.NewFixture("kafkaconnect")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// connect calls the Connect REST API and returns the status and body.
func connect(t *testing.T, base, method, path string, body []byte) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, base+path, bytes.NewReader(body))
	if err != nil {
		t.Fatalf("building %s %s: %v", method, path, err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, raw
}

func putConnector(t *testing.T, base, name, file string) {
	t.Helper()
	status, body := connect(t, base, http.MethodPut, "/connectors/"+url.PathEscape(name)+"/config", fx.File(t, file))
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("creating connector %s: status %d: %s", name, status, body)
	}
}

// waitRunning waits until exactly the named connectors exist and they and all their tasks are RUNNING. It waits on the fixture, never on an assertion.
func waitRunning(t *testing.T, base string, names ...string) {
	t.Helper()
	sort.Strings(names)
	deadline := time.Now().Add(2 * time.Minute)
	last := ""
	for time.Now().Before(deadline) {
		status, body := connect(t, base, http.MethodGet, "/connectors?expand=status", nil)
		last = string(body)
		var out map[string]struct {
			Status struct {
				Connector struct {
					State string `json:"state"`
				} `json:"connector"`
				Tasks []struct {
					State string `json:"state"`
				} `json:"tasks"`
			} `json:"status"`
		}
		if status == http.StatusOK && json.Unmarshal(body, &out) == nil && len(out) == len(names) {
			ready := true
			for _, n := range names {
				s, ok := out[n]
				if !ok || s.Status.Connector.State != "RUNNING" || len(s.Status.Tasks) == 0 {
					ready = false
					break
				}
				for _, task := range s.Status.Tasks {
					if task.State != "RUNNING" {
						ready = false
					}
				}
			}
			if ready {
				return
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("connectors %v not all RUNNING within 2m: %s", names, last)
}

func TestKafkaConnect(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	base := "http://127.0.0.1:" + fx.Port(t, "connect", 8083)
	files, err := filepath.Glob(fx.Path("fixture/connectors/*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no connector files: %v", err)
	}
	var names []string
	for _, f := range files {
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		names = append(names, name)
		putConnector(t, base, name, filepath.Join("fixture/connectors", filepath.Base(f)))
	}
	if harness.Breaking() {
		putConnector(t, base, "file-source-orders", "fixture/break.json")
	}
	waitRunning(t, base, names...)

	// The connectors know their broker only as kafka:9092, so pin that address to a zone the way web/docs/docs/MRNs/zones.md describes.
	c.JSON(t, http.MethodPut, "/api/v1/zone-bindings", map[string]any{"provider": "kafka", "host": "kafka:9092", "zone": kafkaZone}, http.StatusOK, nil)
	t.Cleanup(func() {
		c.Do(t, http.MethodDelete, "/api/v1/zone-bindings"+harness.Q("provider", "kafka", "host", "kafka:9092"), nil)
	})

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "KAFKA_ZONE": kafkaZone, "CONNECT_URL": base})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-kafkaconnect"), "kafkaconnect", map[string]any{
		"host":              base,
		"bootstrap_servers": "kafka:9092",
		"zone":              zone,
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

	// Removal: delete the sink; its pipeline and task go with their edges, and the topic no longer lists it as a consumer.
	if status, body := connect(t, base, http.MethodDelete, "/connectors/file-sink-orders", nil); status != http.StatusNoContent {
		t.Fatalf("deleting connector: status %d: %s", status, body)
	}
	waitRunning(t, base, "file-source-events", "file-source-orders")
	sinkPipeline := "mrn://asset/pipeline/kafka-connect@" + zone + "/file-sink-orders"
	sinkTask := "mrn://asset/task/kafka-connect@" + zone + "/file-sink-orders.task-0"
	after := want.Without(sinkPipeline, sinkTask)
	ordersTopic := "mrn://asset/topic/kafka@" + kafkaZone + "/e2e.orders"
	found := false
	for i := range after.Assets {
		if after.Assets[i].MRN == ordersTopic {
			md := map[string]any{}
			for k, v := range after.Assets[i].Metadata {
				if k != "consumers" {
					md[k] = v
				}
			}
			after.Assets[i].Metadata = md
			found = true
		}
	}
	if !found {
		t.Fatalf("expected.json has no %s", ordersTopic)
	}
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 2 {
		t.Errorf("run after deleting a connector deleted %d assets, want 2", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, after, sinkPipeline, sinkTask)
	if t.Failed() {
		return
	}

	// Tools and the task_failed trigger, over the plugin protocol (tools_test.go).
	testTools(t, base)
}
