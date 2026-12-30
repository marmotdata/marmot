package land

import (
	"context"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
)

// weighed is a catalog as its sources tell it, kept beside the database, from which what rests on what is worked out a second time and in the plainest way there is.
type weighed struct {
	*catalog
	nodes map[string]*node
	links []edge
}

type node struct {
	id, kind, provider string
	stub, ground       bool
	desc, owner, fact  bool
	wholes             []string
	top, inner         string
	contains           []string
}

type edge struct {
	from, kind, to string
	observed       bool
}

func (w *weighed) node(kind, provider, path, name string, ground bool) string {
	id := w.add(kind, provider, path, name)
	w.nodes[id] = &node{id: id, kind: kind, provider: provider, ground: ground}
	return id
}

func (w *weighed) tie(from, kind, to string) {
	if from == to || slices.ContainsFunc(w.links, func(e edge) bool { return e.from == from && e.to == to || e.from == to && e.to == from }) {
		return
	}
	w.links = append(w.links, edge{from: from, kind: kind, to: to})
	w.link(from, kind, to)
}

func (w *weighed) looked(from, kind, to string) {
	w.links = append(w.links, edge{from: from, kind: kind, to: to, observed: true})
	w.exec(`INSERT INTO lineage_edges (event_id, source_mrn, target_mrn, type, origin) VALUES ($1, 'mrn://asset/' || $2::text, 'mrn://asset/' || $3::text, $4, 'observed')`, w.event, from, to, kind)
}

// needs says which end of a link stops with the other, or nothing.
func (e edge) needs(nodes map[string]*node) (stops, with string, onlyWithAll bool) {
	flux := func(id string) bool { return nodes[id].kind == "Kustomization" }
	switch {
	case e.observed:
	case e.kind == "FEEDS", e.kind == "DEPENDS_ON" && !flux(e.from):
		// Sources draw both from what is needed
		return e.to, e.from, false
	case e.kind == "EXPOSES":
		return e.from, e.to, true
	}
	return "", "", false
}

func installOnly(e edge, nodes map[string]*node) bool {
	return e.kind == "DEPLOYS" || e.kind == "DEPENDS_ON" && nodes[e.from].kind == "Kustomization"
}

// only is the catalog of somebody who sees these alone.
func (w *weighed) only(sees func(string) bool) *weighed {
	out := &weighed{catalog: w.catalog, nodes: map[string]*node{}}
	for id, n := range w.nodes {
		if sees(id) {
			one := *n
			one.contains, one.wholes = nil, nil
			out.nodes[id] = &one
		}
	}
	for _, e := range w.links {
		if out.nodes[e.from] == nil || out.nodes[e.to] == nil {
			continue
		}
		out.links = append(out.links, e)
		if e.kind == contains && !e.observed {
			out.nodes[e.from].contains = append(out.nodes[e.from].contains, e.to)
			if isWhole(out.nodes[e.from].kind) {
				out.nodes[e.to].wholes = append(out.nodes[e.to].wholes, e.from)
			}
		}
	}
	for _, n := range out.nodes {
		// A panel whose dashboard isn't seen is a thing of its own
		if n.kind == "Panel" {
			n.ground = len(n.wholes) == 0
		}
	}
	return out
}

// things are those that a thing is or is a part of: a panel may stand on two boards.
func (w *weighed) things(id string) []string {
	n := w.nodes[id]
	if n.ground {
		return []string{id}
	}
	return n.wholes
}

// stops returns the things that stop when some do, with the round in which each does.
func (w *weighed) stops(first []string) map[string]int {
	down := map[string]bool{}
	own := map[string]bool{}
	var in func(string)
	in = func(id string) {
		// A panel that another board shows goes on
		if !down[id] && !slices.ContainsFunc(w.nodes[id].wholes, func(b string) bool { return !own[b] }) {
			down[id] = true
			for _, p := range w.nodes[id].contains {
				in(p)
			}
		}
	}
	for _, id := range first {
		own[id] = true
	}
	for _, id := range first {
		in(id)
	}
	holders := map[string]bool{}
	for more := true; more; {
		more = false
		for _, n := range w.nodes {
			if !holders[n.id] && slices.ContainsFunc(n.contains, func(p string) bool { return own[p] || holders[p] }) {
				holders[n.id], more = true, true
			}
		}
	}
	told := map[string]int{}
	for round := 1; round <= 8; round++ {
		var fresh []string
		behind := map[string][]string{}
		for _, e := range w.links {
			switch s, with, all := e.needs(w.nodes); {
			case s == "" || down[s]:
			case all:
				behind[s] = append(behind[s], with)
			case down[with]:
				fresh = append(fresh, s)
			}
		}
		gone := func(id string) bool { return down[id] }
		all := func(ids []string) bool { return !slices.ContainsFunc(ids, func(id string) bool { return !gone(id) }) }
		for s, b := range behind {
			if all(b) {
				fresh = append(fresh, s)
			}
		}
		for id, n := range w.nodes {
			if len(n.contains) == 0 {
				continue
			}
			if down[id] && n.kind != "Dashboard" {
				for _, p := range n.contains {
					if !down[p] {
						fresh = append(fresh, p)
					}
				}
			}
			if !down[id] && !holders[id] && all(n.contains) {
				fresh = append(fresh, id)
			}
		}
		for _, id := range fresh {
			down[id] = true
			for _, t := range w.things(id) {
				if !own[t] && told[t] == 0 {
					told[t] = round
				}
			}
		}
	}
	return told
}

// check asks for all that somebody is told and holds each number of it against the catalog.
func (w *weighed) check(who interface {
	SeesEverything(context.Context, auth.Principal) (bool, error)
	Sees(context.Context, auth.Principal, []string) (map[string]bool, error)
},
) (known int) {
	t := w.t
	t.Helper()
	s := NewStore(w.db, who)
	o, err := s.Overview(t.Context(), nil)
	require.NoError(t, err)
	require.Zero(t, o.More.Places, "the test can't look into those")
	name, in, page := map[string]string{}, map[string][]string{}, map[string]*Inside{}
	look := func(p Place) *Inside {
		var first *Inside
		for after := ""; ; {
			got, err := s.Place(t.Context(), nil, p.ID, after, MostThings)
			require.NoError(t, err)
			if first == nil {
				first = got
			}
			for _, m := range got.Members {
				in[p.ID] = append(in[p.ID], m.ID)
			}
			if after = got.Next; after == "" {
				page[p.ID] = first
				return first
			}
		}
	}
	for _, p := range o.Places {
		name[p.ID] = p.Name
		require.Zero(t, look(p).More.Places)
		for _, m := range in[p.ID] {
			w.nodes[m].top = p.ID
		}
		for _, i := range p.Places {
			name[i.ID] = p.Name + "/" + i.Name
			look(i)
			for _, m := range in[i.ID] {
				w.nodes[m].inner = i.ID
			}
		}
	}

	tells := map[string]bool{}
	for _, e := range w.links {
		if s, _, _ := e.needs(w.nodes); s != "" {
			tells[w.nodes[e.from].provider], tells[w.nodes[e.to].provider] = true, true
		}
	}
	says := func(ids []string) bool {
		return slices.ContainsFunc(ids, func(id string) bool { return tells[w.nodes[id].provider] })
	}
	assert.Equal(t, len(tells) > 0, o.Reads.Need)
	resting := func(what string, r Resting, n int, know bool) {
		t.Helper()
		if !know {
			assert.Nil(t, r.Depend, "%s: nothing says what rests on it", what)
			assert.Nil(t, r.Height, what)
			assert.Nil(t, r.DependUsed, what)
			return
		}
		if assert.NotNil(t, r.Depend, what) {
			known++
			assert.Equal(t, n, *r.Depend, what)
			assert.InDelta(t, math.Log10(1+float64(n))/6, *r.Height, 0.0001, what)
		}
	}
	far := func(rests map[string]int) int { return slices.Max(append(slices.Collect(maps.Values(rests)), 0)) }
	reached := func(got [][]any) map[string]int {
		out := map[string]int{}
		for _, l := range got {
			out[l[0].(string)] += l[1].(int)
		}
		return out
	}
	for _, p := range o.Places {
		rests := w.stops(in[p.ID])
		resting(p.Name, p.Resting, len(rests), says(in[p.ID]))
		resting(p.Name+" gone into", page[p.ID].Resting, len(rests), says(in[p.ID]))
		if says(in[p.ID]) {
			assert.Equal(t, far(rests), p.DependSteps, p.Name)
			want := map[string]int{}
			for id := range rests {
				if n := w.nodes[id]; n.top != "" {
					at := n.top
					if n.inner != "" {
						at += "/" + n.inner
					}
					want[at]++
				}
			}
			assert.Equal(t, want, reached(o.Reach[p.ID]), "where what rests on %s lies", p.Name)
		} else {
			assert.Empty(t, o.Reach[p.ID])
		}
		inside, outside := map[string]Place{}, page[p.ID]
		for _, i := range outside.Places {
			inside[i.ID] = i
		}
		for _, i := range p.Places {
			rests := w.stops(in[i.ID])
			var within, without int
			reach, out := map[string]int{}, map[string]int{}
			for id := range rests {
				n := w.nodes[id]
				if n.top == p.ID {
					within++
					if n.inner != "" {
						reach[n.inner]++
					}
					continue
				}
				without++
				if n.top != "" {
					out[n.top]++
				}
			}
			resting(name[i.ID], i.Resting, without, says(in[i.ID]))
			resting(name[i.ID]+" in its place", inside[i.ID].Resting, within+without, says(in[i.ID]))
			resting(name[i.ID]+" gone into", page[i.ID].Resting, within+without, says(in[i.ID]))
			if says(in[i.ID]) {
				assert.Equal(t, within, *i.Inside, name[i.ID])
				assert.Less(t, *i.Relief, height(1), name[i.ID])
				assert.Equal(t, reach, reached(outside.Reach[i.ID]), name[i.ID])
				assert.Equal(t, out, reached(outside.Out[i.ID]), name[i.ID])
			}
		}
		for _, one := range append(slices.Clone(p.Places), p) {
			for _, m := range page[one.ID].Members {
				if m.Fog == nil {
					continue
				}
				rests := w.stops([]string{m.ID})
				resting(m.ID, m.Resting, len(rests), says([]string{m.ID}))
				if m.Depend != nil {
					assert.Equal(t, far(rests), m.DependSteps, m.ID)
				}
			}
		}
	}
	w.fog(o, in, page)
	w.ties(o, page)
	return known
}

// fog holds why things aren't understood against what is known of them.
func (w *weighed) fog(o *Overview, in map[string][]string, page map[string]*Inside) {
	t := w.t
	t.Helper()
	has, all, most := map[string]map[string]bool{}, map[string]int{}, map[string]map[string]int{}
	for id, n := range w.nodes {
		if n.ground {
			has[id] = map[string]bool{"description": n.desc, "owner": n.owner, "fact": n.fact}
		}
	}
	for _, e := range w.links {
		if e.observed || e.kind == contains {
			continue
		}
		for _, a := range w.things(e.from) {
			has[a]["link"] = true
			has[a]["unread"] = has[a]["unread"] || w.nodes[e.to].stub
		}
		for _, b := range w.things(e.to) {
			has[b]["link"] = true
			has[b]["unread"] = has[b]["unread"] || w.nodes[e.from].stub
			has[b]["origin"] = has[b]["origin"] || e.kind == "DEPLOYS"
		}
	}
	for id, h := range has {
		kind := w.nodes[id].kind
		all[kind]++
		if most[kind] == nil {
			most[kind] = map[string]int{}
		}
		for reason, ok := range h {
			if ok {
				most[kind][reason]++
			}
		}
	}
	lacks := func(id string) []string {
		var out []string
		for _, reason := range Reasons {
			kind := w.nodes[id].kind
			if reason == "unread" && has[id][reason] || reason != "unread" && !has[id][reason] && most[kind][reason]*2 > all[kind] {
				out = append(out, reason)
			}
		}
		return out
	}
	understood := 0
	var count func(p Place, top bool)
	count = func(p Place, top bool) {
		clear, why := 0, map[string]int{}
		for _, id := range in[p.ID] {
			l := lacks(id)
			if len(l) == 0 {
				clear++
			}
			for _, reason := range l {
				why[reason]++
			}
		}
		if top {
			understood += clear
		}
		assert.Equal(t, clear, *p.Known, p.Name)
		got := map[string]int{}
		for _, u := range p.Unclear {
			got[u.Reason] = u.Things
		}
		assert.Equal(t, why, got, p.Name)
		for _, m := range page[p.ID].Members {
			if m.Fog != nil {
				assert.Equal(t, lacks(m.ID), m.Lacks, m.ID)
			}
		}
		for _, i := range p.Places {
			count(i, false)
		}
	}
	for _, p := range o.Places {
		count(p, true)
	}
	assert.Equal(t, understood, *o.Known)
}

// ties holds the links that are told of against those there are: none is missing and none is made up.
func (w *weighed) ties(o *Overview, page map[string]*Inside) {
	t := w.t
	t.Helper()
	want := func(at func(id string) string) map[string]string {
		n, only := map[string]int{}, map[string]bool{}
		for _, e := range w.links {
			if e.observed || e.kind == contains {
				continue
			}
			for _, from := range w.things(e.from) {
				for _, to := range w.things(e.to) {
					a, b := at(from), at(to)
					if a == "" || b == "" || a == b {
						continue
					}
					key := min(a, b) + " " + max(a, b)
					if n[key]++; n[key] == 1 {
						only[key] = true
					}
					only[key] = only[key] && installOnly(e, w.nodes)
				}
			}
		}
		out := map[string]string{}
		for key, n := range n {
			out[key] = fmt.Sprint(1+int(math.Log10(float64(n))), only[key])
		}
		return out
	}
	got := func(ties [][]any) map[string]string {
		out := map[string]string{}
		for _, l := range ties {
			key := min(l[0].(string), l[1].(string)) + " " + max(l[0].(string), l[1].(string))
			assert.NotContains(t, out, key)
			assert.LessOrEqual(t, l[2].(float64), 1.0)
			assert.Greater(t, l[2].(float64), 0.0)
			out[key] = fmt.Sprint(l[3], len(l) == 5)
		}
		return out
	}
	assert.Equal(t, want(func(id string) string { return w.nodes[id].top }), got(o.Ties))
	for id, p := range page {
		if len(p.Places) > 0 {
			assert.Equal(t, want(func(m string) string {
				if w.nodes[m].top != id {
					return ""
				}
				return w.nodes[m].inner
			}), got(p.Ties), p.Name)
			continue
		}
		alone := map[string]bool{}
		for _, m := range p.Members {
			alone[m.ID] = m.Fog != nil
		}
		assert.Equal(t, want(func(m string) string {
			if alone[m] {
				return m
			}
			return ""
		}), got(p.Ties), p.Name)
	}
}

func TestEveryNumberIsTrueOfACatalogMadeAtRandom(t *testing.T) {
	t.Parallel()
	for seed := range uint64(12) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(seed, 11)) //nolint:gosec // G404: the same catalogs each time
			w := randomly(t, r)
			w.refresh()
			require.NoError(t, markLand(t.Context(), w.db, true))
			assert.Positive(t, w.only(func(string) bool { return true }).check(everything{}))
			for _, share := range []int{0, 2, 6} {
				hidden := []string{}
				for _, id := range slices.Sorted(maps.Keys(w.nodes)) {
					if r.IntN(10) < share {
						hidden = append(hidden, id)
					}
				}
				w.only(func(id string) bool { return !slices.Contains(hidden, id) }).check(partly{hidden})

				// What somebody who sees a part is told is what they would be told if the rest had never been
				if share == 6 {
					with := w.told(partly{hidden}, nil)
					w.exec(`DELETE FROM lineage_edges WHERE replace(source_mrn, 'mrn://asset/', '') = ANY($1) OR replace(target_mrn, 'mrn://asset/', '') = ANY($1)`, hidden)
					w.exec(`DELETE FROM assets WHERE id = ANY($1)`, hidden)
					assert.Equal(t, w.told(partly{}, nil), with)
				}
			}
		})
	}
}

// randomly makes a catalog up of tables, boards with panels, services in front of deployments, installers and topics, whose source never says what reads them.
func randomly(t *testing.T, r *rand.Rand) *weighed {
	w := &weighed{catalog: newCatalogIn(t), nodes: map[string]*node{}}
	var tables, panels, services, runs, installers []string
	heads := []string{"order", "user", "merge", "note"}
	for i, n := range numbered(150, "%s") {
		schema, own := []string{"sales", "hr", "crm", "big", "big"}[i%5], heads[i/5%4]+"_"+n
		tables = append(tables, w.node("Table", "PostgreSQL", "shop."+schema+"."+own, own, true))
	}
	for i, n := range numbered(24, "%s") {
		folder := []string{"Disks", "Nets"}[i%2]
		d := w.node("Dashboard", "Grafana", strings.ToLower(folder)+"-"+n, folder+"/"+n, true)
		for _, p := range numbered(1+r.IntN(3), "%s") {
			panels = append(panels, w.node("Panel", "Grafana", strings.ToLower(folder)+"-"+n+"-"+p, folder+"/"+n+"/"+p, false))
			w.tie(d, contains, panels[len(panels)-1])
		}
	}
	// Some panels stand on another board as well
	for range 8 {
		w.tie("dashboard/grafana/"+[]string{"disks-aa", "nets-ab", "disks-ac", "nets-ad"}[r.IntN(4)], contains, panels[r.IntN(len(panels))])
	}
	for _, ns := range []string{"auth", "media", "web"} {
		holder := w.node("Namespace", "Kubernetes", "prod-"+ns, "prod/"+ns, false)
		for _, n := range numbered(8, "%s") {
			runs = append(runs, w.node("Deployment", "Kubernetes", "prod-"+ns+"-d"+n, "prod/"+ns+"/d"+n, true))
			services = append(services, w.node("Service", "Kubernetes", "prod-"+ns+"-s"+n, "prod/"+ns+"/s"+n, true))
			installers = append(installers, w.node("Kustomization", "Kubernetes", "prod-"+ns+"-k"+n, "prod/"+ns+"/k"+n, true))
			for _, id := range []string{runs[len(runs)-1], services[len(services)-1], installers[len(installers)-1]} {
				w.tie(holder, contains, id)
			}
		}
	}
	for _, n := range numbered(12, "%s") {
		w.node("Topic", "Kafka", n, n, true)
	}
	of := func(from []string) string { return from[r.IntN(len(from))] }
	for range 10 + r.IntN(60) {
		w.tie(of(tables), "FEEDS", of(tables))
	}
	for range 25 {
		w.tie(of(tables), "FOREIGN_KEY", of(tables))
		w.tie(of(tables), "FEEDS", of(panels))
		w.tie(of(services), "EXPOSES", of(runs))
	}
	for range 12 {
		w.tie(of(services), "DEPENDS_ON", of(runs))
		w.tie(of(tables), "DEPENDS_ON", of(runs))
		w.tie(of(installers), "DEPENDS_ON", of(installers))
		w.tie(of(installers), "DEPLOYS", of(runs))
	}
	for range 5 {
		w.looked(of(tables), "DATA_QUERY", of(services))
	}
	for _, n := range numbered(4, "%s") {
		stub := w.node("Table", "Other", "never."+n, n, false)
		w.nodes[stub].stub = true
		w.exec(`UPDATE assets SET is_stub = TRUE WHERE id = $1`, stub)
		w.tie(stub, "FEEDS", of(tables))
	}
	w.exec(`INSERT INTO users (id, username, name) VALUES ('11111111-1111-4111-8111-111111111111', 'u', 'u') ON CONFLICT DO NOTHING`)
	for _, id := range slices.Sorted(maps.Keys(w.nodes)) {
		n := w.nodes[id]
		if n.desc = r.IntN(10) < 6; n.desc {
			w.exec(`UPDATE assets SET description = 'x' WHERE id = $1`, id)
		}
		if n.owner = r.IntN(10) < 5; n.owner {
			w.exec(`INSERT INTO asset_owners (asset_id, user_id) VALUES ($1, '11111111-1111-4111-8111-111111111111')`, id)
		}
		if n.fact = n.kind == "Table" && r.IntN(10) < 7; n.fact {
			w.exec(`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES ($1, 'a', 'counts', '{}', 'x')`, id)
		} else if n.kind == "Table" {
			w.exec(`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES ($1, '', 'look', '{}', 'x')`, id)
		}
		if r.IntN(4) == 0 {
			w.exec(`INSERT INTO data_query_table_stats_hourly (bucket, mrn, principal_type, principal_id, audit_subject, decision, queries) VALUES (now(), 'mrn://asset/' || $1::text, 'user', 'x', 'x', 'allowed', 1)`, id)
		}
	}
	return w
}

// TestAPanelOfThreeBoardsCountsForEach lists the same catalog in two orders, as a database gives rows back in another order once some were written again.
func TestAPanelOfThreeBoardsCountsForEach(t *testing.T) {
	made := func(folders ...string) map[string]int {
		c := newCatalogIn(t)
		c.many("PostgreSQL", "shop.sales", 40, "t")
		for _, f := range folders {
			for _, n := range numbered(20, "%s") {
				c.add("Dashboard", "Grafana", strings.ToLower(f)+"-"+n, f+"/"+n)
			}
		}
		c.add("Panel", "Grafana", "shared", "shared")
		c.add("Table", "PostgreSQL", "shop.sales.source", "source")
		for _, f := range folders {
			c.link("dashboard/grafana/"+strings.ToLower(f)+"-aa", contains, "panel/grafana/shared")
		}
		c.link("table/postgresql/shop.sales.source", "FEEDS", "panel/grafana/shared")
		all := c.marked()
		out := map[string]int{}
		for name, p := range all {
			for _, l := range c.overview().Reach[p.ID] {
				for other, q := range all {
					if l[0] == q.ID {
						out[name+" "+other] += l[1].(int)
					}
				}
			}
		}
		return out
	}
	one := made("Disks", "Nets", "Flows")
	require.Equal(t, map[string]int{"shop Disks": 1, "shop Nets": 1, "shop Flows": 1}, one, "each board loses what it shows, and none of them by another")
	assert.Equal(t, one, made("Nets", "Flows", "Disks"))
}

// TestWhatNothingSaysStaysUnknown has links that say nothing of what rests on the things of a source: one names a thing of it that was never read, and one is between things of no source.
func TestWhatNothingSaysStaysUnknown(t *testing.T) {
	c := fiveSchemas(t)
	for _, n := range numbered(12, "%s") {
		c.add("Topic", "Kafka", n, n)
	}
	c.add("Topic", "Kafka", "never", "never")
	c.exec(`UPDATE assets SET is_stub = TRUE WHERE id = 'topic/kafka/never'`)
	c.link("topic/kafka/never", "FEEDS", tab("sales", 1))
	c.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'thing/by hand/hand' || n, 'hand' || n, 'mrn://asset/thing/by hand/hand' || n, 'Thing', '{}', 'test' FROM generate_series(1, 12) n`)
	c.link("thing/by hand/hand1", "FEEDS", "thing/by hand/hand2")
	checked := 0
	for name, p := range c.marked() {
		if p.Things == 12 {
			checked++
			assert.Nil(t, p.Depend, name)
		} else {
			assert.Equal(t, 0, *p.Depend, name)
		}
	}
	require.Equal(t, 2, checked)
}

// TestAPlaceThatIsNotListedIsNotSaidToHaveNothingToRead opens one of the places that are only counted, of which nothing is worked out.
func TestAPlaceThatIsNotListedIsNotSaidToHaveNothingToRead(t *testing.T) {
	c := newCatalog(t)
	for i, s := range numbered(20, "s%s") {
		c.tables("shop."+s, numbered(30-i, "t%s")...)
	}
	c.link("table/postgresql/shop.saa.taa", "FEEDS", "table/postgresql/shop.sab.taa")
	c.marked()
	require.True(t, c.overview().Reads.Need)
	in := c.place(c.ids()["sat"])
	assert.Nil(t, in.Depend)
	assert.True(t, in.Reads.Need, "links were read that say what stops with what")
}

// TestFogNeverCountsMoreThanThereIs removes things before it is worked out again what of the rest isn't understood.
func TestFogNeverCountsMoreThanThereIs(t *testing.T) {
	c := fiveSchemas(t)
	c.exec(`UPDATE assets SET description = 'x' WHERE id !~ '\.old\.'`)
	c.marked()
	c.exec(`DELETE FROM assets WHERE id ~ '\.old\.t1'`)
	c.refresh()
	for _, p := range c.overview().Places {
		for _, u := range p.Unclear {
			assert.LessOrEqual(t, u.Things, p.Things, p.Name)
		}
	}
}
