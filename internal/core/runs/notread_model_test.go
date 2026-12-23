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
	pools map[string]bool   // pool is in the cluster
	in    map[string]string // vm to its pool, when it has one

	cluster, storage string
	bucket           bool // it has bucket/x, which both of one person's systems can reach and whose MRN never holds a zone
}

func newCluster(cluster, storage string, first int) *lost {
	w := &lost{nodes: map[string]bool{}, off: map[string]bool{}, vms: map[string]string{}, disks: map[string]string{}, pools: map[string]bool{}, in: map[string]string{}, cluster: cluster, storage: storage, bucket: true}
	pool := fmt.Sprintf("pool/%d", first)
	w.pools[pool] = true
	for i := first; i < first+3; i++ {
		node, vm := fmt.Sprintf("node/%d", i), fmt.Sprintf("vm/%d", i)
		w.nodes[node], w.vms[vm], w.disks[fmt.Sprintf("disk/%d", i)], w.in[vm] = true, node, vm, pool
	}
	return w
}

// belief is what one pipeline last heard: the assets it speaks for and where each was.
type belief struct {
	speaks map[string]bool
	holder map[string]string
	edges  map[[2]string]bool
	docs   map[string]bool

	pipeline, owner, zone string
	w                     *lost
	// flat is a setting that leaves nodes and pools out, so nothing says where a guest is. It is turned off once, in a run that may not read everything.
	flat, wasFlat bool
	// guessed are the assets that were kept because they may be in an unread part. They stay as uncertain until a run sends them.
	guessed map[string]bool
	// changed says the source changed since this pipeline last read it.
	changed bool
}

func newBelief(pipeline, owner, zone string, w *lost) *belief {
	return &belief{map[string]bool{}, map[string]string{}, map[[2]string]bool{}, map[string]bool{}, pipeline, owner, zone, w, false, false, map[string]bool{}, false}
}

// at is the MRN the pipeline gives an asset now.
func (p *belief) at(a string) string {
	if p.zone == "" || strings.HasPrefix(a, "bucket/") {
		return at(a)
	}
	return inZone(at(a), p.zone)
}

func (m *model) ownerRuns(p *belief) string {
	if p.zone == "" {
		return p.owner
	}
	return p.owner + "/" + p.zone
}

type model struct {
	t       *testing.T
	e       *trial
	r       *rand.Rand
	w       *lost // the source that changes next
	pipes   map[string]*belief
	catalog map[string]bool
	edges   map[[2]string]bool
	docs    map[[2]string]bool
	log     []string
	next    int
	unread  int
	runs    int
	masked  int
	longer  int               // assets that stayed though earlier runs told they were elsewhere
	mrns    map[string]string // the MRN each asset has in the catalog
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
	for _, p := range m.pipes {
		p.changed = p.changed || p.w == m.w
	}
	switch m.r.Intn(12) {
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
			delete(m.w.in, v)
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
	case 9:
		if p := m.pick(keysOf(m.w.pools)); p != "" {
			delete(m.w.pools, p)
			for v, in := range m.w.in {
				if in == p {
					delete(m.w.in, v)
				}
			}
			m.note("%s removed", p)
		}
	case 10:
		m.next++
		p := fmt.Sprintf("pool/%d", m.next)
		m.w.pools[p] = true
		for _, v := range keysOf(m.w.vms) {
			if m.r.Intn(2) == 0 {
				m.w.in[v] = p
			}
		}
		m.note("%s made", p)
	case 11:
		m.w.bucket = !m.w.bucket
		m.note("%s bucket=%v", m.w.cluster, m.w.bucket)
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
	if a == "" || strings.HasPrefix(a, "cluster/") {
		return
	}
	require.NoError(m.t, m.e.assets.Delete(context.Background(), m.id(a)))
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
	w := p.w
	m.runs++
	if m.r.Intn(8) == 0 {
		ctx := context.Background()
		run, err := m.e.service.StartRunAs(ctx, p.pipeline, "proxmox", "tester", m.ownerRuns(p), plugin.RawPluginConfig{})
		require.NoError(m.t, err)
		status := []plugin.RunStatus{plugin.StatusFailed, plugin.StatusCancelled}[m.r.Intn(2)]
		require.NoError(m.t, m.e.service.CompleteRun(ctx, run.RunID, status, nil, "x"))
		m.note("%s run %s before it wrote", pipe, status)
		return
	}
	noDisks, noGuests, perNode, underCluster, listsOff := m.r.Intn(4) == 0, m.r.Intn(5) == 0, m.r.Intn(2) == 0, m.r.Intn(2) == 0, m.r.Intn(2) == 0
	sentAssets, sentHolder, sentEdges := map[string]bool{w.cluster: true}, map[string]string{}, map[[2]string]bool{}
	unread, noGuestsOn := map[string]bool{}, map[string]bool{}
	var parts []NotReadInput
	hold := func(h, a string) { sentAssets[a], sentHolder[a], sentEdges[[2]string{h, a}] = true, h, true }
	for pool := range w.pools {
		if !p.flat {
			hold(w.cluster, pool)
		}
	}
	if w.bucket {
		hold(w.cluster, "bucket/x")
	}
	for _, n := range keysOf(w.nodes) {
		blocked := pipe == "second" && n == "node/1" // its token never reads this node
		if w.off[n] || blocked {
			unread[n] = true
			reason := "The node is off."
			if m.r.Intn(2) == 0 {
				reason = "The node " + n + " is off."
			}
			parts = append(parts, NotReadInput{Under: p.at(n), Reason: reason})
			if listsOff && !p.flat {
				hold(w.cluster, n)
			}
			continue
		}
		sentAssets[w.storage] = true
		if !p.flat {
			hold(w.cluster, n)
			sentEdges[[2]string{n, w.storage}] = true
		}
		if noGuests && perNode {
			noGuestsOn[n] = true
			parts = append(parts, NotReadInput{Under: p.at(n), Type: "VM", Reason: "The token can't read guests."})
		}
		for v, on := range w.vms {
			if on != n || noGuests {
				continue
			}
			sentAssets[v] = true
			if !p.flat {
				hold(n, v)
			}
			if in := w.in[v]; in != "" && !p.flat {
				sentEdges[[2]string{in, v}] = true
			}
			sentEdges[[2]string{w.storage, v}] = true
			for d, in := range w.disks {
				if in == v && !noDisks {
					hold(v, d)
				}
			}
		}
	}
	if noDisks {
		parts = append(parts, NotReadInput{Type: "Disk", Reason: "The token can't read disks."})
	}
	if noGuests && !perNode {
		parts = append(parts, NotReadInput{Type: "VM", Reason: "The token can't read guests."})
	}
	if underCluster {
		for i := range parts {
			if parts[i].Type != "" && parts[i].Under == "" {
				parts[i].Under = p.at(w.cluster)
			}
		}
	}
	if len(parts) > 0 {
		m.unread++
	}
	var s sent
	for _, a := range keysOf(sentAssets) {
		in := lab(a[:indexSlash(a)], a[indexSlash(a)+1:])
		mrn := p.at(a)
		in.MRN = &mrn
		s.assets = append(s.assets, in)
		if strings.HasPrefix(a, "vm/") {
			s.docs = append(s.docs, DocumentationInput{AssetMRN: p.at(a), Content: "notes of " + a, Type: "notes"})
		}
	}
	for e := range sentEdges {
		kind := "CONTAINS"
		if e[0] == w.storage {
			kind = "DEPENDS_ON"
		}
		s.edges = append(s.edges, edge(kind, p.at(e[0]), p.at(e[1])))
	}
	m.r.Shuffle(len(s.assets), func(i, j int) { s.assets[i], s.assets[j] = s.assets[j], s.assets[i] })
	m.r.Shuffle(len(parts), func(i, j int) { parts[i], parts[j] = parts[j], parts[i] })
	m.note("%s run as %s: sent %v, unread nodes %v, disks unread %v, guests unread %v, under the cluster %v, flat %v", pipe, m.ownerRuns(p), keysOf(sentAssets), keysOf(unread), noDisks, noGuests, underCluster, p.flat)
	p.changed = false
	response := m.e.as(m.t, p.pipeline, m.ownerRuns(p), s, plugin.StatusCompleted, parts...)
	m.note("  removed %v, warned %q", response.StaleEntitiesRemoved, response.Warnings)

	// The oracle: an asset not sent stays when where it was last seen is unread, or its type is.
	before := map[[2]string]bool{}
	for e := range p.edges {
		before[e] = true
	}
	// placed says earlier runs told which node an asset is on, or that it is not on one.
	placed, told := map[string]bool{}, false
	for e := range p.edges {
		told = told || strings.HasPrefix(e[0], "node/")
	}
	for a := range p.speaks {
		top, onNode := a, strings.HasPrefix(a, "node/")
		for p.holder[top] != "" {
			top = p.holder[top]
			onNode = onNode || strings.HasPrefix(top, "node/")
		}
		placed[a] = onNode || (told && !strings.HasPrefix(top, "vm/") && !strings.HasPrefix(top, "disk/") && a != w.storage)
	}
	for a, h := range sentHolder {
		p.holder[a] = h
	}
	// Guests named node by node are only unread on those nodes: one whose node is gone was not in any of them as far as Marmot knows.
	inUnread := func(a string) bool {
		for a != "" {
			if unread[a] || (noGuests && strings.HasPrefix(a, "vm/") && !sentAssets[a] && (!perNode || noGuestsOn[p.holder[a]])) {
				return true
			}
			a = p.holder[a]
		}
		return false
	}
	stays := map[string]bool{}
	for a := range p.speaks {
		if !sentAssets[a] {
			stays[a] = inUnread(a) || (noDisks && strings.HasPrefix(a, "disk/")) || (a == w.storage && m.sharedByUnread(p, unread))
		}
	}
	// Where nothing ever said where an asset is, it has to stay while it is there and could not be read. While anything could not be read any other may stay too, since keeping too long is no loss, and a run that reads everything removes them. How many do is counted.
	maybe := map[string]bool{}
	var have map[[2]string]bool
	if len(parts) > 0 {
		var there map[string]bool
		there, have = m.lastRun()
		off := func(v string) bool { return noGuests || w.off[w.vms[v]] }
		for a := range p.speaks {
			if sentAssets[a] || stays[a] {
				continue
			}
			if placed[a] && !p.guessed[a] {
				if there[a] {
					maybe[a], stays[a] = true, true
					m.longer++
				}
				continue
			}
			_, isGuest := w.vms[a]
			in, isDisk := w.disks[a]
			if (isGuest && off(a)) || (isDisk && (noDisks || off(in))) {
				stays[a] = true
				maybe[a] = true
				continue
			}
			maybe[a], stays[a] = true, there[a]
		}
	}
	for a := range p.speaks {
		if sentAssets[a] || !stays[a] {
			delete(p.guessed, a)
		} else if maybe[a] {
			p.guessed[a] = true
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
	// What is inside something that is gone is still known to be there, so only the places of what is itself gone are forgotten.
	needed := map[string]bool{}
	for a := range p.speaks {
		for ; a != "" && !needed[a]; a = p.holder[a] {
			needed[a] = true
		}
	}
	for a := range p.holder {
		if !needed[a] {
			delete(p.holder, a)
		}
	}
	// A pipeline that only ever saw one node use the storage can't tell a second one sharing it from the storage having moved there, so it takes the link for moved until the first node is read again. NOTREAD_STRICT=1 counts that as a loss.
	sharers, newSharer := 0, false
	for e := range before {
		if e[1] == w.storage {
			sharers++
		}
	}
	for e := range sentEdges {
		newSharer = newSharer || (e[1] == w.storage && !before[e] && sharers == 1 && os.Getenv("NOTREAD_STRICT") == "")
	}
	for e := range before {
		if sentEdges[e] {
			continue
		}
		if newSharer && e[1] == w.storage {
			delete(p.edges, e)
			delete(m.edges, e)
			m.masked++
			continue
		}
		keep := stays[e[0]] || stays[e[1]] || unread[e[0]] || unread[e[1]]
		if h, moved := sentHolder[e[1]]; moved && e[0] != h && e[0] != w.storage && !strings.HasPrefix(e[0], "pool/") {
			keep = false
		}
		if strings.HasPrefix(e[0], "pool/") && w.in[e[1]] != "" && sentAssets[e[1]] {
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
	if len(maybe) > 0 {
		// The links of such an asset are as uncertain as it is.
		for e := range before {
			if maybe[e[0]] || maybe[e[1]] {
				if have[e] {
					p.edges[e], m.edges[e] = true, true
				} else {
					delete(p.edges, e)
					delete(m.edges, e)
				}
			}
		}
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

// lastRun lists the assets and links the last run still speaks for that are in the catalog, which one a person deleted is not.
func (m *model) lastRun() (map[string]bool, map[[2]string]bool) {
	found, err := m.e.pool.Query(context.Background(), `SELECT entity_mrn FROM run_checkpoints WHERE operation <> 'deleted' AND run_id = (SELECT id FROM runs ORDER BY started_at DESC LIMIT 1)
		AND (entity_mrn IN (SELECT mrn FROM assets WHERE NOT is_stub) OR entity_mrn IN (SELECT 'lineage:' || lower(type) || ':' || source_mrn || ' -> ' || target_mrn FROM lineage_edges))`)
	require.NoError(m.t, err)
	assets, links := map[string]bool{}, map[[2]string]bool{}
	for found.Next() {
		var key string
		require.NoError(m.t, found.Scan(&key))
		if _, source, target, ok := parseLineageCheckpointKey(key); ok {
			links[[2]string{short(source), short(target)}] = true
		} else {
			assets[short(key)] = true
		}
	}
	require.NoError(m.t, found.Err())
	return assets, links
}

func (m *model) sharedByUnread(p *belief, unread map[string]bool) bool {
	for n := range unread {
		if p.edges[[2]string{n, p.w.storage}] {
			return true
		}
	}
	return false
}

func short(mrn string) string {
	parsed := mrnOf(mrn)
	return parsed.Type + "/" + parsed.Name
}

func (m *model) id(a string) string { return mustID(m.t, m.e.assets, m.mrns[a]) }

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
		m.mrns[short(s)] = s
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
		if got := len(m.e.stored(m.t, m.mrns[a])); got != want {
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
	runs, unread, masked, longer := 0, 0, 0, 0
	for seed := first; seed < first+seeds; seed++ {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			//nolint:gosec // A seeded model has to repeat itself.
			m := &model{t: t, e: newTrial(t), r: rand.New(rand.NewSource(int64(seed))), catalog: map[string]bool{}, edges: map[[2]string]bool{}, docs: map[[2]string]bool{}, mrns: map[string]string{}, next: 20}
			home := newCluster("cluster/c", "storage/nas", 1)
			sources := []*lost{home}
			m.pipes = map[string]*belief{"first": newBelief("first", "schedule:1", "", home)}
			if seed%3 == 0 {
				m.pipes["second"] = newBelief("second", "schedule:2", "", home)
			}
			if seed%3 == 2 {
				m.pipes["first"].flat, m.pipes["first"].wasFlat = true, true
			}
			names := keysOf(m.pipes)
			for range steps {
				for range m.r.Intn(3) {
					m.w = sources[m.r.Intn(len(sources))]
					m.change()
				}
				if m.r.Intn(10) == 0 {
					m.deleteByHand()
				}
				if p := m.pipes["first"]; p.flat && len(p.speaks) > 0 && m.r.Intn(8) == 0 {
					p.flat = false
					m.note("nodes and pools are shown from now on")
				}
				m.run(names[m.r.Intn(len(names))])
				m.check()
			}
			for _, n := range []string{"first", "second"} {
				_, err := m.e.service.DestroyPipeline(context.Background(), n)
				require.NoError(t, err)
			}
			var left int
			require.NoError(t, m.e.pool.QueryRow(context.Background(), "SELECT count(*) FROM assets").Scan(&left))
			require.Zero(t, left, "destroying the pipelines leaves nothing behind")
			runs, unread, masked, longer = runs+m.runs, unread+m.unread, masked+m.masked, longer+m.longer
		})
	}
	t.Logf("%d runs that held, %d with unread parts, %d links taken for moved, %d assets kept longer than needed", runs, unread, masked, longer)
}
