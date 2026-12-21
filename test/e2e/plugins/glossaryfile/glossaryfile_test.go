//go:build e2e

// Package glossaryfile runs the glossaryfile plugin through Marmot over a folder copied from fixture/glossaries,
// which holds an OpenMetadata glossary export, a DataHub CSV download, a plain CSV and a SKOS vocabulary, and
// checks the glossary terms that land against expected.json. It then checks that a second run changes nothing,
// that a run with the folder gone fails and changes nothing, that a malformed row fails a run with its line unless
// lenient is set, and that removing a term's row removes the term. Related terms are checked from both sides, and
// the one MRN the fixture names, an asset the test creates first, is checked to be linked to its term.
package glossaryfile

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/test/e2e/harness"
)

// run makes term names unique to this run, as glossary term names are global in Marmot.
var run = harness.UniqueName("gf")

// badRun is the token of the malformed-row step, kept apart from run so its terms never mix with the main ones.
var badRun = harness.UniqueName("gfbad")

// expected is expected.json: the glossary terms one run over the fixture leaves in Marmot.
type expected struct {
	Plugin string   `json:"plugin"`
	Trace  []string `json:"trace"`
	Run    struct {
		GlossaryTermsCreated int `json:"glossary_terms_created"`
	} `json:"run"`
	Terms []expectedTerm `json:"terms"`
}

type expectedTerm struct {
	Name        string         `json:"name"`
	Definition  string         `json:"definition"`
	Description string         `json:"description,omitempty"`
	Parent      string         `json:"parent,omitempty"`
	Tags        []string       `json:"tags,omitempty"`
	Metadata    map[string]any `json:"metadata"`
	// RelatedLinks are the names of the term's related terms, from either side of the link.
	RelatedLinks []string `json:"related_links,omitempty"`
	// AssetLinks are the MRNs of the assets linked to the term.
	AssetLinks []string `json:"asset_links,omitempty"`
}

// term is a glossary term as the API returns it.
type term struct {
	ID           string         `json:"id"`
	Name         string         `json:"name"`
	Definition   string         `json:"definition"`
	Description  *string        `json:"description"`
	ParentTermID *string        `json:"parent_term_id"`
	Tags         []string       `json:"tags"`
	Metadata     map[string]any `json:"metadata"`
}

type pluginRun struct {
	Status  string `json:"status"`
	Summary *struct {
		GlossaryTermsCreated int `json:"glossary_terms_created"`
		GlossaryTermsUpdated int `json:"glossary_terms_updated"`
	} `json:"summary"`
}

var fx = harness.NewFixture("glossaryfile")

func expandWith(s, token string) string {
	return os.Expand(s, func(k string) string {
		if k == "RUN" {
			return token
		}
		return "${" + k + "}"
	})
}

// workDir makes a directory this run owns under the stack's files directory, the one path stack.sh lists in plugins.allowed_file_paths.
func workDir(t *testing.T, name string) string {
	t.Helper()
	root := filepath.Join(filepath.Dir(harness.EnvPath()), "files")
	if _, err := os.Stat(root); err != nil {
		t.Skipf("%s the stack has no files directory for plugins to read (%v)", harness.InfraPrefix, err)
	}
	dir, err := os.MkdirTemp(root, name+"-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// copyFixture writes a fixture file into dir with token in place of ${RUN}.
func copyFixture(t *testing.T, src, dir, token string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, filepath.Base(src)), []byte(expandWith(string(fx.File(t, src)), token)), 0o644); err != nil {
		t.Fatal(err)
	}
}

func loadExpected(t *testing.T) *expected {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(expandWith(string(fx.File(t, "expected.json")), run)))
	dec.DisallowUnknownFields()
	var e expected
	if err := dec.Decode(&e); err != nil {
		t.Fatalf("decoding expected.json: %v", err)
	}
	if len(e.Trace) == 0 || len(e.Terms) == 0 {
		t.Fatalf("expected.json needs a trace and terms")
	}
	return &e
}

// runTerms lists every glossary term whose name carries token, by name, with the parent's name in place of its id.
func runTerms(t *testing.T, c *harness.Client, token string) map[string]term {
	t.Helper()
	found := map[string]term{}
	byID := map[string]string{}
	for offset := 0; ; offset += 100 {
		var page struct {
			Terms []term `json:"terms"`
			Total int    `json:"total"`
		}
		c.JSON(t, http.MethodGet, "/api/v1/glossary/list"+harness.Q("limit", "100", "offset", strconv.Itoa(offset)), nil, http.StatusOK, &page)
		for _, tm := range page.Terms {
			byID[tm.ID] = tm.Name
			if strings.Contains(tm.Name, token) {
				found[tm.Name] = tm
			}
		}
		if len(page.Terms) == 0 || offset+len(page.Terms) >= page.Total {
			break
		}
	}
	for name, tm := range found {
		if tm.ParentTermID != nil {
			parent := byID[*tm.ParentTermID]
			tm.ParentTermID = &parent
			found[name] = tm
		}
	}
	return found
}

// assertTerms checks that the run's terms are exactly want.
func assertTerms(t *testing.T, c *harness.Client, want []expectedTerm) {
	t.Helper()
	got := runTerms(t, c, run)
	var wantNames, gotNames []string
	for _, w := range want {
		wantNames = append(wantNames, w.Name)
	}
	for name := range got {
		gotNames = append(gotNames, name)
	}
	sort.Strings(wantNames)
	sort.Strings(gotNames)
	if !reflect.DeepEqual(wantNames, gotNames) {
		t.Errorf("glossary terms differ\n got: %q\nwant: %q", gotNames, wantNames)
	}
	for _, w := range want {
		g, ok := got[w.Name]
		if !ok {
			continue
		}
		parent, description := "", ""
		if g.ParentTermID != nil {
			parent = *g.ParentTermID
		}
		if g.Description != nil {
			description = *g.Description
		}
		check := func(field string, gotV, wantV any) {
			if !reflect.DeepEqual(normalise(gotV), normalise(wantV)) {
				t.Errorf("term %q %s differs\n got: %s\nwant: %s", w.Name, field, js(gotV), js(wantV))
			}
		}
		check("definition", g.Definition, w.Definition)
		check("description", description, w.Description)
		check("parent", parent, w.Parent)
		check("tags", g.Tags, w.Tags)
		check("metadata", g.Metadata, w.Metadata)
		check("related terms", relatedNames(t, c, g.ID), sorted(w.RelatedLinks))
		check("asset links", linkedMRNs(t, c, g.ID), sorted(w.AssetLinks))
	}
}

// relatedNames lists the names of a term's related terms, sorted.
func relatedNames(t *testing.T, c *harness.Client, id string) []string {
	t.Helper()
	var out struct {
		RelatedTerms []struct {
			Name string `json:"name"`
		} `json:"related_terms"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/glossary/related/"+id, nil, http.StatusOK, &out)
	var names []string
	for _, r := range out.RelatedTerms {
		names = append(names, r.Name)
	}
	return sorted(names)
}

// linkedMRNs lists the MRNs of the assets linked to a term, sorted.
func linkedMRNs(t *testing.T, c *harness.Client, id string) []string {
	t.Helper()
	var out struct {
		Assets []struct {
			MRN string `json:"mrn"`
		} `json:"assets"`
	}
	c.JSON(t, http.MethodGet, "/api/v1/assets/by-glossary-term/"+id+harness.Q("limit", "100"), nil, http.StatusOK, &out)
	var mrns []string
	for _, a := range out.Assets {
		mrns = append(mrns, a.MRN)
	}
	return sorted(mrns)
}

func sorted(v []string) []string {
	out := append([]string(nil), v...)
	sort.Strings(out)
	return out
}

// seedAsset creates the asset the plain CSV names by MRN, as a term links only to assets the catalog holds.
func seedAsset(t *testing.T, c *harness.Client) {
	t.Helper()
	name := "analytics.marts.fct_clv_" + run
	var out struct {
		ID string `json:"id"`
	}
	c.JSON(t, http.MethodPost, "/api/v1/assets/", map[string]any{"name": name, "mrn": "mrn://asset/table/snowflake/" + name, "type": "Table", "providers": []string{"Snowflake"}}, http.StatusCreated, &out)
	t.Cleanup(func() { c.Do(t, http.MethodDelete, "/api/v1/assets/"+out.ID, nil) })
}

// normalise makes nil and empty lists and maps equal and numbers comparable, by a JSON round trip.
func normalise(v any) any {
	b, _ := json.Marshal(v)
	var out any
	_ = json.Unmarshal(b, &out)
	switch x := out.(type) {
	case []any:
		if len(x) == 0 {
			return nil
		}
	case map[string]any:
		if len(x) == 0 {
			return nil
		}
	}
	return out
}

func js(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func getPluginRun(t *testing.T, c *harness.Client, r *harness.JobRun) pluginRun {
	t.Helper()
	if r.PluginRunID == nil {
		t.Fatalf("job run %s has no plugin run", r.ID)
	}
	var pr pluginRun
	c.JSON(t, http.MethodGet, "/api/v1/runs/"+*r.PluginRunID, nil, http.StatusOK, &pr)
	if pr.Summary == nil {
		t.Fatalf("plugin run %s has no summary", *r.PluginRunID)
	}
	return pr
}

func TestGlossaryFile(t *testing.T) {
	c := harness.NewClient(t)
	harness.RequireLocal(t, c.T)
	want := loadExpected(t)
	seedAsset(t, c)

	dir := workDir(t, "glossaryfile")
	for _, name := range []string{"openmetadata.csv", "datahub.csv", "metrics.csv", "vocabulary.ttl"} {
		copyFixture(t, "fixture/glossaries/"+name, dir, run)
	}
	if harness.Breaking() {
		copyFixture(t, "fixture/break.csv", dir, run)
	}

	p := c.CreatePipeline(t, harness.UniqueName("e2e-glossaryfile"), "glossaryfile", map[string]any{"path": dir})
	t.Cleanup(func() { c.DeletePipeline(t, p.ID) })

	first := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, first)
	if first.AssetsCreated != 0 || first.LineageCreated != 0 {
		t.Errorf("first run created %d assets and %d lineage edges, want none", first.AssetsCreated, first.LineageCreated)
	}
	if got := getPluginRun(t, c, first).Summary.GlossaryTermsCreated; got != want.Run.GlossaryTermsCreated {
		t.Errorf("first run created %d glossary terms, want %d", got, want.Run.GlossaryTermsCreated)
	}
	assertTerms(t, c, want.Terms)
	if t.Failed() {
		return
	}

	again := c.RunPipeline(t, p.ID, 2*time.Minute)
	harness.RequireSucceeded(t, again)
	if s := getPluginRun(t, c, again).Summary; s.GlossaryTermsCreated != 0 || s.GlossaryTermsUpdated != 0 {
		t.Errorf("second run was not idempotent: %d terms created, %d updated", s.GlossaryTermsCreated, s.GlossaryTermsUpdated)
	}
	assertTerms(t, c, want.Terms)

	t.Run("SourceDown", func(t *testing.T) {
		aside := dir + ".hidden"
		if err := os.Rename(dir, aside); err != nil {
			t.Fatal(err)
		}
		down := c.RunPipeline(t, p.ID, 2*time.Minute)
		if err := os.Rename(aside, dir); err != nil {
			t.Fatal(err)
		}
		if down.Status != "failed" {
			t.Errorf("run with the folder gone ended %q, want \"failed\"", down.Status)
		}
		assertTerms(t, c, want.Terms)
	})

	t.Run("MalformedRow", func(t *testing.T) {
		bad := workDir(t, "glossaryfile-bad")
		copyFixture(t, "fixture/break.csv", bad, badRun)
		strict := c.CreatePipeline(t, harness.UniqueName("e2e-glossaryfile-strict"), "glossaryfile", map[string]any{"path": bad})
		t.Cleanup(func() { c.DeletePipeline(t, strict.ID) })
		r := c.RunPipeline(t, strict.ID, 2*time.Minute)
		msg := ""
		if r.ErrorMessage != nil {
			msg = *r.ErrorMessage
		}
		if r.Status != "failed" || !strings.Contains(msg, "break.csv line 3: wrong number of fields") {
			t.Errorf("run over a malformed row ended %q with %q, want failed naming break.csv line 3", r.Status, msg)
		}
		if len(runTerms(t, c, badRun)) != 0 {
			t.Errorf("a failed run wrote terms")
		}

		lenient := c.CreatePipeline(t, harness.UniqueName("e2e-glossaryfile-lenient"), "glossaryfile", map[string]any{"path": bad, "lenient": true})
		t.Cleanup(func() { c.DeletePipeline(t, lenient.ID) })
		harness.RequireSucceeded(t, c.RunPipeline(t, lenient.ID, 2*time.Minute))
		got := runTerms(t, c, badRun)
		if _, ok := got["Complete "+badRun]; !ok || len(got) != 1 {
			t.Errorf("lenient run imported %d terms, want only the complete row's", len(got))
		}
	})

	t.Run("Removal", func(t *testing.T) {
		gone := "Churn rate " + run
		metrics := filepath.Join(dir, "metrics.csv")
		b, err := os.ReadFile(metrics)
		if err != nil {
			t.Fatal(err)
		}
		var kept []string
		for _, line := range strings.SplitAfter(string(b), "\n") {
			if !strings.HasPrefix(line, gone+",") {
				kept = append(kept, line)
			}
		}
		if err := os.WriteFile(metrics, []byte(strings.Join(kept, "")), 0o644); err != nil {
			t.Fatal(err)
		}
		harness.RequireSucceeded(t, c.RunPipeline(t, p.ID, 2*time.Minute))
		got := runTerms(t, c, run)
		for _, w := range want.Terms {
			if _, ok := got[w.Name]; !ok && w.Name != gone {
				t.Errorf("term %q went missing when another term's row was removed", w.Name)
			}
		}
		if _, ok := got[gone]; ok {
			t.Errorf("term %q is still in the glossary after its row was removed", gone)
		}
	})
}
