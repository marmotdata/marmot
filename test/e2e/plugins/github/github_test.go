//go:build e2e

// Package github runs the github plugin through Marmot against a WireMock fake of the GitHub REST and GraphQL APIs, reached at its default https://api.github.com through the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, then that a second run changes nothing, that tools and triggers work over the plugin protocol with fixture/toolcall, and that a closed issue is removed.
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

// TestGitHubGraphQLRateLimit answers the first GraphQL query the way GitHub reports a primary rate limit on its GraphQL API: HTTP 200 with a RATE_LIMITED error, x-ratelimit-remaining 0 and x-ratelimit-reset a moment ahead (https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api: "the response status will still be 200 ... You should not retry your request until after the time specified by the x-ratelimit-reset header"). The same query succeeds after that, so a plugin that waits for the reset and asks again catalogues exactly what TestGitHub does, calling only the endpoints the fake serves.
func TestGitHubGraphQLRateLimit(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	z := harness.UniqueName("e2e-github-rl")
	px.Load(t, fx.Path("fixture/mappings"), nil)
	px.Load(t, fx.Path("fixture/ratelimit"), map[string]string{"RUN": z})
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": z})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-github-rl"), "github", map[string]any{
		"owner": "e2e-org", "token": "ghp_e2eToken0000000000000000000000000000", "include_codeowners": true, "branches": "all", "zone": z, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, run)
	px.RequireAllMatched(t, host)
	harness.AssertRunAssets(t, c, run, want)
	harness.AssertCatalog(t, c, want)
}
