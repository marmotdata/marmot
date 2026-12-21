//go:build e2e

// Package onetrust tests the onetrust plugin against a WireMock fake of OneTrust's Data Mapping, Data Catalog and access APIs built from OneTrust's published OpenAPI documents (README.md): the fake serves fixture/mappings, the test runs the plugin through Marmot as a pipeline run and checks what lands against expected.json and the glossary it builds, that nothing from the privacy traps reaches Marmot and the DSAR and consent endpoints are never called, that a second run changes nothing, that a run with the source down fails and changes nothing, and that a legal entity OneTrust stops listing loses its asset. TestOneTrustAttachOnly checks the default: classifications and inventory details are only added to native assets another pipeline holds.
package onetrust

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

var fx = harness.NewFixture("onetrust")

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

// reset puts the fake back to fixture/mappings alone and empties its request journal.
func reset(t *testing.T, base string) {
	t.Helper()
	for _, path := range []string{"/__admin/mappings/reset", "/__admin/requests/reset"} {
		resp, err := http.Post(base+path, "application/json", nil)
		if err != nil {
			t.Fatalf("resetting the fake: %v", err)
		}
		resp.Body.Close()
	}
}

const (
	// catchAllID is the id of fixture/mappings/zz-catch-all.json, the 599 answer to anything the fake does not serve.
	catchAllID = "5990cafe-0000-4000-8000-00000000a7a1"
	// The privacy traps: a data subject request queue and consent profiles, mapped so a call would succeed, which the plugin must never make.
	dsarID    = "7a7a0000-0000-4000-8000-00000000d5a1"
	consentID = "7a7a0000-0000-4000-8000-00000000c0a1"
)

// requireAllMatched fails the test when the plugin sent the fake a request only the catch-all answered, or called a privacy trap.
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
	if len(journal.Requests) == 0 {
		t.Errorf("the fake's journal is empty: the plugin never reached it")
	}
	for _, r := range journal.Requests {
		switch {
		case r.StubMapping.ID == dsarID || r.StubMapping.ID == consentID:
			t.Errorf("the plugin called %s %s, a data subject request or consent endpoint it must never read", r.Request.Method, r.Request.URL)
		case !r.WasMatched || r.StubMapping.ID == catchAllID:
			t.Errorf("the plugin called %s %s, which the fake does not serve (599)", r.Request.Method, r.Request.URL)
		}
	}
}

// secrets are the privacy traps in the fixture: owner, creator, vendor contact and data steward email addresses, a phone number, an owner known only by ID, a hidden data element, the DSAR and consent subjects and the credentials. None may reach Marmot.
var secrets = []string{
	"@acme.example", "@mailer.example", "+1-555-0100", "99999999-9999-4999-8999-000000000003", "Bank Account Number",
	"robin.trap@example.com", "consent.trap@example.com", "e2e-onetrust-secret", "e2e-onetrust-token",
}

func config(base, zone string) map[string]any {
	return map[string]any{
		"hostname": "e2e.my.onetrust.com", "api_base": base, "client_id": "e2e-onetrust-client", "client_secret": "e2e-onetrust-secret",
		"include_classifications": true, "zone": zone, "system_zones": map[string]string{"Prod Postgres": zone},
	}
}

func TestOneTrust(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	zone := harness.UniqueName("e2e-onetrust")

	base := "http://127.0.0.1:" + fx.Port(t, "onetrust", 8080)
	reset(t, base)
	if harness.Breaking() {
		override(t, base, "fixture/break")
	}
	want := harness.LoadExpected(t, fx.Path("expected.json"), map[string]string{"ZONE": zone, "BASE": base})

	cfg := config(base, zone)
	cfg["attach_only"] = false
	p := c.CreatePipeline(t, harness.UniqueName("e2e-onetrust"), "onetrust", cfg)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	// First run: exactly the expected assets, fields and lineage.
	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	requireAllMatched(t, base)
	harness.AssertRunAssets(t, c, run, want)
	assertCounts(t, run, want)
	harness.AssertCatalog(t, c, want)
	assertNoSecrets(t, c, want)
	pa := "mrn://asset/processing-activity/onetrust@" + zone + "/11111111-1111-4111-8111-111111111111"
	system := "mrn://asset/system/onetrust@" + zone + "/22222222-2222-4222-8222-111111111111"
	assertGlossary(t, c, map[string]string{
		"Contact Details":         "",
		"Personal Identification": "",
		"Email Address":           "Contact Details",
		"Date of Birth":           "Personal Identification",
	}, map[string][]string{
		"Email Address": {pa, system},
		"Date of Birth": {pa},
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

	// Removal: OneTrust stops listing the legal entity; its asset goes.
	override(t, base, "fixture/remove")
	gone := "mrn://asset/legal-entity/onetrust@" + zone + "/44444444-4444-4444-8444-111111111111"
	third := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, third)
	if third.AssetsDeleted != 1 {
		t.Errorf("run after the legal entity was removed deleted %d assets, want 1", third.AssetsDeleted)
	}
	harness.AssertCatalog(t, c, want.Without(gone), gone)
	requireAllMatched(t, base)
}

// TestOneTrustAttachOnly runs the plugin with attach_only at its default: the customers table, which another source already catalogues, gets the classification tags; the shop database, which nothing catalogues, is skipped and not created; OneTrust's own records are created.
func TestOneTrustAttachOnly(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	fx.Up(t)
	zone := harness.UniqueName("e2e-onetrust-ao")
	base := "http://127.0.0.1:" + fx.Port(t, "onetrust", 8080)
	reset(t, base)

	table := "mrn://asset/table/postgresql@" + zone + "/shop.public.customers"
	var seeded struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/assets/", map[string]any{"name": "customers", "mrn": table, "type": "Table", "providers": []string{"PostgreSQL"}}, http.StatusCreated, &seeded)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+seeded.ID, nil) })

	cfg := config(base, zone)
	cfg["include_personal_data"] = false
	p := c.CreatePipeline(t, harness.UniqueName("e2e-onetrust-ao"), "onetrust", cfg)
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	run := c.RunPipeline(t, p.ID, 3*time.Minute)
	harness.RequireSucceeded(t, run)
	requireAllMatched(t, base)

	skipped := "mrn://asset/database/postgresql@" + zone + "/shop"
	created := []string{
		"mrn://asset/processing-activity/onetrust@" + zone + "/11111111-1111-4111-8111-111111111111",
		"mrn://asset/system/onetrust@" + zone + "/22222222-2222-4222-8222-111111111111",
		"mrn://asset/vendor/onetrust@" + zone + "/33333333-3333-4333-8333-111111111111",
	}
	status := map[string]string{}
	for _, ent := range c.RunEntities(t, run.ID) {
		if ent.EntityType == "asset" {
			status[ent.EntityMRN] = ent.Status
		}
	}
	if status[skipped] != "skipped" {
		t.Errorf("run %s recorded %s as %q, want skipped", run.ID, skipped, status[skipped])
	}
	if id := c.Resolve(t, skipped); id != "" {
		t.Errorf("%s was created, but attach_only defaults to true", skipped)
	}
	for _, m := range append(created, table) {
		if status[m] == "" || status[m] == "skipped" {
			t.Errorf("run %s recorded %s as %q, want it written", run.ID, m, status[m])
		}
	}

	// The approved classifications land as tags on the table another source made.
	var asset struct {
		Tags []string `json:"tags"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/"+seeded.ID, nil, http.StatusOK, &asset)
	for _, tag := range []string{"pii:email-address", "classification:confidential"} {
		if !slices.Contains(asset.Tags, tag) {
			t.Errorf("the seeded customers table has tags %v, want %s among them", asset.Tags, tag)
		}
	}
	if slices.Contains(asset.Tags, "pii:date-of-birth") {
		t.Errorf("the seeded customers table carries the pending date of birth classification")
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

// assertGlossary checks each term's parent and the assets of this run each term in linked is attached to.
func assertGlossary(t *testing.T, c *harness.Client, parents map[string]string, linked map[string][]string) {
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
		want := slices.Sorted(slices.Values(assets))
		if !slices.Equal(got, want) {
			t.Errorf("glossary term %q is linked to %v of this run's assets, want %v", name, got, want)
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
