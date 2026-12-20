//go:build e2e

// Package eventhubs tests the eventhubs plugin against the Event Hubs emulator: the emulator starts with the event hubs fixture/Config.json defines, the plugin reads them through a connection string as a pipeline run in Marmot, and what lands is checked against expected.json. A second run changes nothing, an unreachable namespace fails the run and withdraws nothing, and an event hub dropped from the pipeline's list is withdrawn.
package eventhubs

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// namespace is the emulator's preset namespace, which its config cannot rename. sasKey is the emulator's published development key, which works only against the emulator.
const (
	namespace = "emulatorNs1"
	sasKey    = "SAS_KEY_VALUE"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-eventhubs")

var fx = harness.NewFixture("eventhubs")

func TestMain(m *testing.M) {
	// The break step starts the emulator with fixture/break.json, where orders has two partitions, not four.
	if harness.Breaking() {
		_ = os.Setenv("E2E_EVENTHUBS_CONFIG", "./fixture/break.json")
	}
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func TestEventHubs(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	cs := "Endpoint=sb://127.0.0.1:" + fx.Port(t, "emulator", 5672) + ";SharedAccessKeyName=RootManageSharedAccessKey;SharedAccessKey=" + sasKey + ";UseDevelopmentEmulator=true;"
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-eventhubs"), "eventhubs", map[string]any{
		"connection_string": cs, "namespace": namespace, "event_hubs": []any{"orders", "clicks.v1", "audit"}, "zone": zone,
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

	// Second run over the same emulator: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the namespace unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: an event hub dropped from the pipeline's list is withdrawn with its edge.
	var remove map[string]any
	if err := json.Unmarshal(fx.File(t, "fixture/remove.json"), &remove); err != nil {
		t.Fatalf("decoding fixture/remove.json: %v", err)
	}
	restore := c.RepointPipeline(t, p, func(config map[string]any) { config["event_hubs"] = remove["event_hubs"] })
	t.Cleanup(restore)
	gone := "mrn://asset/event-hub/azure-event-hubs@" + zone + "/emulatorns1.audit"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after dropping an event hub deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}
