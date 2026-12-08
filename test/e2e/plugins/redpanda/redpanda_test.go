//go:build e2e

// Package redpanda tests the redpanda plugin: it seeds topics into a real Redpanda broker and schemas into its built-in Schema Registry, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting a topic removes its asset.
package redpanda

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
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
var zone = harness.UniqueName("e2e-redpanda")

var fx = harness.NewFixture("redpanda")

func TestMain(m *testing.M) {
	// P2-19: the broker advertises the host port it is published on, so the test picks a free one for compose.yml instead of a fixed port two stacks would share.
	if os.Getenv("E2E_REDPANDA_PORT") == "" {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			panic(err)
		}
		os.Setenv("E2E_REDPANDA_PORT", strconv.Itoa(l.Addr().(*net.TCPAddr).Port))
		l.Close()
	}
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func script(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "redpanda", fx.File(t, file), "sh", "-s")
}

type schemaFixture struct {
	Subject string          `json:"subject"`
	Body    json.RawMessage `json:"body"`
}

func registerSchemas(t *testing.T, registry string) []schemaFixture {
	t.Helper()
	var schemas []schemaFixture
	if err := json.Unmarshal(fx.File(t, "fixture/schemas.json"), &schemas); err != nil {
		t.Fatalf("decoding schemas.json: %v", err)
	}
	for _, s := range schemas {
		resp, err := http.Post(registry+"/subjects/"+url.PathEscape(s.Subject)+"/versions", "application/vnd.schemaregistry.v1+json", bytes.NewReader(s.Body))
		if err != nil {
			t.Fatalf("registering %s: %v", s.Subject, err)
		}
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("registering %s: status %d: %s", s.Subject, resp.StatusCode, raw)
		}
	}
	return schemas
}

// waitTopicGone waits for a deleted topic to leave the broker's topic list. It waits on the fixture, never on an assertion.
func waitTopicGone(t *testing.T, topic string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		out := fx.Exec(t, "redpanda", nil, "rpk", "-X", "brokers=127.0.0.1:9092", "topic", "list")
		found := false
		for _, line := range strings.Split(out, "\n") {
			if f := strings.Fields(line); len(f) > 0 && f[0] == topic {
				found = true
			}
		}
		if !found {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("topic %s still listed 60s after deletion", topic)
		}
		time.Sleep(time.Second)
	}
}

func TestRedpanda(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	script(t, "fixture/seed.sh")
	registry := "http://127.0.0.1:" + fx.Port(t, "redpanda", 8081)
	schemas := registerSchemas(t, registry)
	if harness.Breaking() {
		script(t, "fixture/break.sh")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})
	p := c.CreatePipeline(t, harness.UniqueName("e2e-redpanda"), "redpanda", map[string]any{
		"bootstrap_servers": "127.0.0.1:" + fx.Port(t, "redpanda", 9094),
		"tls":               map[string]any{"enabled": false},
		"schema_registry":   map[string]any{"enabled": true, "url": registry},
		"zone":              zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets and fields, and each topic's schema holds its subjects' schema text.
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
	for _, s := range schemas {
		topic := s.Subject[:strings.LastIndex(s.Subject, "-")]
		var body struct {
			Schema string `json:"schema"`
		}
		_ = json.Unmarshal(s.Body, &body)
		a := c.AssetByMRN(t, "mrn://asset/topic/kafka@"+zone+"/"+topic)
		if a != nil && a.Schema[s.Subject] != body.Schema {
			t.Errorf("topic %s: schema[%s] = %q, want %q", topic, s.Subject, a.Schema[s.Subject], body.Schema)
		}
	}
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

	// Removal: delete one topic; its asset goes.
	script(t, "fixture/remove.sh")
	waitTopicGone(t, "customers")
	gone := "mrn://asset/topic/kafka@" + zone + "/customers"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a topic deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
