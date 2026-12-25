package runs

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/glossary"
)

// Written by a tester who did not write the change.

// inventory lists every asset, link, document and term in the catalog.
func (e *lossEnv) inventory(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	rows, err := e.pool.Query(context.Background(), `
		SELECT 'asset ' || mrn FROM assets
		UNION ALL SELECT 'link ' || type || ' ' || source_mrn || ' ' || target_mrn FROM lineage_edges
		UNION ALL SELECT 'doc ' || mrn || ' ' || content FROM documentation
		UNION ALL SELECT 'term ' || name FROM glossary_terms WHERE deleted_at IS NULL`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var s string
		require.NoError(t, rows.Scan(&s))
		out[s] = true
	}
	require.NoError(t, rows.Err())
	return out
}

func minus(a, b map[string]bool) []string {
	var out []string
	for k := range a {
		if !b[k] {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// planned is one run worked out beforehand, so that the same history can be told with and without its bad runs.
type planned struct {
	owner string
	bad   bool
	s     sent
	terms []GlossaryTermInput
	says  string
}

// plan makes up a history: a source that changes, read by one owner and, from some run on, by another, now and then badly. Every table has a document, and there are links between tables, links and a document on another pipeline's assets, a bucket without a zone and glossary terms.
func plan(r *rand.Rand, before, after, zone string, steps int) []planned {
	w := &world{in: map[string]map[string]bool{}}
	next := 0
	add := func(kind string, holder string) {
		next++
		w.in[fmt.Sprintf("%s/%d", kind, next)] = map[string]bool{holder: true}
	}
	pick := func(from []string) string {
		if len(from) == 0 {
			return ""
		}
		return from[r.Intn(len(from))]
	}
	add("db", "")
	add("db", "")
	for range 3 {
		add("group", pick(w.names("db")))
	}
	for range 7 {
		add("table", pick(w.names("db", "group")))
	}
	add("bucket", pick(w.names("db")))
	keys := map[string]string{}
	foreignLink, foreignDoc := true, true
	words := map[string]bool{"Revenue": true, "Churn": true}
	send := func(owner string, fails map[string]bool, none, noTerms bool, says string) planned {
		p := planned{owner: owner, says: says, bad: len(fails) > 0 || none || noTerms}
		if none {
			return p
		}
		s, found := w.read(fails)
		if len(s.assets) == 0 {
			return p
		}
		at := func(n string) string {
			if zone == "" || owner != after || strings.HasPrefix(n, "bucket/") {
				return at(n)
			}
			return inZone(at(n), zone)
		}
		for i := range s.assets {
			m := at(s.assets[i].Type + "/" + s.assets[i].Name)
			s.assets[i].MRN = &m
		}
		s.edges = nil
		for _, n := range w.names() {
			for h := range found[n] {
				s.edges = append(s.edges, edge("CONTAINS", at(h), at(n)))
			}
			if found[n] != nil && strings.HasPrefix(n, "table/") {
				s.docs = append(s.docs, DocumentationInput{AssetMRN: at(n), Type: "readme", Content: "# " + n})
				if to := keys[n]; to != "" && found[to] != nil {
					s.edges = append(s.edges, edge("FOREIGN_KEY", at(n), at(to)))
				}
			}
		}
		if foreignLink {
			s.edges = append(s.edges, edge("DEPENDS_ON", labMRN("table", "x"), labMRN("table", "y")))
		}
		if foreignDoc {
			s.docs = append(s.docs, DocumentationInput{AssetMRN: labMRN("table", "x"), Type: "readme", Content: "# x"})
		}
		p.s = s
		if !noTerms {
			for _, n := range sortedKeys(words) {
				p.terms = append(p.terms, GlossaryTermInput{Name: n, Definition: n + " defined"})
			}
		}
		return p
	}
	change := func() string {
		tables := w.names("table")
		switch r.Intn(8) {
		case 0:
			if x := pick(tables); x != "" && len(tables) > 3 {
				w.drop(x)
				delete(keys, x)
				return "drop " + x
			}
		case 1:
			add("table", pick(w.names("db", "group")))
			return "new table"
		case 2:
			if x := pick(w.names("group")); x != "" {
				w.drop(x)
				return "drop " + x
			}
		case 3:
			if x := pick(tables); x != "" {
				h := pick(w.names("db", "group"))
				w.in[x] = map[string]bool{h: true}
				return "move " + x + " to " + h
			}
		case 4:
			if a, b := pick(tables), pick(tables); a != b {
				keys[a] = b
				return a + " refers to " + b
			}
		case 5:
			if x := pick(tables); x != "" {
				delete(keys, x)
				return x + " refers to nothing"
			}
		case 6:
			foreignLink, foreignDoc = r.Intn(2) == 0, r.Intn(2) == 0
			return fmt.Sprintf("foreign link %v, document %v", foreignLink, foreignDoc)
		case 7:
			n := pick([]string{"Revenue", "Churn", "Margin", "Order"})
			if words[n] {
				delete(words, n)
			} else {
				words[n] = true
			}
			return "term " + n
		}
		return ""
	}
	out := []planned{send(before, nil, false, false, "first")}
	turn := 1 + r.Intn(steps/2)
	for i := range steps {
		if i == turn && before != after {
			// What an earlier owner last saw stays with it by design, so both tellings hand over the same.
			out = append(out, send(before, nil, false, false, "the earlier owner's last"))
		}
		says := change()
		owner := before
		if i >= turn {
			owner = after
		}
		if r.Intn(2) == 0 || i == turn && r.Intn(3) > 0 {
			fails := map[string]bool{}
			for _, h := range w.names("db", "group") {
				if r.Intn(3) == 0 {
					fails[h] = true
				}
			}
			out = append(out, send(owner, fails, r.Intn(4) == 0, r.Intn(3) == 0, says))
		} else {
			out = append(out, send(owner, nil, false, false, says))
		}
	}
	for _, h := range w.names("db", "group") {
		if len(w.holds(h)) == 0 {
			add("table", h)
		}
	}
	return append(out, send(after, nil, false, false, "all read"), send(after, nil, false, false, "all read again"))
}

func sortedKeys(m map[string]bool) []string {
	var out []string
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

func (e *lossEnv) tell(t *testing.T, history []planned, withBad bool) (*ProcessAssetsResponse, map[string]bool) {
	t.Helper()
	e.go_(t, lossRun{pipeline: "other", owner: "schedule:9"}, things([]string{"table/x", "table/y"}))
	var last *ProcessAssetsResponse
	for _, p := range history {
		if p.bad && !withBad {
			continue
		}
		last = e.go_(t, lossRun{owner: p.owner, terms: p.terms}, p.s)
	}
	return last, e.inventory(t)
}

// Once a source can be read again, nothing is left that wouldn't be there had it been readable all along, and nothing is missing.
func TestModel_BadRunsLeaveNoTrace(t *testing.T) {
	t.Parallel()
	seeds, first := 3, 0
	if n, err := strconv.Atoi(os.Getenv("EMPTY_SEEDS")); err == nil {
		seeds = n
	}
	if n, err := strconv.Atoi(os.Getenv("EMPTY_FIRST")); err == nil {
		first = n
	}
	for name, o := range map[string][3]string{
		"one owner":           {"schedule:1", "schedule:1", ""},
		"no owner, then one":  {"none", "schedule:1", ""},
		"a person, then zone": {"user:1", "user:1/work", "work"},
	} {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			t.Parallel()
			bad, traces := 0, map[string]int{}
			for seed := first; seed < first+seeds; seed++ {
				history := plan(rand.New(rand.NewSource(int64(seed)+77)), o[0], o[1], o[2], 14) //nolint:gosec // G404: a history that can be told again
				var last *ProcessAssetsResponse
				var got, want map[string]bool
				// Each in a test of its own, so that its database goes before the next one comes.
				t.Run(fmt.Sprint(seed), func(t *testing.T) { last, got = newLossEnv(t).tell(t, history, true) })
				t.Run(fmt.Sprintf("%d_good_runs_only", seed), func(t *testing.T) { _, want = newLossEnv(t).tell(t, history, false) })
				if got == nil || want == nil {
					continue
				}
				var says []string
				for i, p := range history {
					if p.bad {
						bad++
					}
					says = append(says, fmt.Sprintf("%d %s bad=%v assets=%d terms=%d after %q", i, p.owner, p.bad, len(p.s.assets), len(p.terms), p.says))
				}
				extra, missing := minus(got, want), minus(want, got)
				// A run that sees more often can also clear up more than one that sees less.
				final := history[len(history)-1]
				source := map[string]bool{}
				for _, a := range final.s.assets {
					source["asset "+*a.MRN] = true
				}
				for _, l := range final.s.edges {
					source["link "+l.Type+" "+l.Source+" "+l.Target] = true
				}
				for _, d := range final.s.docs {
					source["doc "+d.AssetMRN+" "+d.Content] = true
				}
				for _, w := range final.terms {
					source["term "+w.Name] = true
				}
				lost := minus(source, got)
				if len(extra) > 0 {
					for _, x := range extra {
						traces[x[:strings.IndexByte(x, ' ')]]++
					}
				}
				if len(lost) > 0 || len(extra) > 0 {
					t.Errorf("seed %d: lost %q\nleft behind %q\nmissing against good runs only %q\n%s", seed, lost, extra, missing, strings.Join(says, "\n"))
				}
				for _, w := range last.Warnings {
					if strings.Contains(w, "found no") {
						t.Errorf("seed %d: a good run warns %q", seed, w)
					}
				}
			}
			t.Logf("%d histories, %d bad runs, left behind by kind: %v", seeds, bad, traces)
		})
	}
}

// One person has two systems in one pipeline file. The second, with a zone, finds nothing on its first run.
func TestZone_ASecondSystemsEmptyFirstRunLeavesTheFirstAlone(t *testing.T) {
	t.Parallel()
	first := func(tables ...string) sent {
		s := things(append([]string{"db/shop"}, tables...))
		for _, n := range tables {
			s.edges = append(s.edges, edge("CONTAINS", at("db/shop"), at(n)))
			s.docs = append(s.docs, DocumentationInput{AssetMRN: at(n), Type: "readme", Content: "# " + n})
		}
		return s
	}
	setUp := func(t *testing.T) *lossEnv {
		e := newLossEnv(t)
		e.go_(t, lossRun{owner: "user:1", terms: terms("Revenue", "Churn")}, first("table/a", "table/b"))
		r := e.go_(t, lossRun{owner: "user:1/work"}, sent{})
		t.Logf("the second system's warnings: %q", r.Warnings)
		return e
	}
	t.Run("what the first drops goes", func(t *testing.T) {
		e := setUp(t)
		e.go_(t, lossRun{owner: "user:1", terms: terms("Revenue")}, first("table/a"))
		got := e.inventory(t)
		assert.False(t, e.has(t, at("table/b")))
		assert.False(t, e.termLive(t, "Churn"))
		assert.Len(t, got, 5, "%v", got)
	})
	t.Run("the second reads well later", func(t *testing.T) {
		e := setUp(t)
		for range 2 {
			r := e.go_(t, lossRun{owner: "user:1/work", terms: terms("Order")}, zoned(things([]string{"db/crm", "table/z"}, [2]string{"db/crm", "table/z"}), "work"))
			t.Logf("warnings: %q", r.Warnings)
		}
		assert.Len(t, e.here(t, "db/shop", "table/a", "table/b"), 3)
		assert.True(t, e.edgeExists(t, at("db/shop"), at("table/a")))
		assert.Len(t, e.stored(t, at("table/a")), 1)
		assert.True(t, e.termLive(t, "Revenue"))
	})
	t.Run("the second is destroyed", func(t *testing.T) {
		e := setUp(t)
		e.go_(t, lossRun{owner: "user:1/work", full: true}, sent{})
		assert.Len(t, e.here(t, "db/shop", "table/a", "table/b"), 3)
		assert.True(t, e.edgeExists(t, at("db/shop"), at("table/a")))
		assert.Len(t, e.stored(t, at("table/a")), 1)
		assert.True(t, e.termLive(t, "Revenue"))
	})
	t.Run("the pipeline is destroyed", func(t *testing.T) {
		e := setUp(t)
		_, err := e.service.DestroyPipeline(context.Background(), "lab")
		require.NoError(t, err)
		assert.Empty(t, e.inventory(t))
	})
}

// A community plugin's pipeline that loses its claim on an asset still withdraws from it.
func TestOrdinary_WhatARunSendsWithoutAssetsIsStillRemoved(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{pipeline: "other"}, things([]string{"table/a", "table/b", "table/c"}))
	l := func(to ...string) sent {
		s := sent{}
		for _, n := range to {
			s.edges = append(s.edges, edge("DEPENDS_ON", at("table/a"), at(n)))
			s.docs = append(s.docs, DocumentationInput{AssetMRN: at(n), Type: "readme", Content: "# " + n})
		}
		return s
	}
	e.go_(t, lossRun{terms: terms("Revenue", "Churn")}, l("table/b", "table/c"))
	r := e.go_(t, lossRun{terms: terms("Revenue")}, l("table/b"))
	assert.Empty(t, r.Warnings)
	assert.False(t, e.edgeExists(t, at("table/a"), at("table/c")))
	assert.Empty(t, e.stored(t, at("table/c")))
	assert.False(t, e.termLive(t, "Churn"))
	// Only assets are unusable, and a link is sent: the links are judged as usual.
	bad := lab("table", "z")
	bad.Providers = nil
	s := l("table/c")
	s.assets = []CreateAssetInput{bad}
	r = e.go_(t, lossRun{terms: terms("Revenue")}, s)
	assert.False(t, e.edgeExists(t, at("table/a"), at("table/b")))
	assert.Empty(t, r.Warnings)
}

// The runs from before owners sent two terms; one is dropped at the source after the new owner's runs read it.
func TestOwner_TermsAreHandedOverAfterABadFirstRun(t *testing.T) {
	t.Parallel()
	for name, first := range map[string][]lossRun{"good": nil, "nothing": {{}}, "a database empty": {{}}, "only the terms missing": {{}}} {
		t.Run(strings.ReplaceAll(name, " ", "_"), func(t *testing.T) {
			e := newLossEnv(t)
			e.go_(t, lossRun{owner: "none", terms: terms("Revenue", "Churn")}, shopFull())
			for _, o := range first {
				switch name {
				case "nothing":
					e.go_(t, o, sent{})
				case "a database empty":
					e.go_(t, o, shopLost())
				default:
					e.go_(t, o, shopFull())
				}
			}
			e.go_(t, lossRun{terms: terms("Revenue", "Churn")}, shopFull())
			e.go_(t, lossRun{terms: terms("Revenue")}, shopFull())
			assert.False(t, e.termLive(t, "Churn"), "dropped at the source, yet it stays")
		})
	}
}

// How a person gets rid of the links and terms of a pipeline that legitimately has none any more.
func TestNag_APipelineWithoutAssetsThatIsReallyEmpty(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	e.go_(t, lossRun{terms: terms("Revenue")}, sent{})
	for range 5 {
		assert.Len(t, e.go_(t, lossRun{}, sent{}).Warnings, 1)
	}
	term, err := e.terms.GetByName(context.Background(), "Revenue")
	require.NoError(t, err)
	require.NoError(t, glossary.NewService(e.terms).Delete(context.Background(), term.ID))
	assert.Empty(t, e.go_(t, lossRun{}, sent{}).Warnings, "the last term was deleted by a person")
	assert.False(t, e.termLive(t, "Revenue"))
}

func TestNag_ARunThatNeverHadAnythingSaysNothing(t *testing.T) {
	t.Parallel()
	e := newLossEnv(t)
	for range 3 {
		assert.Empty(t, e.go_(t, lossRun{}, sent{}).Warnings)
	}
	e.go_(t, lossRun{pipeline: "gone"}, shopFull())
	_, err := e.service.DestroyPipeline(context.Background(), "gone")
	require.NoError(t, err)
	assert.Empty(t, e.go_(t, lossRun{pipeline: "gone"}, sent{}).Warnings)
	assert.Empty(t, e.inventory(t))
}
