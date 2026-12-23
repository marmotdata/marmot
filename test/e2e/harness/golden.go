//go:build e2e

package harness

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
)

// Expected is a plugin's expected.json: what one run over the checked-in fixture must leave in Marmot. It is written from the fixture and a trace of the plugin's source before the plugin is first run, never copied from output.
type Expected struct {
	Plugin string `json:"plugin"`
	// Trace says which source lines each part of the expectation comes from.
	Trace   []string          `json:"trace,omitempty"`
	Assets  []ExpectedAsset   `json:"assets"`
	Lineage []ExpectedLineage `json:"lineage"`
	// UnresolvedLineage lists the edges the plugin sends to an asset nothing catalogues, which every run records as failed; the run checks accept exactly these failed edges, so a misspelt MRN cannot fail unnoticed on every run.
	UnresolvedLineage []ExpectedLineage  `json:"unresolved_lineage,omitempty"`
	Run               *ExpectedRunCounts `json:"run,omitempty"`
}

// ExpectedAsset is one asset. Metadata must match key for key; keys in VolatileMetadata must be present with a value of the declared kind but are not compared, because they hold timestamps or sizes the fixture cannot fix. The schema must match too: Columns is schema.columns, Schema holds every other schema key exactly, VolatileSchema names keys that must be present with a value of the declared kind, and any other non-empty schema key, columns included when Columns is absent, fails.
type ExpectedAsset struct {
	MRN              string         `json:"mrn"`
	Type             string         `json:"type"`
	Name             string         `json:"name"`
	Providers        []string       `json:"providers"`
	Description      *string        `json:"description"`
	Tags             []string       `json:"tags"`
	Metadata         map[string]any `json:"metadata"`
	VolatileMetadata VolatileKeys   `json:"volatile_metadata,omitempty"`
	// SizeBytes is the size the plugin measured, or "positive" where the fixture cannot fix it. Where any asset of the file states one, an asset without it must have none.
	SizeBytes      any              `json:"size_bytes,omitempty"`
	Columns        []map[string]any `json:"columns,omitempty"`
	Schema         map[string]any   `json:"schema,omitempty"`
	VolatileSchema VolatileKeys     `json:"volatile_schema,omitempty"`
}

// VolatileKeys maps each key whose value the fixture cannot fix to the kind of value it must hold: string, nonempty (a non-empty string), number, integer, boolean, object, array or timestamp (a string in RFC 3339 form, also with an offset written without a colon such as +0000, or in "2006-01-02 15:04:05" form). A dotted key (athena.created) reaches into nested objects.
type VolatileKeys map[string]string

var volatileKinds = map[string]bool{"string": true, "nonempty": true, "number": true, "integer": true, "boolean": true, "object": true, "array": true, "timestamp": true}

// UnmarshalJSON accepts only the object form, so every volatile key declares what it holds; the old list form named keys with no check on their values at all.
func (v *VolatileKeys) UnmarshalJSON(b []byte) error {
	if bytes.HasPrefix(bytes.TrimSpace(b), []byte("[")) {
		return fmt.Errorf("volatile keys must be an object mapping each key to the kind of value it holds (string, nonempty, number, integer, boolean, object, array, timestamp), not a list: %s", b)
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return err
	}
	for k, kind := range m {
		if !volatileKinds[kind] {
			return fmt.Errorf("volatile key %s has unknown kind %q", k, kind)
		}
	}
	*v = m
	return nil
}

var timestampLayouts = []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999-0700", "2006-01-02 15:04:05", "2006-01-02T15:04:05", "2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05 -0700 MST", "2006-01-02 15:04:05.999999999 -0700 MST", "2006-01-02"}

// kindOK reports whether a decoded JSON value is of a volatile key's declared kind.
func kindOK(kind string, v any) bool {
	switch kind {
	case "string":
		_, ok := v.(string)
		return ok
	case "nonempty":
		s, ok := v.(string)
		return ok && strings.TrimSpace(s) != ""
	case "number":
		_, ok := v.(float64)
		return ok
	case "integer":
		f, ok := v.(float64)
		return ok && f == math.Trunc(f)
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "object":
		_, ok := v.(map[string]any)
		return ok
	case "array":
		_, ok := v.([]any)
		return ok
	case "timestamp":
		s, ok := v.(string)
		if !ok {
			return false
		}
		for _, l := range timestampLayouts {
			if _, err := time.Parse(l, s); err == nil {
				return true
			}
		}
	}
	return false
}

// ExpectedLineage is one edge between two expected assets, or between an expected asset and an asset outside the expectation such as a stub.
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
	for _, l := range e.UnresolvedLineage {
		if !drop[l.Source] && !drop[l.Target] {
			out.UnresolvedLineage = append(out.UnresolvedLineage, l)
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

// AssertRunAssets checks that the asset entities a run recorded are exactly the expected MRNs, no more and no fewer, leaving out attach-only assets the run skipped because the catalog does not hold them (a skipped asset is never written, so expected.json does not list it), that nothing failed, that the lineage entities it wrote are exactly the expected edges, and that the lineage waiting for an asset nothing catalogues is exactly expected.json's unresolved_lineage.
func AssertRunAssets(t testing.TB, c *Client, run *JobRun, e *Expected) {
	t.Helper()
	var got, gotEdges, gotWaiting []string
	for _, ent := range c.RunEntities(t, run.ID) {
		switch ent.EntityType {
		case "asset":
			if ent.Status == "skipped" {
				continue
			}
			got = append(got, ent.EntityMRN)
			if ent.Status == "failed" {
				t.Errorf("run %s failed to write asset %s", run.ID, ent.EntityMRN)
			}
		case "lineage":
			switch ent.Status {
			case "failed":
				t.Errorf("run %s failed lineage %s", run.ID, ent.EntityMRN)
			case "waiting":
				gotWaiting = append(gotWaiting, ent.EntityMRN)
			default:
				gotEdges = append(gotEdges, ent.EntityMRN)
			}
		}
	}
	for _, w := range dedupe(gotWaiting) {
		t.Logf("run %s left %s waiting", run.ID, w)
	}
	if d := setDiff(e.unresolvedKeys(), dedupe(gotWaiting)); d != "" {
		t.Errorf("run %s waiting lineage entities differ from expected.json unresolved_lineage:\n%s", run.ID, d)
	}
	got = dedupe(got)
	if d := setDiff(e.MRNs(), got); d != "" {
		t.Errorf("run %s asset entities differ from expected.json:\n%s", run.ID, d)
	}
	var wantEdges []string
	for _, l := range e.Lineage {
		wantEdges = append(wantEdges, lineageEntityKey(l.Type, l.Source, l.Target))
	}
	if d := setDiff(dedupe(wantEdges), dedupe(gotEdges)); d != "" {
		t.Errorf("run %s lineage entities differ from expected.json:\n%s", run.ID, d)
	}
}

// unresolvedKeys names the declared unresolved edges as a run names their lineage entities.
func (e *Expected) unresolvedKeys() []string {
	var out []string
	for _, l := range e.UnresolvedLineage {
		out = append(out, lineageEntityKey(l.Type, l.Source, l.Target))
	}
	return dedupe(out)
}

// lineageEntityKey is how a run names a lineage entity (internal/core/runs lineageCheckpointKey).
func lineageEntityKey(typ, source, target string) string {
	return "lineage:" + strings.ToLower(typ) + ":" + source + " -> " + target
}

// AssertIdempotentRun checks that a run over an unchanged fixture changed nothing: it created, updated and deleted no asset and created no lineage, every entity it recorded is unchanged, it recorded the same entities as the run before it, and AssertRunAssets holds. A lineage entity declared in unresolved_lineage waits the same way on every run, so it is not counted as a change; a failed entity always is.
func AssertIdempotentRun(t testing.TB, c *Client, previous, again *JobRun, e *Expected) {
	t.Helper()
	if again.AssetsCreated != 0 || again.AssetsUpdated != 0 || again.AssetsDeleted != 0 || again.LineageCreated != 0 {
		t.Errorf("run %s over an unchanged fixture was not idempotent: assets created %d, updated %d, deleted %d, lineage created %d", again.ID, again.AssetsCreated, again.AssetsUpdated, again.AssetsDeleted, again.LineageCreated)
	}
	entities := func(run *JobRun) []string {
		var out []string
		for _, ent := range c.RunEntities(t, run.ID) {
			out = append(out, ent.EntityType+" "+ent.EntityMRN)
		}
		return dedupe(out)
	}
	declared := map[string]bool{}
	for _, k := range e.unresolvedKeys() {
		declared[k] = true
	}
	var changed []string
	for _, ent := range c.RunEntities(t, again.ID) {
		// A skipped attach-only asset is skipped the same way on every run while the catalog does not hold it.
		if ent.Status == "unchanged" || ent.Status == "skipped" {
			continue
		}
		if ent.EntityType == "lineage" && ent.Status == "waiting" && declared[ent.EntityMRN] {
			continue
		}
		changed = append(changed, fmt.Sprintf("%s %s %s", ent.Status, ent.EntityType, ent.EntityMRN))
	}
	if len(changed) > 0 {
		sort.Strings(changed)
		t.Errorf("run %s over an unchanged fixture recorded %d entities that are not unchanged:\n  %s", again.ID, len(changed), strings.Join(firstN(changed, 25), "\n  "))
	}
	if d := setDiff(entities(previous), entities(again)); d != "" {
		t.Errorf("run %s recorded different entities from run %s over the same fixture:\n%s", again.ID, previous.ID, d)
	}
	AssertRunAssets(t, c, again, e)
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return append(s[:n:n], fmt.Sprintf("... and %d more", len(s)-n))
	}
	return s
}

// AssertCatalog checks that every expected asset exists in Marmot with exactly the expected fields, that the lineage among them is exactly the expected edges, and that each MRN in absent resolves to nothing.
func AssertCatalog(t testing.TB, c *Client, e *Expected, absent ...string) {
	t.Helper()
	ids := map[string]string{}
	sized := slices.ContainsFunc(e.Assets, func(a ExpectedAsset) bool { return a.SizeBytes != nil })
	for _, want := range e.Assets {
		got := c.AssetByMRN(t, want.MRN)
		if got == nil {
			t.Errorf("asset %s is not in Marmot", want.MRN)
			continue
		}
		ids[want.MRN] = got.ID
		compareAsset(t, want, got)
		if sized && want.SizeBytes == nil && got.SizeBytes != nil {
			t.Errorf("%s: size %d, want none", want.MRN, *got.SizeBytes)
		}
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
	switch size := got.SizeBytes; {
	case want.SizeBytes == nil:
	case size == nil:
		t.Errorf("%s: no size was measured, want %v", p, want.SizeBytes)
	case want.SizeBytes == "positive":
		if *size <= 0 {
			t.Errorf("%s: size %d, want a positive one", p, *size)
		}
	case fmt.Sprint(want.SizeBytes) != fmt.Sprint(*size):
		t.Errorf("%s: size %d, want %v", p, *size, want.SizeBytes)
	}
	// A volatile key may be nested with dots (athena.created): it must be present, and it is removed from both sides before the rest is compared exactly.
	gotMeta := deepCopy(got.Metadata)
	wantMeta := deepCopy(want.Metadata)
	volatile := map[string]bool{}
	for k, kind := range want.VolatileMetadata {
		if !strings.Contains(k, ".") {
			volatile[k] = true
		}
		v, ok := removePath(gotMeta, k)
		if !ok {
			t.Errorf("%s: metadata.%s is missing", p, k)
		} else if !kindOK(kind, v) {
			t.Errorf("%s: metadata.%s = %s, which is not a %s", p, k, mustJSON(v), kind)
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
	compareSchema(t, p, want, got)
}

// emptySchemaValue reports whether a schema value says nothing, which an expectation without that key accepts.
func emptySchemaValue(raw string) bool {
	switch strings.TrimSpace(raw) {
	case "", "null", "[]", "{}":
		return true
	}
	return false
}

// compareSchema checks every schema key other than columns (which compareAsset checks when Columns is set): a key in Schema must hold that value, one in VolatileSchema a value of its kind, and any other non-empty key, columns included when Columns is absent, is unexpected.
func compareSchema(t testing.TB, p string, want ExpectedAsset, got *Asset) {
	t.Helper()
	decode := func(raw string) any {
		var v any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			return raw
		}
		return v
	}
	for k, wv := range want.Schema {
		raw, ok := got.Schema[k]
		if !ok {
			t.Errorf("%s: schema.%s is missing", p, k)
		} else if !jsonEqual(decode(raw), wv) {
			t.Errorf("%s: schema.%s differs\n got: %s\nwant: %s", p, k, truncate([]byte(raw)), mustJSON(wv))
		}
	}
	for k, kind := range want.VolatileSchema {
		raw, ok := got.Schema[k]
		if !ok {
			t.Errorf("%s: schema.%s is missing", p, k)
		} else if !kindOK(kind, decode(raw)) {
			t.Errorf("%s: schema.%s = %s, which is not a %s", p, k, truncate([]byte(raw)), kind)
		}
	}
	keys := make([]string, 0, len(got.Schema))
	for k := range got.Schema {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		raw := got.Schema[k]
		if k == "columns" && want.Columns != nil {
			continue
		}
		if _, ok := want.Schema[k]; ok {
			continue
		}
		if _, ok := want.VolatileSchema[k]; ok || emptySchemaValue(raw) {
			continue
		}
		t.Errorf("%s: unexpected schema.%s (%d bytes) that expected.json does not declare in columns, schema or volatile_schema: %s", p, k, len(raw), truncate([]byte(raw)))
	}
}

type edgeKey struct{ source, target, typ string }

func compareLineage(t testing.TB, c *Client, e *Expected, ids map[string]string) {
	t.Helper()
	inSet := map[string]bool{}
	for _, a := range e.Assets {
		inSet[a.MRN] = true
	}
	// Every edge that touches an expected asset counts, whatever is at its other end, so an edge to a stub, another zone or an unrelated asset is reported unless expected.json lists it.
	got := map[edgeKey]LineageEdge{}
	for _, id := range ids {
		for _, edge := range c.Lineage(t, id, 1).Edges {
			if inSet[edge.Source] || inSet[edge.Target] {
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

// removePath deletes a dotted key path from a decoded JSON object and returns the value that was there.
func removePath(m map[string]any, path string) (any, bool) {
	parts := strings.Split(path, ".")
	for _, part := range parts[:len(parts)-1] {
		next, ok := m[part].(map[string]any)
		if !ok {
			return nil, false
		}
		m = next
	}
	last := parts[len(parts)-1]
	v, ok := m[last]
	if !ok {
		return nil, false
	}
	delete(m, last)
	return v, true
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
