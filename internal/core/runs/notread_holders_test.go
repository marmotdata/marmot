package runs

import (
	"context"
	"fmt"
	"math/rand"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// By the tester of "not read": holders that appear, disappear or change in the run that has an unread part.

var (
	nsB     = NotReadInput{Under: at("ns/b"), Reason: "The namespace b can't be read."}
	nsBPods = NotReadInput{Under: at("ns/b"), Type: "pod", Reason: "The pods of b can't be read."}
	allPods = NotReadInput{Type: "pod", Reason: "The token can't read pods."}
)

// pod/1 is in namespace a and pod/2 in b. Flat runs don't say so.
func flatPods() sent { return things([]string{"cluster/c", "pod/1", "pod/2"}) }

func podsOfA() sent {
	return things([]string{"cluster/c", "ns/a", "ns/b", "pod/1"}, [2]string{"cluster/c", "ns/a"}, [2]string{"cluster/c", "ns/b"}, [2]string{"ns/a", "pod/1"})
}

func noPods() sent {
	return things([]string{"cluster/c", "ns/a", "ns/b"}, [2]string{"cluster/c", "ns/a"}, [2]string{"cluster/c", "ns/b"})
}

func TestHolders_NewNamespacesThenThePartIsNamedInAnotherWay(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		first  sent
		part   NotReadInput
		second NotReadInput
	}{
		"pods under b, then b":             {podsOfA(), nsBPods, nsB},
		"all pods, then b":                 {noPods(), allPods, nsB},
		"all pods, then pods under b":      {noPods(), allPods, nsBPods},
		"b, then pods under b":             {podsOfA(), nsB, nsBPods},
		"b, then all pods":                 {podsOfA(), nsB, allPods},
		"pods under the cluster, then b":   {noPods(), NotReadInput{Under: at("cluster/c"), Type: "pod", Reason: "No pods."}, nsB},
		"b, then b":                        {podsOfA(), nsB, nsB},
		"pods under b, then pods under it": {podsOfA(), nsBPods, nsBPods},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTrial(t)
			e.ok(t, flatPods())
			e.ok(t, tc.first, tc.part)
			require.True(t, e.has(t, at("pod/2")), "the first unread run")
			e.ok(t, podsOfA(), tc.second)
			assert.True(t, e.has(t, at("pod/2")), "no run has read b")
			e.ok(t, podsOfA())
			assert.False(t, e.has(t, at("pod/2")), "b was read and is empty")
		})
	}
}

func TestHolders_LinksAppearWhileTheOnlyNamespaceWithPodsIsUnread(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	// An older plugin version sent the namespaces, but not what is inside them.
	e.ok(t, things([]string{"cluster/c", "ns/a", "ns/b", "pod/2"}))
	e.ok(t, noPods(), nsB)
	assert.True(t, e.has(t, at("pod/2")))
}

func TestHolders_OneGroupingReplacesAnother(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "pool/p", "vm/1"}, [2]string{"pool/p", "vm/1"}))
	// Pools are no longer sent and nodes are, in a run that can't read node b.
	e.ok(t, things([]string{"cluster/c", "node/a", "node/b"}), NotReadInput{Under: at("node/b"), Reason: "The node b is off."})
	assert.True(t, e.has(t, at("vm/1")))
}

func TestHolders_ANewFolderInsideAFolder(t *testing.T) {
	t.Parallel()
	for name, part := range map[string]NotReadInput{"folder": {Under: at("folder/sub"), Reason: "No access."}, "type": {Under: at("folder/sub"), Type: "dash", Reason: "No access."}} {
		t.Run(name, func(t *testing.T) {
			e := newTrial(t)
			e.ok(t, things([]string{"folder/root", "dash/1", "dash/2"}, [2]string{"folder/root", "dash/1"}, [2]string{"folder/root", "dash/2"}))
			// The plugin starts to send the folders below root, and dash/2 was in one of them all along.
			e.ok(t, things([]string{"folder/root", "folder/sub", "dash/1"}, [2]string{"folder/root", "dash/1"}, [2]string{"folder/root", "folder/sub"}), part)
			assert.True(t, e.has(t, at("dash/2")))
		})
	}
}

func TestHolders_AGuessStaysAGuessInTheWarning(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, flatPods())
	for run := range 3 {
		// pod/2 was deleted from a and was never in b.
		r := e.ok(t, podsOfA(), nsB)
		assert.Equal(t, []string{nsB.Reason + " Marmot kept an asset that may belong to it."}, r.Warnings, "run %d", run+1)
	}
}

// A random source with two levels of holders the plugin may or may not send, and a rule any reader would sign: what is in the source and could not be read since it was last sent is still there, and a run that read everything leaves exactly the source.
type kube struct {
	region map[string]string // ns to region
	ns     map[string]string // pod to ns
	vol    map[string]string // volume to pod
}

func TestHoldersModel(t *testing.T) {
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
			var log []string
			for range steps {
				switch r.Intn(6) {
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
					if showNS {
						assets = append(assets, n)
						if showRegion {
							links = append(links, [2]string{w.region[n], n})
						}
					}
				}
				for _, p := range keysOf(w.ns) {
					if !unread[p] {
						assets = append(assets, p)
						if showNS {
							links = append(links, [2]string{w.ns[p], p})
						} else if showRegion {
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
				log = append(log, fmt.Sprintf("run: ns %v regions %v unread %v sent %v", showNS, showRegion, named, assets))
				resp := e.ok(t, things(assets, links...), parts...)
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
				if len(parts) == 0 {
					rows, err := e.pool.Query(context.Background(), "SELECT mrn FROM assets")
					require.NoError(t, err)
					var have []string
					for rows.Next() {
						var m string
						require.NoError(t, rows.Scan(&m))
						have = append(have, short(m))
					}
					sort.Strings(have)
					sort.Strings(assets)
					require.Equal(t, assets, have, "everything was read\n%s", strings.Join(log, "\n"))
				}
			}
		})
	}
	t.Logf("%d runs, %d with unread parts", runs, partly)
}

func TestHolders_AGuessForOneNamespaceDoesNotTakeAPodFromAnother(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, flatPods())
	nsA := NotReadInput{Under: at("ns/a"), Reason: "The namespace a can't be read."}
	e.ok(t, noPods(), nsA, nsBPods)
	require.True(t, e.has(t, at("pod/2")))
	// a is read again and pod/2 is not in it; the pods of b are as unread as before.
	e.ok(t, podsOfA(), nsBPods)
	assert.True(t, e.has(t, at("pod/2")), "no run has read the pods of b")
}

func TestHolders_NamespacesThatWereHiddenSinceAreNotKnown(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "ns/a", "ns/b", "pod/1", "pod/2"}, [2]string{"ns/a", "pod/1"}, [2]string{"ns/b", "pod/2"}))
	// A setting hides the namespaces, in a run that reads everything.
	e.ok(t, flatPods())
	e.ok(t, things([]string{"cluster/c", "pod/1"}), nsB)
	assert.True(t, e.has(t, at("pod/2")), "nothing says where the pod is, and b was not read")
}

// The rule as its commit states it: kept unless earlier runs told that it is inside another holder of that type.
func TestHolders_ARegionNeverShownKeepsWhatIsOnlyKnownByItsNamespace(t *testing.T) {
	t.Parallel()
	e := newTrial(t)
	e.ok(t, things([]string{"cluster/c", "ns/a", "ns/b", "pod/1", "pod/2"}, [2]string{"ns/a", "pod/1"}, [2]string{"ns/b", "pod/2"}))
	e.ok(t, podsOfA(), NotReadInput{Under: at("region/y"), Reason: "The region y can't be read."})
	assert.True(t, e.has(t, at("pod/2")))
}
