//go:build e2e

// Package box runs the box plugin through Marmot against a WireMock fake of the Box Platform API and Box's content host, reached at their fixed hosts through the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, that one document carries the text Box extracted from it, and that nothing the fake sends about people, sharing or comments reaches the catalog. Then a second run changes nothing, a run with Box down changes nothing and a document the folder stops listing is removed.
package box

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-box")

var fx = harness.NewFixture("box")

const (
	apiHost     = "api.box.com"
	contentHost = "dl.boxcloud.com"
	// accountHost is where a person's browser goes to connect a pipeline to Box. The plugin itself never calls it.
	accountHost = "account.box.com"
)

// traps are values the fake sends that must never reach the catalog: an owner's and a collaborator's login, a collaborating person, a shared link URL, a comment and a global property.
var traps = []string{"ana.lopez@example.com", "ben.ode@example.com", "dana.private@example.com", "Dana Private", "https://app.box.com/s/e2etrapsharedlink01", "Please do not catalogue this comment", "Invited Group"}

func TestBox(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-box"), "box", map[string]any{
		"client_id": "e2e-client-id", "client_secret": "e2e-client-secret", "enterprise_id": "7654321",
		"folders": []string{"100"},
		"zone":    zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, apiHost, contentHost, accountHost)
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

	// One document carries text: policy.docx, whose extracted text the fake serves on the content host. ledger.csv is not a type whose text is kept, and Box has not made acme-msa.pdf's text yet.
	if first.DocumentationAdded != 1 {
		t.Errorf("first run added documentation to %d assets, want 1", first.DocumentationAdded)
	}
	policy := "mrn://asset/document/box@" + zone + "/300"
	assertPolicyText(t, c, policy)
	for _, mrn := range []string{"mrn://asset/document/box@" + zone + "/301", "mrn://asset/document/box@" + zone + "/400"} {
		if r := c.Do(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(mrn), nil); r.Status != http.StatusNotFound {
			t.Errorf("%s has documentation (status %d), want none: %s", mrn, r.Status, r.Body)
		}
	}

	// Privacy: no trap appears in any asset.
	for _, a := range want.Assets {
		raw := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+c.Resolve(t, a.MRN), nil).Body)
		for _, trap := range traps {
			if strings.Contains(raw, trap) {
				t.Errorf("%s holds %q, which the plugin must never catalogue", a.MRN, trap)
			}
		}
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 || again.DocumentationAdded != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d, documentation added %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated, again.DocumentationAdded)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	assertPolicyText(t, c, policy)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with Box unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, apiHost))

	// Removal: the Contracts folder stops listing acme-msa.pdf; its asset and its CONTAINS and DEPENDS_ON edges go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	gone := "mrn://asset/document/box@" + zone + "/400"
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a document disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	assertPolicyText(t, c, policy)
	px.RequireAllMatched(t, apiHost, contentHost, accountHost)
}

// assertPolicyText checks that policy.docx carries the text Box extracted from it, stored once under the pipeline run's source.
func assertPolicyText(t *testing.T, c *harness.Client, mrn string) {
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
	if !strings.Contains(docs[0].Content, "Claims over 500 need approval from a manager.") {
		t.Errorf("%s's document is %q, want the text Box extracted from policy.docx", mrn, docs[0].Content)
	}
}
