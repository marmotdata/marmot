//go:build e2e

// Package asana runs the asana plugin through Marmot against a WireMock fake of the Asana REST API 1.0, built from Asana's published OpenAPI description and reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, then that a second run changes nothing, that a run with Asana unreachable withdraws nothing and that a project Asana stops listing is removed with its section and task.
package asana

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-asana")

var fx = harness.NewFixture("asana")

const host = "app.asana.com"

func TestAsana(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-asana"), "asana", map[string]any{
		"token": "e2e-asana-token", "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host)
	harness.AssertRunAssets(t, c, first, want)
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

	// Source down: with Asana unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Legacy ETL leaves its team's project list; it goes with its section and task.
	px.Load(t, fx.Path("fixture/remove"), nil)
	project := "mrn://asset/project/asana@" + zone + "/3002"
	section := "mrn://asset/section/asana@" + zone + "/4004"
	task := "mrn://asset/task/asana@" + zone + "/9002"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 3 {
		t.Errorf("run after a project disappeared deleted %d assets, want 3", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(project, section, task), project, section, task)
	px.RequireAllMatched(t, host)
}
