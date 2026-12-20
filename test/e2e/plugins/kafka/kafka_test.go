//go:build e2e

// Package kafka tests the kafka plugin: it seeds topics into a single-node KRaft Kafka from fixture/seed.sh, runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, then checks a second run changes nothing and that deleting a topic removes its asset.
package kafka

import (
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
	"github.com/marmotdata/marmot/test/e2e/plugins/kafka/tooltest"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-kafka")

var fx = harness.NewFixture("kafka")

func TestMain(m *testing.M) {
	// P2-19: the broker advertises the host port it is published on, so the test picks a free one for compose.yml instead of a fixed port two stacks would share.
	if os.Getenv("E2E_KAFKA_PORT") == "" {
		os.Setenv("E2E_KAFKA_PORT", freePort())
	}
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// freePort is a port nothing listens on now, for the broker's published and advertised listener.
func freePort() string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	defer l.Close()
	return strconv.Itoa(l.Addr().(*net.TCPAddr).Port)
}

// broker is the broker's address on this machine, read from the published port.
func broker(t *testing.T) string {
	return "127.0.0.1:" + fx.Port(t, "kafka", 9094)
}

func script(t *testing.T, file string) {
	t.Helper()
	fx.Exec(t, "kafka", fx.File(t, file), "sh", "-s")
}

// waitTopicGone waits for a deleted topic to leave the broker's topic list, because Kafka deletes topics asynchronously. It waits on the fixture, never on an assertion.
func waitTopicGone(t *testing.T, topic string) {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	for {
		out := fx.Exec(t, "kafka", nil, "/opt/kafka/bin/kafka-topics.sh", "--bootstrap-server", "127.0.0.1:9092", "--list")
		found := false
		for _, line := range strings.Split(out, "\n") {
			if strings.TrimSpace(line) == topic {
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

func TestKafka(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	script(t, "fixture/seed.sh")
	if harness.Breaking() {
		script(t, "fixture/break.sh")
	}

	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-kafka"), "kafka", map[string]any{
		"bootstrap_servers": broker(t),
		"tls":               map[string]any{"enabled": false},
		"tags":              []string{"e2e", "partitions-${partition_count}"},
		"zone":              zone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets and fields.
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

	// Removal: delete one topic; its asset goes.
	script(t, "fixture/remove.sh")
	waitTopicGone(t, "payments.v1")
	gone := "mrn://asset/topic/kafka@" + zone + "/payments.v1"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a topic deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// TestKafkaIncludeFlagsOff checks include_partition_info and include_topic_config, which the config spec documents as switches: with both false a topic's metadata is only its name.
func TestKafkaIncludeFlagsOff(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	script(t, "fixture/seed.sh")

	flagsZone := harness.UniqueName("e2e-kafka-flags")
	full := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": flagsZone})
	want := &harness.Expected{Plugin: full.Plugin}
	for _, a := range full.Assets {
		a.Metadata = map[string]any{"topic_name": a.Metadata["topic_name"]}
		a.Tags = []string{}
		want.Assets = append(want.Assets, a)
	}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-kafka-flags"), "kafka", map[string]any{
		"bootstrap_servers":      broker(t),
		"tls":                    map[string]any{"enabled": false},
		"include_partition_info": false,
		"include_topic_config":   false,
		"zone":                   flagsZone,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	harness.AssertCatalog(t, c, want)
}

// TestKafkaTools runs last: it changes the retention and partition count of orders, which the discovery tests expect as seeded. See package tooltest for what it checks.
func TestKafkaTools(t *testing.T) {
	harness.RequireLocal(t, harness.NewClient(t).T)
	fx.Up(t)
	script(t, "fixture/seed.sh")
	script(t, "fixture/tools.sh")
	kafkaCLI := func(t *testing.T, tool string, args ...string) string {
		return fx.Exec(t, "kafka", nil, append([]string{"/opt/kafka/bin/" + tool, "--bootstrap-server", "127.0.0.1:9092"}, args...)...)
	}
	tooltest.Run(t, tooltest.Env{
		PluginDir:   fx.Path("../../../../plugins/kafka"),
		ToolcallDir: fx.Path("fixture/toolcall"),
		Config:      map[string]any{"bootstrap_servers": broker(t), "tls": map[string]any{"enabled": false}},
		Topic:       "orders",
		Partitions:  3,
		Group:       "e2e-billing",
		Lag:         30,
		Retention: func(t *testing.T) string {
			out := kafkaCLI(t, "kafka-configs.sh", "--describe", "--entity-type", "topics", "--entity-name", "orders")
			return field(t, out, "retention.ms=", " ")
		},
		PartitionCount: func(t *testing.T) int {
			out := kafkaCLI(t, "kafka-topics.sh", "--describe", "--topic", "orders")
			n, err := strconv.Atoi(field(t, out, "PartitionCount: ", "\t"))
			if err != nil {
				t.Fatalf("reading the partition count of orders: %v\n%s", err, out)
			}
			return n
		},
	})
}

// field returns the text after the first prefix in out, up to the next sep or line end.
func field(t *testing.T, out, prefix, sep string) string {
	t.Helper()
	i := strings.Index(out, prefix)
	if i < 0 {
		t.Fatalf("no %q in:\n%s", prefix, out)
	}
	rest := out[i+len(prefix):]
	if j := strings.IndexAny(rest, sep+"\n"); j >= 0 {
		rest = rest[:j]
	}
	return strings.TrimSpace(rest)
}
