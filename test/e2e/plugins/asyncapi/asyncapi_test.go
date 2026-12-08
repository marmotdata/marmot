//go:build e2e

// Package asyncapi runs the asyncapi plugin through Marmot over a copy of the checked-in specs in fixture/specs and checks what lands against expected.json, then that a second run changes nothing and that deleting one spec removes its service, its channel and their edge.
package asyncapi

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-asyncapi")

// run prefixes the Kafka topic name: the spec cannot give a broker asset a zone, so it lands in the default zone and needs a name no other run uses.
var run = fmt.Sprint(time.Now().UnixNano())

var fx = harness.NewFixture("asyncapi")

// workDir makes a directory this run owns under the stack's files directory, the one path stack.sh lists in plugins.allowed_file_paths, because Marmot refuses plugin file settings outside it.
func workDir(t *testing.T) string {
	t.Helper()
	root := filepath.Join(filepath.Dir(harness.EnvPath()), "files")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("%s the stack has no files directory for plugins to read (%v)", harness.InfraPrefix, err)
	}
	dir, err := os.MkdirTemp(root, "asyncapi-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// writeSpec copies one fixture file into dir with ${RUN} replaced.
func writeSpec(t *testing.T, src, dst string) {
	t.Helper()
	b := fx.File(t, src)
	// A plain replace, not os.Expand, because the specs use $ref.
	out := strings.ReplaceAll(string(b), "${RUN}", run)
	if err := os.WriteFile(dst, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAsyncAPI(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)

	dir := workDir(t)
	entries, err := os.ReadDir(fx.Path("fixture/specs"))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		writeSpec(t, filepath.Join("fixture/specs", e.Name()), filepath.Join(dir, e.Name()))
	}
	if harness.Breaking() {
		writeSpec(t, "fixture/break-orders-events.yaml", filepath.Join(dir, "orders-events.yaml"))
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "RUN": run})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-asyncapi"), "asyncapi", map[string]any{
		"spec_path": dir, "zone": zone, "tags": []string{"e2e"}, "environment": "staging",
		"discover_services": true, "discover_channels": true, "discover_messages": true,
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	harness.AssertRunAssets(t, c, first, want)
	// expected.json gives the first run's counters (P2-13): both are required and checked.
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("expected.json must give run.assets_created and run.lineage_created")
	}
	if first.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
	}
	if first.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
	}
	harness.AssertCatalog(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.HideFile(dir))

	// Removal: delete the inventory spec; its service and channel go, and with them the edge between them.
	if err := os.Remove(filepath.Join(dir, "inventory.yaml")); err != nil {
		t.Fatal(err)
	}
	gone := []string{
		"mrn://asset/service/asyncapi@" + zone + "/inventory-e2e",
		"mrn://asset/channel/asyncapi@" + zone + "/inventory-e2e.stock-changed",
	}
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != len(gone) {
		t.Errorf("run after deleting a spec deleted %d assets, want %d", third.AssetsDeleted, len(gone))
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
}
