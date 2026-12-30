package runs

import (
	"context"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// By the tester of "not read", on guesses: filters, renames, zones, two pipelines, links and documents.

// The filter left the namespace b out with its links, and is lifted in the run that can't read b.
func TestHolders2_AFilterOnTheNamespaceIsLiftedWhileItIsUnread(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "ns/a", "pod/1", "pod/2"}, [2]string{"cluster/c", "ns/a"}, [2]string{"ns/a", "pod/1"}))
	e.ok(t, podsOfA(), nsB)
	assert.True(t, e.has(t, at("pod/2")), "nothing said where the pod is")
}

func TestHolders2_ANodeRenamedInTheSourceWhileItIsOff(t *testing.T) {
	t.Parallel()
	off := NotReadInput{Under: at("node/b2"), Reason: "The node b2 is off."}
	guest := NotReadInput{Under: at("vm/1"), Reason: off.Reason}
	before := func() sent {
		return things([]string{"cluster/c", "node/a", "node/b", "vm/1"}, [2]string{"cluster/c", "node/a"}, [2]string{"cluster/c", "node/b"}, [2]string{"node/b", "vm/1"})
	}
	listed := func() sent {
		s := things([]string{"cluster/c", "node/a", "node/b2"}, [2]string{"cluster/c", "node/a"}, [2]string{"cluster/c", "node/b2"})
		s.assets[2].PreviousMRNs = []string{at("node/b")}
		return s
	}
	unlisted := func() sent { return things([]string{"cluster/c", "node/a"}, [2]string{"cluster/c", "node/a"}) }
	for name, tc := range map[string]struct {
		s     sent
		parts []NotReadInput
	}{"listed with its previous MRN": {listed(), []NotReadInput{off}}, "guest named too": {unlisted(), []NotReadInput{off, guest}}, "only the new name": {unlisted(), []NotReadInput{off}}} {
		t.Run(name, func(t *testing.T) {
			e := newTrial(t)
			e.ok(t, before())
			for range 2 {
				e.ok(t, tc.s, tc.parts...)
				assert.True(t, e.has(t, at("vm/1")))
			}
		})
	}
}

func TestHolders2_AZoneAndNamespacesAppearInOneUnreadRun(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.as(t, "lab", "user:1", flatPods(), plugin.StatusCompleted)
	b := NotReadInput{Under: inZone(at("ns/b"), "home"), Reason: "The namespace b can't be read."}
	bPods := b
	bPods.Type = "pod"
	for run, part := range []NotReadInput{b, bPods, b} {
		e.as(t, "lab", "user:1/home", zoned(podsOfA(), "home"), plugin.StatusCompleted, part)
		assert.True(t, e.has(t, at("pod/2")), "run %d", run+1)
	}
	full := podsOfA()
	full.assets = append(full.assets, lab("pod", "2"))
	full.edges = append(full.edges, edge("CONTAINS", at("ns/b"), at("pod/2")))
	e.as(t, "lab", "user:1/home", zoned(full, "home"), plugin.StatusCompleted)
	e.as(t, "lab", "user:1/home", zoned(podsOfA(), "home"), plugin.StatusCompleted)
	assert.False(t, e.has(t, at("pod/2")))
	assert.False(t, e.has(t, inZone(at("pod/2"), "home")))
}

func TestHolders2_AGuessOfOnePipelineAndAReadOfAnother(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, flatPods())
	e.as(t, "other", "schedule:2", flatPods(), plugin.StatusCompleted)
	for range 2 {
		e.ok(t, podsOfA(), nsB)
		e.as(t, "other", "schedule:2", podsOfA(), plugin.StatusCompleted)
		assert.True(t, e.has(t, at("pod/2")))
	}
	_, err := e.service.DestroyPipeline(context.Background(), "other")
	require.NoError(t, err)
	assert.True(t, e.has(t, at("pod/2")))
	e.ok(t, podsOfA())
	assert.False(t, e.has(t, at("pod/2")))
}

func TestHolders2Model(t *testing.T) {
	t.Parallel()
	seeds, steps, first := size("NOTREAD_SEEDS", 3), size("NOTREAD_STEPS", 15), size("NOTREAD_FIRST", 1)
	runs, partly := 0, 0
	for seed := first; seed < first+seeds; seed++ {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			//nolint:gosec // A seeded model has to repeat itself.
			r := rand.New(rand.NewSource(int64(seed)))
			e := newTrial(t)
			w := kube{map[string]string{"ns/a": "region/x", "ns/b": "region/x", "ns/c": "region/y"}, map[string]string{}, map[string]string{}}
			for i, n := range []string{"ns/a", "ns/b", "ns/c", "ns/a", "ns/b"} {
				p := fmt.Sprint("pod/", i+1)
				w.ns[p], w.vol[fmt.Sprint("vol/", i+1)] = n, p
			}
			next := 10
			owed := map[string]bool{} // in the catalog, and unread ever since it was sent
			showNS, showRegion := r.Intn(2) == 0, r.Intn(2) == 0
			filtered := map[string]bool{} // namespaces a filter leaves out, with their links
			var log []string
			for range steps {
				switch r.Intn(8) {
				case 6:
					n := keysOf(w.region)[r.Intn(3)]
					// NOTREAD_FILTER=0 leaves out the filter, whose fault has its own test.
					filtered[n] = !filtered[n] && size("NOTREAD_FILTER", 1) == 1
				case 7: // a person deletes a pod
					if p := keysOf(w.ns)[r.Intn(len(w.ns))]; e.has(t, at(p)) {
						require.NoError(t, e.assets.Delete(context.Background(), mustID(t, e.assets, at(p))))
						delete(owed, p)
						log = append(log, "a person deletes "+p)
					}
				case 0:
					showNS = !showNS
				case 1:
					showRegion = !showRegion
				case 2: // a pod moves, and until it is sent again nothing is promised for it
					pods := keysOf(w.ns)
					p := pods[r.Intn(len(pods))]
					w.ns[p] = keysOf(w.region)[r.Intn(3)]
					delete(owed, p)
					for v, in := range w.vol {
						if in == p {
							delete(owed, v)
						}
					}
					log = append(log, p+" moves to "+w.ns[p])
				case 3:
					next++
					p := fmt.Sprint("pod/", next)
					w.ns[p], w.vol[fmt.Sprint("vol/", next)] = keysOf(w.region)[r.Intn(3)], p
				case 4:
					if pods := keysOf(w.ns); len(pods) > 3 {
						p := pods[r.Intn(len(pods))]
						delete(w.ns, p)
						delete(owed, p)
						for v, in := range w.vol {
							if in == p {
								delete(w.vol, v)
								delete(owed, v)
							}
						}
						log = append(log, p+" deleted")
					}
				}
				unread := map[string]bool{} // of pods and volumes
				var parts []NotReadInput
				hide := func(nsToo func(string) bool) {
					for p, n := range w.ns {
						if nsToo(n) {
							unread[p] = true
						}
					}
				}
				reason := "R."
				switch how := r.Intn(8); how {
				case 0, 1:
				case 2:
					parts = append(parts, NotReadInput{Type: "pod", Reason: reason})
					hide(func(string) bool { return true })
				case 3:
					parts = append(parts, NotReadInput{Type: "vol", Reason: reason})
					for v := range w.vol {
						unread[v] = true
					}
				case 4:
					x := []string{"region/x", "region/y"}[r.Intn(2)]
					part := NotReadInput{Under: at(x), Reason: reason}
					if r.Intn(2) == 0 {
						part.Type = "pod"
					}
					parts = append(parts, part)
					hide(func(n string) bool { return w.region[n] == x })
				default:
					for _, n := range keysOf(w.region) {
						if r.Intn(2) == 0 {
							part := NotReadInput{Under: at(n), Reason: reason}
							if r.Intn(2) == 0 {
								part.Type = "pod"
							}
							parts = append(parts, part)
							hide(func(m string) bool { return m == n })
						}
					}
				}
				for v, p := range w.vol {
					unread[v] = unread[v] || unread[p]
				}
				assets, links := []string{"cluster/c"}, [][2]string{}
				if showRegion {
					assets = append(assets, "region/x", "region/y")
				}
				for _, n := range keysOf(w.region) {
					if showNS && !filtered[n] {
						assets = append(assets, n)
						if showRegion {
							links = append(links, [2]string{w.region[n], n})
						}
					}
				}
				for _, p := range keysOf(w.ns) {
					if !unread[p] {
						assets = append(assets, p)
						switch {
						case showNS && filtered[w.ns[p]]: // The filter drops the link with the namespace.
						case showNS:
							links = append(links, [2]string{w.ns[p], p})
						case showRegion:
							links = append(links, [2]string{w.region[w.ns[p]], p})
						}
					}
				}
				for _, v := range keysOf(w.vol) {
					if !unread[v] {
						assets = append(assets, v)
						links = append(links, [2]string{w.vol[v], v})
					}
				}
				var named []string
				for _, p := range parts {
					named = append(named, "{"+p.Under+" "+p.Type+"}")
				}
				log = append(log, fmt.Sprintf("run: ns %v (without %v) regions %v unread %v sent %v", showNS, filtered, showRegion, named, assets))
				s := things(assets, links...)
				for _, a := range assets {
					if strings.HasPrefix(a, "pod/") {
						s.docs = append(s.docs, DocumentationInput{AssetMRN: at(a), Content: "notes", Type: "notes"})
						s.edges = append(s.edges, edge("DEPENDS_ON", at("cluster/c"), at(a)))
					}
				}
				resp := e.ok(t, s, parts...)
				log = append(log, fmt.Sprintf("  removed %v", resp.StaleEntitiesRemoved))
				runs++
				for _, a := range assets {
					owed[a] = strings.HasPrefix(a, "pod/") || strings.HasPrefix(a, "vol/")
				}
				if len(parts) > 0 {
					partly++
				}
				for _, a := range keysOf(owed) {
					if owed[a] && !e.has(t, at(a)) {
						t.Fatalf("VANISHED %s after %d runs\n%s", a, len(log), strings.Join(log, "\n"))
					}
				}
				for _, a := range keysOf(owed) {
					if owed[a] && strings.HasPrefix(a, "pod/") && (len(e.stored(t, at(a))) != 1 || !e.edgeExists(t, at("cluster/c"), at(a))) {
						t.Fatalf("VANISHED the link or document of %s\n%s", a, strings.Join(log, "\n"))
					}
				}
				if len(parts) == 0 {
					rows, err := e.pool.Query(context.Background(), "SELECT mrn FROM assets")
					require.NoError(t, err)
					var have []string
					for rows.Next() {
						var m string
						require.NoError(t, rows.Scan(&m))
						have = append(have, short(m))
					}
					requireRead(t, assets, have, strings.Join(log, "\n"))
				}
			}
		})
	}
	t.Logf("%d runs, %d with unread parts", runs, partly)
}

// Cut down from seed 110 of TestHoldersModel. A setting hides namespaces while b is unread, so b's links stay remembered; that says nothing about a pod that was read without its namespace.
func TestHolders2_NamespacesAreHiddenWhileOneIsUnreadAndThenAnotherIs(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	inC := func(s sent, pods ...string) sent {
		for _, p := range pods {
			s.edges = append(s.edges, edge("CONTAINS", at("cluster/c"), at(p)))
		}
		return s
	}
	e.ok(t, things([]string{"cluster/c", "ns/a", "ns/b", "pod/1", "pod/2"}, [2]string{"cluster/c", "ns/a"}, [2]string{"cluster/c", "ns/b"}, [2]string{"ns/a", "pod/1"}, [2]string{"ns/b", "pod/2"}))
	e.ok(t, inC(things([]string{"cluster/c", "pod/1"}), "pod/1"), nsB)
	e.ok(t, inC(things([]string{"cluster/c", "pod/2"}), "pod/2"), NotReadInput{Under: at("ns/a"), Reason: "The namespace a can't be read."})
	assert.True(t, e.has(t, at("pod/1")), "it was read when namespaces were hidden, and is unread since")
}

// Namespaces appear while b is unread, and the pods sit in deployments the run did read. That a pod is in a deployment does not say which namespace it is in once the part is named in another way.
func TestHolders2_APodInsideSomethingThatWasReadIsStillAGuess(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	dep := [2]string{"app/x", "pod/2"}
	e.ok(t, things([]string{"cluster/c", "app/x", "pod/1", "pod/2"}, dep))
	e.ok(t, func() sent { s := podsOfA(); s.assets = append(s.assets, lab("app", "x")); return s }(), nsBPods)
	require.True(t, e.has(t, at("pod/2")))
	e.ok(t, func() sent { s := podsOfA(); s.assets = append(s.assets, lab("app", "x")); return s }(), nsB)
	assert.True(t, e.has(t, at("pod/2")), "no run has read b")
}

// requireRead checks that nothing is left of what a run that read everything didn't find. When it found none of a type, such as namespaces that are hidden by now, Marmot may keep several of those with what was in them, so then it checks only that nothing it sent is missing.
func requireRead(t *testing.T, sent, have []string, log string) {
	t.Helper()
	kinds := map[string]bool{}
	for _, a := range sent {
		kinds[strings.Split(a, "/")[0]] = true
	}
	if slices.ContainsFunc(have, func(m string) bool { return !kinds[strings.Split(m, "/")[0]] }) {
		require.Subset(t, have, sent, "everything was read\n%s", log)
		return
	}
	require.ElementsMatch(t, sent, have, "everything was read\n%s", log)
}
