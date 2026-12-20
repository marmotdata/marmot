//go:build e2e

// Package servicebus tests the servicebus plugin against the Service Bus emulator: the emulator starts with the queues, topics, subscriptions and rules fixture/Config.json defines, the plugin reads them through a connection string from the emulator's management endpoint as a pipeline run in Marmot, and what lands is checked against expected.json. A second run changes nothing, an unreachable namespace fails the run and withdraws nothing, and a subscription deleted from the emulator is withdrawn.
package servicebus

import (
	"io"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// namespace is the emulator's preset namespace, which its config cannot rename. sasKey is the emulator's published development key, which works only against the emulator.
const (
	namespace = "sbemulatorns"
	sasKey    = "SAS_KEY_VALUE"
)

// zone is unique per test run, so runs against a reused Marmot never see each other's assets.
var zone = harness.UniqueName("e2e-servicebus")

var fx = harness.NewFixture("servicebus")

func TestMain(m *testing.M) {
	// The break step starts the emulator with fixture/break.json, where orders allows five deliveries, not three.
	if harness.Breaking() {
		_ = os.Setenv("E2E_SERVICEBUS_CONFIG", "./fixture/break.json")
	}
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

func TestServiceBus(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)

	host := "127.0.0.1:" + fx.Port(t, "emulator", 5300)
	cs := "Endpoint=sb://" + host + ";SharedAccessKeyName=RootManageSharedAccessKey;SharedAccessKey=" + sasKey + ";UseDevelopmentEmulator=true;"
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-servicebus"), "servicebus", map[string]any{
		"connection_string": cs, "namespace": namespace, "zone": zone,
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

	// Removal: the audit subscription, deleted from the emulator through its management endpoint, is withdrawn with its edge.
	deleteEntity(t, host, "events/Subscriptions/audit")
	gone := "mrn://asset/subscription/azure-service-bus@" + zone + "/sbemulatorns.events.audit"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after deleting a subscription deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
}

// deleteEntity deletes a queue, topic or subscription from the emulator. The emulator asks for a signature but does not check it.
func deleteEntity(t *testing.T, host, path string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodDelete, "http://"+host+"/"+path+"?api-version=2021-05", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "SharedAccessSignature sr=x&sig=x&se=9999999999&skn=RootManageSharedAccessKey")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("deleting %s: %v", path, err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("deleting %s: %s: %s", path, resp.Status, body)
	}
}
