//go:build e2e

// Package gitbook runs the gitbook plugin through Marmot against a WireMock fake of the GitBook REST API, built from GitBook's published OpenAPI description and reached through the stack's fail-closed HTTPS proxy because the plugin has no base-URL setting. It checks what lands against expected.json, including the REFERENCES edge a Git-synced space draws to its GitHub repository, that one page carries the Markdown made from its GitBook document, that no email, share-link token, photo or service account from the fixture reaches the catalog, that a second run changes nothing, that a run with GitBook unreachable withdraws nothing and that a page the space stops listing is removed.
package gitbook

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-gitbook")

var fx = harness.NewFixture("gitbook")

const host = "api.gitbook.com"

// traps are values the fixture puts in member records, published addresses and a page's user mention; none may reach the catalog.
var traps = []string{"ada@e2e-private.example", "grace@e2e-private.example", "E2E-TRAP-SHARE-TOKEN", "e2etrapuser", "photos.e2e.example", "CI bot"}

func TestGitBook(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-gitbook"), "gitbook", map[string]any{
		"token": "e2e-gitbook-token", "include_members": true, "zone": zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	// Comments, change requests, permissions and Git Sync installations have no mapping, so a call to any of them fails here.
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

	// Four document pages carry text; the group page has none.
	if first.DocumentationAdded != 4 {
		t.Errorf("first run added documentation to %d assets, want 4", first.DocumentationAdded)
	}
	setup := "mrn://asset/page/gitbook@" + zone + "/e2esp1.e2ep2"
	assertSetupText(t, c, setup)
	group := "mrn://asset/page/gitbook@" + zone + "/e2esp1.e2eg1"
	if r := c.Do(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(group), nil); r.Status != http.StatusNotFound {
		t.Errorf("%s has documentation (status %d), want none: %s", group, r.Status, r.Body)
	}
	assertNoTraps(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 || again.DocumentationAdded != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d, documentation added %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated, again.DocumentationAdded)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)
	assertSetupText(t, c, setup)

	// Source down: with GitBook unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, host))

	// Removal: Handbook's page tree stops listing Setup; its asset goes with its CONTAINS edge and the REFERENCES from Escalation.
	px.Load(t, fx.Path("fixture/remove"), nil)
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a page disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(setup), setup)
	px.RequireAllMatched(t, host)
}

// assertSetupText reads the documentation Marmot stored for the Setup page and checks it is the Markdown made from its GitBook document.
func assertSetupText(t *testing.T, c *harness.Client, mrn string) {
	t.Helper()
	var docs []struct {
		Source  string `json:"source"`
		Content string `json:"content"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(mrn), nil, http.StatusOK, &docs)
	if len(docs) != 1 {
		t.Fatalf("%s has %d documents, want 1: %+v", mrn, len(docs), docs)
	}
	if !strings.HasPrefix(docs[0].Source, "run:") {
		t.Errorf("%s's document has source %q, want a pipeline run's source", mrn, docs[0].Source)
	}
	if docs[0].Content != "Install the toolchain with `make setup`.\n" {
		t.Errorf("%s's document is %q, want the Markdown of its GitBook document", mrn, docs[0].Content)
	}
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
				t.Errorf("asset %s carries %q, which the plugin must never catalogue", a.MRN, trap)
			}
		}
	}
}
