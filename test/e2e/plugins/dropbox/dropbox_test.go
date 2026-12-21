//go:build e2e

// Package dropbox runs the dropbox plugin through Marmot against a WireMock fake of the Dropbox API v2 RPC and content hosts, reached at their fixed hosts through the stack's fail-closed HTTPS proxy and its test CA, and checks what lands against expected.json, that one document carries its text and that nothing the fake sends about people, the account or revisions reaches the catalog. Then a second run changes nothing, a run with Dropbox down changes nothing and a document the folder stops listing is removed.
package dropbox

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var zone = harness.UniqueName("e2e-dropbox")

var fx = harness.NewFixture("dropbox")

const (
	apiHost     = "api.dropboxapi.com"
	contentHost = "content.dropboxapi.com"
	// webHost is where a person's browser goes to connect a pipeline to Dropbox. The plugin itself never calls it.
	webHost = "www.dropbox.com"
)

// traps are values the fake sends that must never reach the catalog: the account's email, account and team member IDs, a member's and an invitee's email, who last changed a file, a team-only link, shared folder preview links, an unmounted folder's owner and a revision.
var traps = []string{
	"ana.lopez@example.com", "ben.ode@example.com", "invitee.private@example.com",
	"dbid:", "dbmid:", "dbtid:", "AAEufNrMPSPe0dMQijRP0N_aZtBJRm26W4Q",
	"e2eteamonly0001", "e2etrappreview", "Cara Unmounted", "e2etraprevision01", "e2etrapref",
}

func TestDropbox(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	px := harness.NewProxy(t)

	px.Load(t, fx.Path("fixture/mappings"), nil)
	if harness.Breaking() {
		px.Load(t, fx.Path("fixture/break"), nil)
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-dropbox"), "dropbox", map[string]any{
		"refresh_token": "e2e-refresh-token", "app_key": "e2e-app-key", "app_secret": "e2e-app-secret",
		"folders":         []string{"/Policies"},
		"include_members": true,
		"zone":            zone, "tags": []string{"e2e"},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	px.RequireAllMatched(t, apiHost, contentHost, webHost)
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

	// Five documents carry text: four Markdown and text files downloaded and the Paper document exported as Markdown. contract.pdf has none.
	if first.DocumentationAdded != 5 {
		t.Errorf("first run added documentation to %d assets, want 5", first.DocumentationAdded)
	}
	guide := "mrn://asset/file/dropbox@" + zone + "/3eade757469791600000000000000002"
	assertGuideText(t, c, guide)
	contract := "mrn://asset/file/dropbox@" + zone + "/3eade757469791600000000000000007"
	if r := c.Do(t, http.MethodGet, "/api/v1/assets/documentation?mrn="+url.QueryEscape(contract), nil); r.Status != http.StatusNotFound {
		t.Errorf("%s has documentation (status %d), want none: %s", contract, r.Status, r.Body)
	}

	// Privacy: no trap appears in any asset, and the plugin never asked for revisions, comments or file requests.
	for _, a := range want.Assets {
		raw := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+c.Resolve(t, a.MRN), nil).Body)
		for _, trap := range traps {
			if strings.Contains(raw, trap) {
				t.Errorf("%s holds %q, which the plugin must never catalogue", a.MRN, trap)
			}
		}
	}
	assertNeverAsked(t, px, "list_revisions", "comment", "file_requests")

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if again.AssetsCreated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 || again.DocumentationAdded != 0 {
		t.Errorf("second run was not idempotent: created %d, deleted %d, lineage created %d, documentation added %d", again.AssetsCreated, again.AssetsDeleted, again.LineageCreated, again.DocumentationAdded)
	}
	harness.AssertIdempotentRun(t, c, first, again, want)
	assertGuideText(t, c, guide)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with Dropbox unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.ProxyDown(px, apiHost))

	// Removal: the Legal folder stops listing contract.pdf; its asset and its CONTAINS edge go.
	px.Load(t, fx.Path("fixture/remove"), nil)
	third := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after a document disappeared deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(contract), contract)
	assertGuideText(t, c, guide)
	px.RequireAllMatched(t, apiHost, contentHost, webHost)
}

// assertGuideText checks that guide.md carries its downloaded text, stored once under the pipeline run's source.
func assertGuideText(t *testing.T, c *harness.Client, mrn string) {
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
	if docs[0].Content != "# Expense guide\n\nClaims over 500 need approval from a manager." {
		t.Errorf("%s's document is %q, want the text of guide.md", mrn, docs[0].Content)
	}
}

// assertNeverAsked reads the proxy's request journal and fails when the plugin called a Dropbox route whose path holds any of the given words.
func assertNeverAsked(t *testing.T, px *harness.Proxy, words ...string) {
	t.Helper()
	resp, err := http.Get(px.URL + "/__admin/requests")
	if err != nil {
		t.Fatalf("reading the proxy journal: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out struct {
		Requests []struct {
			Request struct {
				URL  string `json:"url"`
				Host string `json:"host"`
			} `json:"request"`
		} `json:"requests"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding the proxy journal: %v", err)
	}
	for _, r := range out.Requests {
		if r.Request.Host != apiHost && r.Request.Host != contentHost {
			continue
		}
		for _, w := range words {
			if strings.Contains(r.Request.URL, w) {
				t.Errorf("the plugin called %s%s, which it must never read", r.Request.Host, r.Request.URL)
			}
		}
	}
}
