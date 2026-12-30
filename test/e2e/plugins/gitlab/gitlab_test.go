//go:build e2e

// Package gitlab runs the gitlab plugin through Marmot against a WireMock fake of the GitLab REST API, reached at its default https://gitlab.com through the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, then that a second run changes nothing, runs the tools and triggers (tools_test.go), that a closed issue is removed and that what is private in the public group is left out, what became so later included.
package gitlab

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-gitlab")

var fx = harness.NewFixture("gitlab")

const host = "gitlab.com"

func TestGitLab(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-gitlab"), "gitlab", map[string]any{
		"token": "glpat-e2e-token", "include_codeowners": true, "branches": "all", "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host)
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

	t.Run("Tools", func(t *testing.T) { testTools(t, px) })

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: issue #5 is closed, so it leaves the open issues; its asset and its CONTAINS edge go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/issue/gitlab@" + zone + `/"gitlab.com".e2e-group.platform.api.#5`
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after an issue was closed deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host)

	// Limiting: api keeps its merge requests to its members and web is private, so merge request !3 goes, and web with its branch.
	px.Load(t, fx.Path("fixture/limit"), nil)
	at := "@" + zone + `/"gitlab.com".e2e-group.`
	limited := []string{gone, "mrn://asset/merge-request/gitlab" + at + "platform.api.!3", "mrn://asset/repository/gitlab" + at + "web", "mrn://asset/branch/gitlab" + at + "web.main"}
	fourth := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if fourth.AssetsDeleted != 3 {
		t.Errorf("run after a project and merge requests were limited deleted %d assets, want 3", fourth.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(limited...), limited...)
	px.RequireAllMatched(t, host)
}
