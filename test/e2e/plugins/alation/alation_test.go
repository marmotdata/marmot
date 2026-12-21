//go:build e2e

// Package alation tests the alation plugin against a WireMock fake of the Alation REST APIs built from Alation's published OpenAPI files (README.md). It runs the plugin through Marmot as a pipeline run and checks what lands against expected.json, that the glossary arrives with its hierarchy, related terms and asset links, that no steward email, user ID or credential reaches Marmot, that a second run changes nothing, that an unreachable Alation leaves Marmot alone and that a document Alation stops returning loses its asset.
package alation

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

var fx = harness.NewFixture("alation")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// override posts each mapping in a fixture directory to the Alation fake's admin API; they carry a higher priority than fixture/mappings, so they replace the matching response.
func override(t *testing.T, base, dir string) {
	t.Helper()
	files, err := filepath.Glob(fx.Path(dir + "/*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no mappings in %s: %v", dir, err)
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("reading %s: %v", f, err)
		}
		resp, err := http.Post(base+"/__admin/mappings/import", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("posting %s: %v", f, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("posting %s: status %d: %s", f, resp.StatusCode, body)
		}
	}
}

// catchAllID is the id of fixture/mappings/zz-catch-all.json, the 599 answer to anything the fake does not serve.
const catchAllID = "a1a75990-0000-4000-8000-000000000599"

// requireAllMatched fails the test when the plugin sent the Alation fake any request only the catch-all answered: a plugin that logged the failure and carried on would otherwise pass.
func requireAllMatched(t *testing.T, base string) {
	t.Helper()
	resp, err := http.Get(base + "/__admin/requests")
	if err != nil {
		t.Fatalf("reading the fake's request journal: %v", err)
	}
	defer resp.Body.Close()
	var journal struct {
		Requests []struct {
			Request struct {
				Method string `json:"method"`
				URL    string `json:"url"`
				Body   string `json:"body"`
			} `json:"request"`
			StubMapping struct {
				ID string `json:"id"`
			} `json:"stubMapping"`
			WasMatched bool `json:"wasMatched"`
		} `json:"requests"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&journal); err != nil {
		t.Fatalf("decoding the fake's request journal: %v", err)
	}
	for _, r := range journal.Requests {
		if !r.WasMatched || r.StubMapping.ID == catchAllID {
			t.Errorf("the plugin called %s %s, which the fake does not serve (599): %.300s", r.Request.Method, r.Request.URL, r.Request.Body)
		}
	}
}

func TestAlation(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	zone := harness.UniqueName("e2e-alation")

	base := "http://127.0.0.1:" + fx.Port(t, "alation", 8080)
	if harness.Breaking() {
		override(t, base, "fixture/break")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "BASE": base})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-alation"), "alation", map[string]any{
		"url": base, "user_id": "102", "refresh_token": "e2e-alation-refresh-token",
		"zone": zone, "system_zones": map[string]string{"e2e-acct.snowflakecomputing.com": zone},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	requireAllMatched(t, base)
	harness.AssertRunAssets(t, c, run, want)
	assertCounts(t, run, want)
	if run.DocumentationAdded != 1 {
		t.Errorf("first run added documentation to %d assets, want 1", run.DocumentationAdded)
	}
	harness.AssertCatalog(t, c, want)
	assertGlossary(t, c, map[string]string{
		"Sales":         "",
		"Sales.Order":   "Sales",
		"Sales.Revenue": "Sales",
	}, [2]string{"Sales.Order", "Sales.Revenue"}, "Sales.Order", []string{
		"mrn://asset/table/snowflake@" + zone + "/analytics.raw.orders",
		"mrn://asset/view/snowflake@" + zone + "/analytics.raw.daily_revenue",
	})
	assertNoLeaks(t, c, want)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with Alation unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: the document is deleted in Alation, so the documents list stops returning it and its asset goes.
	override(t, base, "fixture/remove")
	gone := "mrn://asset/document/alation@" + zone + "/900"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after the document was deleted deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	requireAllMatched(t, base)
}

// assertNoLeaks fails when any imported asset holds a steward's email address, a user ID, a flag reason or one of the fixture's trap credentials.
func assertNoLeaks(t *testing.T, c *harness.Client, want *harness.Expected) {
	t.Helper()
	for _, m := range want.MRNs() {
		id := c.Resolve(t, m)
		if id == "" {
			continue
		}
		body := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+id, nil).Body)
		for _, leak := range []string{"example.com", "e2e-trap", "owner_ids", "lee.trap", "alation_svc"} {
			if strings.Contains(body, leak) {
				t.Errorf("asset %s holds %q", m, leak)
			}
		}
	}
}

func assertCounts(t *testing.T, run *harness.JobRun, want *harness.Expected) {
	t.Helper()
	if want.Run == nil || want.Run.AssetsCreated == nil || want.Run.LineageCreated == nil {
		t.Fatalf("the expected file must give run.assets_created and run.lineage_created")
	}
	if run.AssetsCreated != *want.Run.AssetsCreated {
		t.Errorf("first run created %d assets, want %d", run.AssetsCreated, *want.Run.AssetsCreated)
	}
	if run.LineageCreated != *want.Run.LineageCreated {
		t.Errorf("first run created %d lineage edges, want %d", run.LineageCreated, *want.Run.LineageCreated)
	}
}

type term struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	ParentID *string `json:"parent_term_id"`
}

// assertGlossary checks the imported terms and their parents, that a pair of terms is related both ways, and that one term is linked to exactly the given assets. Glossary term names are global rather than per zone, so the asset check reads only the assets of this run's zone.
func assertGlossary(t *testing.T, c *harness.Client, parents map[string]string, related [2]string, linked string, assets []string) {
	t.Helper()
	terms := allTerms(t, c)
	byName := map[string]term{}
	byID := map[string]term{}
	for _, tm := range terms {
		byName[tm.Name] = tm
		byID[tm.ID] = tm
	}
	for name, parent := range parents {
		tm, ok := byName[name]
		if !ok {
			t.Errorf("glossary term %q is missing", name)
			continue
		}
		got := ""
		if tm.ParentID != nil {
			got = byID[*tm.ParentID].Name
		}
		if got != parent {
			t.Errorf("glossary term %q sits under %q, want %q", name, got, parent)
		}
	}

	if related[0] != "" {
		for _, pair := range [][2]string{related, {related[1], related[0]}} {
			var out struct {
				RelatedTerms []struct {
					Name string `json:"name"`
				} `json:"related_terms"`
			}
			c.JSON(t, http.MethodGet, "/api/v1/glossary/related/"+byName[pair[0]].ID, nil, http.StatusOK, &out)
			var names []string
			for _, r := range out.RelatedTerms {
				names = append(names, r.Name)
			}
			if !slices.Contains(names, pair[1]) {
				t.Errorf("glossary term %q is related to %q, want %q among them", pair[0], names, pair[1])
			}
		}
	}

	var out struct {
		Assets []struct {
			MRN string `json:"mrn"`
		} `json:"assets"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/by-glossary-term/"+byName[linked].ID+harness.Q("limit", "100"), nil, http.StatusOK, &out)
	var got []string
	for _, a := range out.Assets {
		for _, w := range assets {
			if a.MRN == w {
				got = append(got, a.MRN)
			}
		}
	}
	sort.Strings(got)
	if !slices.Equal(got, assets) {
		t.Errorf("glossary term %q is linked to %v of this run's assets, want %v", linked, got, assets)
	}
}

func allTerms(t *testing.T, c *harness.Client) []term {
	t.Helper()
	var out []term
	for offset := 0; ; offset += 100 {
		var page struct {
			Terms []term `json:"terms"`
			Total int    `json:"total"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/glossary/list"+harness.Q("limit", "100", "offset", strconv.Itoa(offset)), nil, http.StatusOK, &page)
		out = append(out, page.Terms...)
		if len(page.Terms) == 0 || offset+len(page.Terms) >= page.Total {
			return out
		}
	}
}
