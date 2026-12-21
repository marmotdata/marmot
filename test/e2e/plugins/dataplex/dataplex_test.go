//go:build e2e

// Package dataplex tests the dataplex plugin against a WireMock fake of the Dataplex and Data Lineage APIs v1 built from Google's published discovery documents (README.md): the fake serves fixture/mappings, the test runs the plugin through Marmot as a pipeline run and checks what lands against expected.json and the glossary it builds, that nothing from the privacy traps in the fixture reaches Marmot, that a second run changes nothing, that a run with the source down fails and changes nothing, and that an entry Dataplex stops listing loses its asset. TestDataplexAttachOnly checks the default: entries of native systems are only added to assets another pipeline holds.
package dataplex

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

var fx = harness.NewFixture("dataplex")

func TestMain(m *testing.M) {
	code := m.Run()
	fx.Down()
	os.Exit(code)
}

// override posts each mapping in a fixture directory to WireMock's admin API; they carry a higher priority than fixture/mappings, so they replace the matching response.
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
		resp, err := http.Post(base+"/__admin/mappings", "application/json", bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("posting %s: %v", f, err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Fatalf("posting %s: status %d: %s", f, resp.StatusCode, body)
		}
	}
}

// catchAllID is the id of fixture/mappings/zz-catch-all.json, the 599 answer to anything the fake does not serve.
const catchAllID = "5990cafe-0000-4000-8000-0000da7a9100"

// requireAllMatched fails the test when the plugin sent the fake any request that only the catch-all answered: a plugin that logs a 599 and carries on would otherwise pass.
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

// secrets are the privacy traps in the fixture: contact email addresses, a custom aspect's token and a URL with a password, a label holding a password, a label holding a token and a process attribute. None may reach Marmot.
var secrets = []string{
	"jane.doe@example.com", "data-ops@example.com", "loader@e2e-project", "tok-e2e-123", "s3cret-e2e", "hunter2-e2e", "tok-label-e2e", "e2e-sql-secret",
}

func TestDataplex(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	zone := harness.UniqueName("e2e-dataplex")

	base := "http://127.0.0.1:" + fx.Port(t, "dataplex", 8080)
	if harness.Breaking() {
		override(t, base, "fixture/break")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "BASE": base})

	p := c.CreatePipeline(t, harness.UniqueName("e2e-dataplex"), "dataplex", map[string]any{
		"project_ids": []string{"e2e-project"}, "locations": []string{"us"}, "endpoint": base, "disable_auth": true,
		"attach_only": false, "zone": zone, "system_zones": map[string]string{"e2e-project": zone, "gcs": zone},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	requireAllMatched(t, base)
	harness.AssertRunAssets(t, c, run, want)
	assertCounts(t, run, want)
	harness.AssertCatalog(t, c, want)
	assertNoSecrets(t, c, want)
	assertGlossary(t, c, map[string]string{
		"Commerce":         "",
		"Commerce.Sales":   "Commerce",
		"Commerce.Order":   "Commerce.Sales",
		"Commerce.Revenue": "Commerce",
	}, [2]string{"Commerce.Revenue", "Commerce.Order"}, map[string][]string{
		"Commerce.Order": {"mrn://asset/table/bigquery@" + zone + "/e2e-project.sales.orders"},
		"Commerce.Revenue": {
			"mrn://asset/table/bigquery@" + zone + "/e2e-project.sales.daily_revenue",
			"mrn://asset/table/bigquery@" + zone + "/e2e-project.sales.orders",
		},
	})
	if t.Failed() {
		return
	}

	// Second run over the same fixture: nothing new, nothing deleted, same catalog.
	again := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, again)
	harness.AssertIdempotentRun(t, c, run, again, want)
	harness.AssertRunAssets(t, c, again, want)
	harness.AssertCatalog(t, c, want)

	// Source down: with the API unreachable a run fails, withdraws nothing and leaves the catalog as it was.
	harness.SourceDown(t, c, p, want, harness.CloseSource(c, p))

	// Removal: Dataplex stops listing the e2e-archive bucket; its asset goes.
	override(t, base, "fixture/remove")
	gone := "mrn://asset/bucket/gcs@" + zone + "/e2e-archive"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after the bucket was deleted deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	requireAllMatched(t, base)
}

// TestDataplexAttachOnly runs the plugin with attach_only at its default: of the native entries only the e2e-raw bucket, which another source already catalogues, is written; the BigQuery tables and dataset and the e2e-archive bucket are skipped and not created, while the custom entry and its group are created.
func TestDataplexAttachOnly(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	zone := harness.UniqueName("e2e-dataplex-ao")
	base := "http://127.0.0.1:" + fx.Port(t, "dataplex", 8080)
	// Back to fixture/mappings alone, without the removal TestDataplex posted.
	resp, err := http.Post(base+"/__admin/mappings/reset", "application/json", nil)
	if err != nil {
		t.Fatalf("resetting the fake's mappings: %v", err)
	}
	resp.Body.Close()

	raw := "mrn://asset/bucket/gcs@" + zone + "/e2e-raw"
	var seeded struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/assets/", map[string]any{"name": "e2e-raw", "mrn": raw, "type": "Bucket", "providers": []string{"GCS"}}, http.StatusCreated, &seeded)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+seeded.ID, nil) })

	p := c.CreatePipeline(t, harness.UniqueName("e2e-dataplex-ao"), "dataplex", map[string]any{
		"project_ids": []string{"e2e-project"}, "locations": []string{"us"}, "endpoint": base, "disable_auth": true,
		"include_glossary": false, "include_lineage": false, "zone": zone, "system_zones": map[string]string{"e2e-project": zone, "gcs": zone},
	})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)

	skipped := []string{
		"mrn://asset/dataset/bigquery@" + zone + "/e2e-project.sales",
		"mrn://asset/table/bigquery@" + zone + "/e2e-project.sales.orders",
		"mrn://asset/table/bigquery@" + zone + "/e2e-project.sales.daily_revenue",
		"mrn://asset/bucket/gcs@" + zone + "/e2e-archive",
	}
	created := []string{
		"mrn://asset/entrygroup/dataplex@" + zone + "/e2e-project.us.crm",
		"mrn://asset/table/dataplex@" + zone + "/e2e-project.us.crm.accounts",
	}
	status := map[string]string{}
	for _, ent := range c.RunEntities(t, run.ID) {
		if ent.EntityType == "asset" {
			status[ent.EntityMRN] = ent.Status
		}
	}
	for _, m := range skipped {
		if status[m] != "skipped" {
			t.Errorf("run %s recorded %s as %q, want skipped", run.ID, m, status[m])
		}
		if id := c.Resolve(t, m); id != "" {
			t.Errorf("%s was created, but attach_only defaults to true", m)
		}
	}
	for _, m := range append(created, raw) {
		if status[m] == "" || status[m] == "skipped" {
			t.Errorf("run %s recorded %s as %q, want it written", run.ID, m, status[m])
		}
		if c.Resolve(t, m) == "" {
			t.Errorf("%s is not in Marmot", m)
		}
	}
	// The overview Dataplex holds for the bucket is added to the asset another source made.
	var identity struct {
		Contributions []struct {
			Fields struct {
				Description *string `json:"description"`
			} `json:"fields"`
			WriterInfo *struct {
				Source string `json:"source"`
			} `json:"writer_info"`
		} `json:"contributions"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/identity/"+seeded.ID, nil, http.StatusOK, &identity)
	found := false
	for _, ct := range identity.Contributions {
		if ct.WriterInfo != nil && ct.WriterInfo.Source == "dataplex" {
			found = true
			if ct.Fields.Description == nil || *ct.Fields.Description != "Raw landing files, kept 30 days." {
				t.Errorf("the dataplex contribution to e2e-raw has description %v, want the entry's overview", ct.Fields.Description)
			}
		}
	}
	if !found {
		t.Errorf("e2e-raw has no contribution from the dataplex pipeline")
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

// assertNoSecrets reads every expected asset back from Marmot and fails if any privacy trap appears in it.
func assertNoSecrets(t *testing.T, c *harness.Client, want *harness.Expected) {
	t.Helper()
	for _, a := range want.Assets {
		id := c.Resolve(t, a.MRN)
		if id == "" {
			continue
		}
		body := string(c.Do(t, http.MethodGet, "/api/v1/assets/"+id, nil).Body)
		for _, s := range secrets {
			if strings.Contains(body, s) {
				t.Errorf("%s holds %q, which the plugin must leave out", a.MRN, s)
			}
		}
	}
}

type term struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	ParentID *string `json:"parent_term_id"`
}

// assertGlossary checks each term's parent, that related[0] is related to related[1], and the assets each term in linked is attached to.
func assertGlossary(t *testing.T, c *harness.Client, parents map[string]string, related [2]string, linked map[string][]string) {
	t.Helper()
	byName := map[string]term{}
	byID := map[string]term{}
	for _, tm := range allTerms(t, c) {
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

	var rel struct {
		RelatedTerms []struct {
			Name string `json:"name"`
		} `json:"related_terms"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/glossary/related/"+byName[related[0]].ID, nil, http.StatusOK, &rel)
	var names []string
	for _, r := range rel.RelatedTerms {
		names = append(names, r.Name)
	}
	if !slices.Contains(names, related[1]) {
		t.Errorf("glossary term %q is related to %q, want %q among them", related[0], names, related[1])
	}

	for name, assets := range linked {
		var out struct {
			Assets []struct {
				MRN string `json:"mrn"`
			} `json:"assets"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/assets/by-glossary-term/"+byName[name].ID+harness.Q("limit", "100"), nil, http.StatusOK, &out)
		var got []string
		for _, a := range out.Assets {
			if slices.Contains(assets, a.MRN) {
				got = append(got, a.MRN)
			}
		}
		sort.Strings(got)
		if !slices.Equal(got, assets) {
			t.Errorf("glossary term %q is linked to %v of this run's assets, want %v", name, got, assets)
		}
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
