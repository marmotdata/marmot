//go:build e2e

package harness

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// Expected is a plugin's expected.json: what one run over the checked-in fixture must leave in Marmot. It is written from the fixture and a trace of the plugin's source before the plugin is first run, never copied from output.
type Expected struct {
	Plugin string `json:"plugin"`
	// Trace says which source lines each part of the expectation comes from.
	Trace   []string           `json:"trace,omitempty"`
	Assets  []ExpectedAsset    `json:"assets"`
	Lineage []ExpectedLineage  `json:"lineage"`
	Run     *ExpectedRunCounts `json:"run,omitempty"`
}

// ExpectedAsset is one asset. Metadata must match key for key; keys listed in VolatileMetadata must be present but their values are not compared, because they hold timestamps or sizes the fixture cannot fix.
type ExpectedAsset struct {
	MRN              string           `json:"mrn"`
	Type             string           `json:"type"`
	Name             string           `json:"name"`
	Providers        []string         `json:"providers"`
	Description      *string          `json:"description"`
	Tags             []string         `json:"tags"`
	Metadata         map[string]any   `json:"metadata"`
	VolatileMetadata []string         `json:"volatile_metadata,omitempty"`
	Columns          []map[string]any `json:"columns,omitempty"`
}

// ExpectedLineage is one edge between two expected assets.
type ExpectedLineage struct {
	Source        string       `json:"source"`
	Target        string       `json:"target"`
	Type          string       `json:"type"`
	ColumnLineage []ColumnEdge `json:"column_lineage,omitempty"`
}

// ExpectedRunCounts are the counters on the first job run.
type ExpectedRunCounts struct {
	AssetsCreated  *int `json:"assets_created,omitempty"`
	LineageCreated *int `json:"lineage_created,omitempty"`
}

// LoadExpected reads a JSON file and replaces each ${NAME} with vars[NAME] before decoding. An unknown placeholder fails the test.
func LoadExpected(t testing.TB, path string, vars map[string]string) *Expected {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	text := os.Expand(string(raw), func(k string) string {
		// $$ writes a literal dollar sign.
		if k == "$" {
			return "$"
		}
		v, ok := vars[k]
		if !ok {
			t.Fatalf("%s uses ${%s} but the test gives no value for it", filepath.Base(path), k)
		}
		return v
	})
	var e Expected
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	if err := dec.Decode(&e); err != nil {
		t.Fatalf("decoding %s: %v", path, err)
	}
	if len(e.Assets) == 0 {
		t.Fatalf("%s lists no assets", path)
	}
	return &e
}

// Without returns a copy of the expectation with the given MRNs and every edge touching them removed, for the state after an object is deleted from the fixture.
func (e *Expected) Without(mrns ...string) *Expected {
	drop := map[string]bool{}
	for _, m := range mrns {
		drop[m] = true
	}
	out := &Expected{Plugin: e.Plugin, Trace: e.Trace}
	for _, a := range e.Assets {
		if !drop[a.MRN] {
			out.Assets = append(out.Assets, a)
		}
	}
	for _, l := range e.Lineage {
		if !drop[l.Source] && !drop[l.Target] {
			out.Lineage = append(out.Lineage, l)
		}
	}
	return out
}

// MRNs lists the expected asset MRNs.
func (e *Expected) MRNs() []string {
	out := make([]string, 0, len(e.Assets))
	for _, a := range e.Assets {
		out = append(out, a.MRN)
	}
	sort.Strings(out)
	return out
}

// AssertRunAssets checks that the asset entities a run recorded are exactly the expected MRNs, no more and no fewer.
func AssertRunAssets(t testing.TB, c *Client, run *JobRun, e *Expected) {
	t.Helper()
	var got []string
	for _, ent := range c.RunEntities(t, run.ID) {
		if ent.EntityType == "asset" {
			got = append(got, ent.EntityMRN)
		}
	}
	got = dedupe(got)
	if d := setDiff(e.MRNs(), got); d != "" {
		t.Errorf("run %s asset entities differ from expected.json:\n%s", run.ID, d)
	}
}

// AssertCatalog checks that every expected asset exists in Marmot with exactly the expected fields, that the lineage among them is exactly the expected edges, and that each MRN in absent resolves to nothing.
func AssertCatalog(t testing.TB, c *Client, e *Expected, absent ...string) {
	t.Helper()
	ids := map[string]string{}
	for _, want := range e.Assets {
		got := c.AssetByMRN(t, want.MRN)
		if got == nil {
			t.Errorf("asset %s is not in Marmot", want.MRN)
			continue
		}
		ids[want.MRN] = got.ID
		compareAsset(t, want, got)
	}
	for _, m := range absent {
		if id := c.Resolve(t, m); id != "" {
			t.Errorf("asset %s should be gone but resolves to %s", m, id)
		}
	}
	compareLineage(t, c, e, ids)
}

func compareAsset(t testing.TB, want ExpectedAsset, got *Asset) {
	t.Helper()
	p := want.MRN
	if got.Type != want.Type {
		t.Errorf("%s: type %q, want %q", p, got.Type, want.Type)
	}
	if deref(got.Name) != want.Name {
		t.Errorf("%s: name %q, want %q", p, deref(got.Name), want.Name)
	}
	if !equalSorted(got.Providers, want.Providers) {
		t.Errorf("%s: providers %v, want %v", p, got.Providers, want.Providers)
	}
	if (want.Description == nil) != (got.Description == nil || *got.Description == "") || (want.Description != nil && got.Description != nil && *want.Description != *got.Description) {
		t.Errorf("%s: description %q, want %q", p, deref(got.Description), deref(want.Description))
	}
	if !equalSorted(got.Tags, want.Tags) {
		t.Errorf("%s: tags %v, want %v", p, got.Tags, want.Tags)
	}
	// A volatile key may be nested with dots (athena.created): it must be present, and it is removed from both sides before the rest is compared exactly.
	gotMeta := deepCopy(got.Metadata)
	wantMeta := deepCopy(want.Metadata)
	volatile := map[string]bool{}
	for _, k := range want.VolatileMetadata {
		if !strings.Contains(k, ".") {
			volatile[k] = true
		}
		if !removePath(gotMeta, k) {
			t.Errorf("%s: metadata.%s is missing", p, k)
		}
		removePath(wantMeta, k)
	}
	for k, wv := range wantMeta {
		gv, ok := gotMeta[k]
		if !ok {
			t.Errorf("%s: metadata.%s is missing, want %v", p, k, wv)
			continue
		}
		if !jsonEqual(gv, wv) {
			t.Errorf("%s: metadata.%s = %v, want %v", p, k, gv, wv)
		}
	}
	for k, gv := range gotMeta {
		if _, ok := wantMeta[k]; !ok && !volatile[k] {
			t.Errorf("%s: unexpected metadata.%s = %v", p, k, gv)
		}
	}
	if want.Columns != nil {
		var cols []map[string]any
		raw := got.Schema["columns"]
		if raw == "" {
			t.Errorf("%s: schema has no columns, want %d", p, len(want.Columns))
		} else if err := json.Unmarshal([]byte(raw), &cols); err != nil {
			t.Errorf("%s: schema.columns is not JSON: %v", p, err)
		} else if !jsonEqual(cols, want.Columns) {
			t.Errorf("%s: columns differ\n got: %s\nwant: %s", p, mustJSON(cols), mustJSON(want.Columns))
		}
	}
}

type edgeKey struct{ source, target, typ string }

func compareLineage(t testing.TB, c *Client, e *Expected, ids map[string]string) {
	t.Helper()
	inSet := map[string]bool{}
	for _, a := range e.Assets {
		inSet[a.MRN] = true
	}
	got := map[edgeKey]LineageEdge{}
	for _, id := range ids {
		for _, edge := range c.Lineage(t, id, 1).Edges {
			if inSet[edge.Source] && inSet[edge.Target] {
				got[edgeKey{edge.Source, edge.Target, edge.Type}] = edge
			}
		}
	}
	want := map[edgeKey]ExpectedLineage{}
	for _, l := range e.Lineage {
		want[edgeKey{l.Source, l.Target, l.Type}] = l
	}
	var missing, extra []string
	for k, w := range want {
		g, ok := got[k]
		if !ok {
			missing = append(missing, fmt.Sprintf("%s -[%s]-> %s", k.source, k.typ, k.target))
			continue
		}
		if !jsonEqual(normaliseColumns(g.ColumnLineage), normaliseColumns(w.ColumnLineage)) {
			t.Errorf("column lineage %s -[%s]-> %s differs\n got: %s\nwant: %s", k.source, k.typ, k.target, mustJSON(normaliseColumns(g.ColumnLineage)), mustJSON(normaliseColumns(w.ColumnLineage)))
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			extra = append(extra, fmt.Sprintf("%s -[%s]-> %s", k.source, k.typ, k.target))
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	for _, m := range missing {
		t.Errorf("missing lineage edge %s", m)
	}
	for _, x := range extra {
		t.Errorf("unexpected lineage edge %s", x)
	}
}

// normaliseColumns sorts column edges by target so order from the API does not matter; source column order within an edge is kept as sent.
func normaliseColumns(in []ColumnEdge) []ColumnEdge {
	out := append([]ColumnEdge(nil), in...)
	if out == nil {
		out = []ColumnEdge{}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ToColumn < out[j].ToColumn })
	return out
}

// deepCopy copies a decoded JSON object so paths can be removed without touching the original.
func deepCopy(m map[string]any) map[string]any {
	var out map[string]any
	raw, _ := json.Marshal(m)
	_ = json.Unmarshal(raw, &out)
	if out == nil {
		out = map[string]any{}
	}
	return out
}

// removePath deletes a dotted key path from a decoded JSON object and reports whether it was there.
func removePath(m map[string]any, path string) bool {
	parts := strings.Split(path, ".")
	for _, part := range parts[:len(parts)-1] {
		next, ok := m[part].(map[string]any)
		if !ok {
			return false
		}
		m = next
	}
	last := parts[len(parts)-1]
	if _, ok := m[last]; !ok {
		return false
	}
	delete(m, last)
	return true
}

func jsonEqual(a, b any) bool {
	var x, y any
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	_ = json.Unmarshal(ra, &x)
	_ = json.Unmarshal(rb, &y)
	return reflect.DeepEqual(x, y)
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func equalSorted(a, b []string) bool {
	x := append([]string{}, a...)
	y := append([]string{}, b...)
	sort.Strings(x)
	sort.Strings(y)
	return reflect.DeepEqual(x, y)
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func setDiff(want, got []string) string {
	w, g := map[string]bool{}, map[string]bool{}
	for _, s := range want {
		w[s] = true
	}
	for _, s := range got {
		g[s] = true
	}
	var b strings.Builder
	for _, s := range want {
		if !g[s] {
			fmt.Fprintf(&b, "  missing %s\n", s)
		}
	}
	for _, s := range got {
		if !w[s] {
			fmt.Fprintf(&b, "  extra   %s\n", s)
		}
	}
	return b.String()
}
