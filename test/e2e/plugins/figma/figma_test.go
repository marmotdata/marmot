//go:build e2e

// Package figma runs the figma plugin through Marmot against a WireMock fake of the Figma REST API, built from Figma's published OpenAPI description and reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, including the REFERENCES edge a GitHub dev resource draws, that no comment text, user handle or email from the fixture reaches the catalog, that a second run changes nothing, that a run with Figma unreachable withdraws nothing and that a file Figma stops listing is removed with its style.
package figma

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-figma")

var fx = harness.NewFixture("figma")

const host = "api.figma.com"

// traps are values the fixture puts in user objects, comments and version history; none may reach the catalog.
var traps = []string{"e2e-trap-handle", "e2e-trap@private.example", "E2E-TRAP-COMMENT"}

func TestFigma(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-figma"), "figma", map[string]any{
		"token": "e2e-figma-token", "teams": []string{"1001"}, "include_variables": true, "zone": zone, "tags": []string{"e2e"},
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
	assertNoTraps(t, c, want)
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

	// Source down: with Figma unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Old icons leaves Marketing site's file list; it goes with the style it published.
	px.Load(t, fx.Path("fixture/remove"), nil)
	file := "mrn://asset/file/figma@" + zone + "/legacy3"
	style := "mrn://asset/style/figma@" + zone + "/5e3f00aa11bb22cc33dd44ee55ff66778899aabb"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 2 {
		t.Errorf("run after a file disappeared deleted %d assets, want 2", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(file, style), file, style)
	px.RequireAllMatched(t, host)

	// Limits: Design system becomes invite-only, so it goes with its file and what that published.
	px.Load(t, fx.Path("fixture/limit"), nil)
	gone := []string{
		file, style,
		"mrn://asset/project/figma@" + zone + "/2001",
		"mrn://asset/file/figma@" + zone + "/libcore1",
		"mrn://asset/component-set/figma@" + zone + "/c0ffee11223344556677889900aabbccddeeff00",
		"mrn://asset/component/figma@" + zone + "/4f1e2d3c4b5a69788796a5b4c3d2e1f0a9b8c7d6",
		"mrn://asset/component/figma@" + zone + "/a0b1c2d3e4f5061728394a5b6c7d8e9f00112233",
		"mrn://asset/style/figma@" + zone + "/5e1f00aa11bb22cc33dd44ee55ff66778899aabb",
		"mrn://asset/style/figma@" + zone + "/5e2f00aa11bb22cc33dd44ee55ff66778899aabb",
		"mrn://asset/variable-collection/figma@" + zone + "/vc9a8b7c6d5e4f3a2b1c0d9e8f7a6b5c4d3e2f1a0",
	}
	fourth := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, fourth)
	if want := len(gone) - 2; fourth.AssetsDeleted != want {
		t.Errorf("run after a project became invite-only deleted %d assets, want %d", fourth.AssetsDeleted, want)
	}
	harness.AssertCatalog(t, c, want.Without(gone...), gone...)
	px.RequireAllMatched(t, host)
}

// assertNoTraps reads every expected asset as Marmot serves it and fails on any trap value.
func assertNoTraps(t *testing.T, c *harness.Client, want *harness.Expected) {
	t.Helper()
	for _, a := range want.Assets {
		id := c.Resolve(t, a.MRN)
		if id == "" {
			continue
		}
		r := c.Do(t, http.MethodGet, "/api/v1/assets/"+id, nil)
		if r.Status != http.StatusOK {
			t.Fatalf("reading asset %s: status %d", a.MRN, r.Status)
		}
		for _, trap := range traps {
			if strings.Contains(string(r.Body), trap) {
				t.Errorf("asset %s carries %q, which the plugin must never read", a.MRN, trap)
			}
		}
	}
}
