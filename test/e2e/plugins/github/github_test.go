//go:build e2e

// Package github runs the github plugin through Marmot against a WireMock fake of the GitHub REST and GraphQL APIs, reached at its default https://api.github.com through the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, then that a second run changes nothing and that a closed issue is removed.
package github

import (
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-github")

var fx = harness.NewFixture("github")

const host = "api.github.com"

func TestGitHub(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-github"), "github", map[string]any{
		"owner": "e2e-org", "token": "ghp_e2eToken0000000000000000000000000000", "include_codeowners": true, "branches": "all", "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, host)
	harness.AssertRunAssets(t, c, first, want)
	if want.Run != nil {
		if want.Run.AssetsCreated != nil && first.AssetsCreated != *want.Run.AssetsCreated {
			t.Errorf("first run created %d assets, want %d", first.AssetsCreated, *want.Run.AssetsCreated)
		}
		if want.Run.LineageCreated != nil && first.LineageCreated != *want.Run.LineageCreated {
			t.Errorf("first run created %d lineage edges, want %d", first.LineageCreated, *want.Run.LineageCreated)
		}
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
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the source unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: issue 9 is closed, so it leaves the open issues; its asset and its CONTAINS edge go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/issue/github@" + zone + "/e2e-org.catalog.9"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after an issue was closed deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	px.RequireAllMatched(t, host)
}
