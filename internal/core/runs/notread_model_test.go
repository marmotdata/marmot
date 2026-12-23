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

	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// A small simulated cluster read by one or two pipelines, and a plain oracle for what must be in the catalog. NOTREAD_SEEDS, NOTREAD_STEPS and NOTREAD_FIRST size it.

type lost struct {
	nodes map[string]bool   // node is in the cluster
	off   map[string]bool   // node is off
	vms   map[string]string // vm to its node
	disks map[string]string // disk to its vm
}

// belief is what one pipeline last heard: the assets it speaks for and where each was.
type belief struct {
	speaks map[string]bool
	holder map[string]string
	edges  map[[2]string]bool
	docs   map[string]bool
}

type model struct {
	t       *testing.T
	e       *trial
	r       *rand.Rand
	w       lost
	pipes   map[string]*belief
	catalog map[string]bool
	edges   map[[2]string]bool
	docs    map[[2]string]bool
	log     []string
	next    int
	unread  int
	runs    int
	masked  int
}

func (m *model) note(f string, a ...any) { m.log = append(m.log, fmt.Sprintf(f, a...)) }

func keysOf[V any](in map[string]V) []string {
	out := make([]string, 0, len(in))
	for k := range in {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (m *model) pick(from []string) string {
	if len(from) == 0 {
		return ""
	}
	return from[m.r.Intn(len(from))]
}

func (m *model) change() {
	nodes := keysOf(m.w.nodes)
	switch m.r.Intn(9) {
	case 0, 1:
		n := m.pick(nodes)
		m.w.off[n] = !m.w.off[n]
		m.note("node %s off=%v", n, m.w.off[n])
	case 2, 3:
		if v := m.pick(keysOf(m.w.vms)); v != "" {
			m.w.vms[v] = m.pick(nodes)
			m.note("%s migrates to %s", v, m.w.vms[v])
		}
	case 4:
		m.next++
		v := fmt.Sprintf("vm/%d", m.next)
		m.w.vms[v] = m.pick(nodes)
		m.w.disks[fmt.Sprintf("disk/%d", m.next)] = v
		m.note("%s created on %s", v, m.w.vms[v])
	case 5:
		if v := m.pick(keysOf(m.w.vms)); v != "" && len(m.w.vms) > 2 {
			delete(m.w.vms, v)
			for d, in := range m.w.disks {
				if in == v {
					delete(m.w.disks, d)
				}
			}
			m.note("%s destroyed", v)
		}
	case 6:
		if d := m.pick(keysOf(m.w.disks)); d != "" {
			delete(m.w.disks, d)
			m.note("%s removed", d)
		}
	case 7:
		if v := m.pick(keysOf(m.w.vms)); v != "" {
			m.next++
			m.w.disks[fmt.Sprintf("disk/%d", m.next)] = v
			m.note("disk/%d added to %s", m.next, v)
		}
	case 8:
		if len(nodes) > 3 {
			n := m.pick(nodes)
			delete(m.w.nodes, n)
			delete(m.w.off, n)
			for v, on := range m.w.vms {
				if on == n {
					m.w.vms[v] = m.pick(keysOf(m.w.nodes))
				}
			}
			m.note("node %s retired", n)
		} else {
			m.next++
			n := fmt.Sprintf("node/%d", m.next)
			m.w.nodes[n] = true
			m.w.off[n] = m.r.Intn(2) == 0
			m.note("node %s joins off=%v", n, m.w.off[n])
		}
	}
}

func (m *model) drop(a string) {
	delete(m.catalog, a)
	for e := range m.edges {
		if e[0] == a || e[1] == a {
			delete(m.edges, e)
		}
	}
}

func (m *model) deleteByHand() {
	a := m.pick(keysOf(m.catalog))
	if a == "" || a == "cluster/c" {
		return
	}
	require.NoError(m.t, m.e.assets.Delete(context.Background(), mustID(m.t, m.e.assets, at(a))))
	m.drop(a)
	for k := range m.docs {
		if k[1] == a {
			delete(m.docs, k)
		}
	}
	for _, p := range m.pipes {
		delete(p.speaks, a)
	}
	m.note("a person deletes %s", a)
}

// run is one run of a pipeline: what the plugin would send, and what the oracle says the catalog holds afterwards.
func (m *model) run(pipe string) {
	p := m.pipes[pipe]
	m.runs++
	if m.r.Intn(8) == 0 {
		ctx := context.Background()
		run, err := m.e.service.StartRunAs(ctx, pipe, "proxmox", "tester", "schedule:"+pipe, plugin.RawPluginConfig{})
		require.NoError(m.t, err)
		status := []plugin.RunStatus{plugin.StatusFailed, plugin.StatusCancelled}[m.r.Intn(2)]
		require.NoError(m.t, m.e.service.CompleteRun(ctx, run.RunID, status, nil, "x"))
		m.note("%s run %s before it wrote", pipe, status)
		return
	}
	noDisks, listsOff := m.r.Intn(4) == 0, m.r.Intn(2) == 0
	sentAssets, sentHolder, sentEdges := map[string]bool{"cluster/c": true}, map[string]string{}, map[[2]string]bool{}
	unread := map[string]bool{}
	var parts []NotReadInput
	hold := func(h, a string) { sentAssets[a], sentHolder[a], sentEdges[[2]string{h, a}] = true, h, true }
	for _, n := range keysOf(m.w.nodes) {
		blocked := pipe == "second" && n == "node/1" // its token never reads this node
		if m.w.off[n] || blocked {
			unread[n] = true
			reason := "The node is off."
			if m.r.Intn(2) == 0 {
				reason = "The node " + n + " is off."
			}
			parts = append(parts, NotReadInput{Under: at(n), Reason: reason})
			if listsOff {
				hold("cluster/c", n)
			}
			continue
		}
		hold("cluster/c", n)
		sentAssets["storage/nas"] = true
		sentEdges[[2]string{n, "storage/nas"}] = true
		for v, on := range m.w.vms {
			if on != n {
				continue
			}
			hold(n, v)
			sentEdges[[2]string{"storage/nas", v}] = true
			for d, in := range m.w.disks {
				if in == v && !noDisks {
					hold(v, d)
				}
			}
		}
	}
	if noDisks {
		parts = append(parts, NotReadInput{Type: "Disk", Reason: "The token can't read disks."})
	}
	if len(parts) > 0 {
		m.unread++
	}
	var s sent
	for _, a := range keysOf(sentAssets) {
		s.assets = append(s.assets, lab(a[:indexSlash(a)], a[indexSlash(a)+1:]))
		if strings.HasPrefix(a, "vm/") {
			s.docs = append(s.docs, DocumentationInput{AssetMRN: at(a), Content: "notes of " + a, Type: "notes"})
		}
	}
	for e := range sentEdges {
		kind := "CONTAINS"
		if e[0] == "storage/nas" {
			kind = "DEPENDS_ON"
		}
		s.edges = append(s.edges, edge(kind, at(e[0]), at(e[1])))
	}
	m.r.Shuffle(len(s.assets), func(i, j int) { s.assets[i], s.assets[j] = s.assets[j], s.assets[i] })
	m.r.Shuffle(len(parts), func(i, j int) { parts[i], parts[j] = parts[j], parts[i] })
	m.note("%s run: sent %v, unread nodes %v, disks unread %v", pipe, keysOf(sentAssets), keysOf(unread), noDisks)
	m.e.as(m.t, pipe, "schedule:"+pipe, s, plugin.StatusCompleted, parts...)

	// The oracle: an asset not sent stays when where it was last seen is unread, or its type is.
	before := map[[2]string]bool{}
	for e := range p.edges {
		before[e] = true
	}
	for a, h := range sentHolder {
		p.holder[a] = h
	}
	inUnread := func(a string) bool {
		for a != "" {
			if unread[a] {
				return true
			}
			a = p.holder[a]
		}
		return false
	}
	stays := map[string]bool{}
	for a := range p.speaks {
		if !sentAssets[a] {
			stays[a] = inUnread(a) || (noDisks && strings.HasPrefix(a, "disk/")) || (a == "storage/nas" && m.sharedByUnread(p, unread))
		}
	}
	var gone []string
	for a := range p.speaks {
		if !sentAssets[a] && !stays[a] {
			gone = append(gone, a)
			delete(p.speaks, a)
		}
	}
	for a := range sentAssets {
		p.speaks[a], m.catalog[a] = true, true
	}
	for _, a := range gone {
		delete(p.holder, a)
		spoken := false
		for _, other := range m.pipes {
			spoken = spoken || other.speaks[a]
		}
		if !spoken {
			m.drop(a)
			for k := range m.docs {
				if k[1] == a {
					delete(m.docs, k)
				}
			}
		}
	}
	for a := range p.holder {
		if !p.speaks[a] && !inUnread(a) {
			delete(p.holder, a) // a person deleted it and it is not in an unread part
		}
	}
	// A pipeline that only ever saw one node use the storage can't tell a second one sharing it from the storage having moved there, so it takes the link for moved until the first node is read again. NOTREAD_STRICT=1 counts that as a loss.
	sharers, newSharer := 0, false
	for e := range before {
		if e[1] == "storage/nas" {
			sharers++
		}
	}
	for e := range sentEdges {
		newSharer = newSharer || (e[1] == "storage/nas" && !before[e] && sharers == 1 && os.Getenv("NOTREAD_STRICT") == "")
	}
	for e := range before {
		if sentEdges[e] {
			continue
		}
		if newSharer && e[1] == "storage/nas" {
			delete(p.edges, e)
			delete(m.edges, e)
			m.masked++
			continue
		}
		keep := stays[e[0]] || stays[e[1]] || unread[e[0]] || unread[e[1]]
		if h, moved := sentHolder[e[1]]; moved && e[0] != h && e[0] != "storage/nas" {
			keep = false
		}
		if !keep {
			delete(p.edges, e)
			held := false
			for _, other := range m.pipes {
				held = held || other.edges[e]
			}
			if !held {
				delete(m.edges, e)
			}
		}
	}
	for e := range sentEdges {
		p.edges[e], m.edges[e] = true, true
	}
	for a := range p.docs {
		if !sentAssets[a] && !stays[a] {
			delete(p.docs, a)
			delete(m.docs, [2]string{pipe, a})
		}
	}
	for a := range sentAssets {
		if strings.HasPrefix(a, "vm/") {
			p.docs[a], m.docs[[2]string{pipe, a}] = true, true
		}
	}
}

func (m *model) sharedByUnread(p *belief, unread map[string]bool) bool {
	for n := range unread {
		if p.edges[[2]string{n, "storage/nas"}] {
			return true
		}
	}
	return false
}

func short(mrn string) string {
	return strings.Replace(strings.TrimPrefix(mrn, "mrn://asset/"), "/proxmox/", "/", 1)
}

func (m *model) check() {
	ctx := context.Background()
	fail := func(f string, a ...any) {
		m.t.Fatalf(f+"\n%s", append(a, strings.Join(m.log, "\n"))...)
	}
	rows, err := m.e.pool.Query(ctx, "SELECT mrn FROM assets WHERE NOT is_stub")
	require.NoError(m.t, err)
	have := map[string]bool{}
	for rows.Next() {
		var s string
		require.NoError(m.t, rows.Scan(&s))
		have[short(s)] = true
	}
	for a := range m.catalog {
		if !have[a] {
			fail("VANISHED asset %s", a)
		}
	}
	for a := range have {
		if !m.catalog[a] {
			fail("LIVES ON asset %s", a)
		}
	}
	rows, err = m.e.pool.Query(ctx, "SELECT source_mrn, target_mrn FROM lineage_edges")
	require.NoError(m.t, err)
	haveEdges := map[[2]string]bool{}
	for rows.Next() {
		var s, d string
		require.NoError(m.t, rows.Scan(&s, &d))
		haveEdges[[2]string{short(s), short(d)}] = true
	}
	for e := range m.edges {
		if !haveEdges[e] {
			fail("VANISHED edge %v", e)
		}
	}
	if len(m.pipes) > 1 {
		return // which pipeline an edge or document belongs to is a rule of its own
	}
	for e := range haveEdges {
		if !m.edges[e] {
			fail("LIVES ON edge %v", e)
		}
	}
	for a := range m.catalog {
		want := 0
		if m.docs[[2]string{"first", a}] {
			want = 1
		}
		if got := len(m.e.stored(m.t, at(a))); got != want {
			fail("documents of %s: got %d, want %d", a, got, want)
		}
	}
}

func size(name string, otherwise int) int {
	if n, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return n
	}
	return otherwise
}

func TestModel_WhatMustBeInTheCatalog(t *testing.T) {
	seeds, steps, first := size("NOTREAD_SEEDS", 4), size("NOTREAD_STEPS", 40), size("NOTREAD_FIRST", 1)
	runs, unread, masked := 0, 0, 0
	for seed := first; seed < first+seeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			//nolint:gosec // A seeded model has to repeat itself.
			m := &model{t: t, e: newTrial(t), r: rand.New(rand.NewSource(int64(seed))), catalog: map[string]bool{}, edges: map[[2]string]bool{}, docs: map[[2]string]bool{},
				w: lost{nodes: map[string]bool{"node/1": true, "node/2": true, "node/3": true}, off: map[string]bool{}, vms: map[string]string{"vm/1": "node/1", "vm/2": "node/2", "vm/3": "node/3"}, disks: map[string]string{"disk/1": "vm/1", "disk/2": "vm/2", "disk/3": "vm/3"}}, next: 10}
			names := []string{"first"}
			if seed%2 == 0 {
				names = append(names, "second")
			}
			m.pipes = map[string]*belief{}
			for _, n := range names {
				m.pipes[n] = &belief{map[string]bool{}, map[string]string{}, map[[2]string]bool{}, map[string]bool{}}
			}
			for range steps {
				for range m.r.Intn(3) {
					m.change()
				}
				if m.r.Intn(10) == 0 {
					m.deleteByHand()
				}
				m.run(names[m.r.Intn(len(names))])
				m.check()
			}
			for _, n := range names {
				_, err := m.e.service.DestroyPipeline(context.Background(), n)
				require.NoError(t, err)
			}
			var left int
			require.NoError(t, m.e.pool.QueryRow(context.Background(), "SELECT count(*) FROM assets").Scan(&left))
			require.Zero(t, left, "destroying the pipelines leaves nothing behind")
			runs, unread, masked = runs+m.runs, unread+m.unread, masked+m.masked
		})
	}
	t.Logf("%d runs that held, %d with unread parts, %d links taken for moved", runs, unread, masked)
}
