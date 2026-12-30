package assetlinks

import (
	"context"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
)

const (
	promName = "prometheus.monitoring.svc:9090"
	// watching counts the links of dashboards that are stored, told or not.
	watching = `SELECT count(*) FROM asset_links l JOIN asset_identifiers p ON p.id = l.pointer_id WHERE p.relation = 'watches'`
)

func object(t *testing.T, name string) pluginsdk.Identifier {
	t.Helper()
	i, ok := pluginsdk.ObjectIdentifier(strings.Split(name, "/")...)
	require.True(t, ok, name)
	return i
}

// named adds an asset of a cluster that queries call by a name.
func (f fixture) named(id, pipeline, scope string, names ...string) Said {
	f.t.Helper()
	said := f.asset(id, pipeline, nil, "")
	for _, n := range names {
		said.AnswersTo = append(said.AnswersTo, object(f.t, n).In(scope))
	}
	return said
}

// board adds a dashboard whose query on a server names things.
func (f fixture) board(id, server string, names ...string) Said {
	f.t.Helper()
	said := f.asset(id, "grafana", nil, "")
	for _, n := range names {
		scope := ""
		if server != "" {
			scope = "host:" + strings.ReplaceAll(server, ":", "/")
		}
		said.PointsAt = append(said.PointsAt, object(f.t, n).In(scope).As(pluginsdk.RelationWatches, pluginsdk.EvidenceQuery))
	}
	return said
}

// home is a cluster with a Grafana, a Prometheus and the namespace media.
func (f fixture) home() []Said {
	return []Said{
		f.asset("grafana", "home", []string{grafanaName, grafanaIP}, homeCluster),
		f.asset("prometheus", "home", []string{promName}, homeCluster),
		f.named("media", "home", homeCluster, "namespace/media", "cluster/home/namespace/media"),
	}
}

func (f fixture) lab(more ...string) []Said {
	return []Said{
		f.asset("lab-prometheus", "lab", append(more, "prometheus.other.svc:9090"), labCluster),
		f.named("lab-media", "lab", labCluster, "namespace/media", "cluster/lab/namespace/media"),
		f.named("lab-games", "lab", labCluster, "namespace/games", "cluster/lab/namespace/games"),
	}
}

// reads records what a run of Grafana found: some dashboards, and the data source of the Prometheus at home as every run finds it.
func (f fixture) reads(reached []string, boards ...Said) {
	f.t.Helper()
	f.record("grafana", RanHere, reached, append(boards, f.asset("ds", "grafana", nil, "", promName))...)
}

var insideHome = []string{grafanaIP, grafanaName}

func TestADashboardIsLinkedInTheClusterItsDataIsFrom(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		server, names string
		// outside is set for a Grafana nothing shows the place of, and lab for a second cluster.
		outside, lab bool
		linked       []string
	}{
		"a name in the only cluster":                     {server: promName, names: "namespace/media", linked: []string{"media"}},
		"a name both clusters have, asked of this one":   {server: promName, names: "namespace/media", lab: true, linked: []string{"media"}},
		"with the cluster's own name":                    {server: promName, names: "cluster/home/namespace/media", lab: true, linked: []string{"media"}},
		"with the other cluster's name":                  {server: promName, names: "cluster/lab/namespace/media", lab: true},
		"a name only the other cluster has":              {server: promName, names: "namespace/games", lab: true},
		"a server that only the other cluster has":       {server: "prometheus.other.svc:9090", names: "namespace/media", lab: true},
		"a server nothing answers for":                   {server: "metrics.example.com:443", names: "namespace/media"},
		"another port of the server":                     {server: "prometheus.monitoring.svc:9091", names: "namespace/media"},
		"a Grafana that runs nobody knows where":         {server: promName, names: "namespace/media", outside: true},
		"the same with two clusters":                     {server: promName, names: "namespace/media", outside: true, lab: true},
		"a name nothing has":                             {server: promName, names: "namespace/gone"},
		"another kind of thing of that name":             {server: promName, names: "deployment/media"},
		"a name whose parts are divided some other way":  {server: promName, names: "namespace/me/dia"},
		"a name in another case, as Kubernetes has none": {server: promName, names: "namespace/Media"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, first := range []string{"home", "grafana"} {
				f := newFixture(t, nil)
				reached := insideHome
				if tc.outside {
					reached = []string{"192.168.1.50:3000"}
				}
				clusters := func() {
					f.record("home", RanHere, nil, f.home()...)
					if tc.lab {
						f.record("lab", RanHere, nil, f.lab()...)
					}
				}
				if first == "home" {
					clusters()
				}
				f.reads(reached, f.board("board", tc.server, tc.names))
				if first != "home" {
					clusters()
				}
				assert.ElementsMatch(t, tc.linked, ends(f.of(reader, "board")), "%s first", first)
			}
		})
	}
}

func TestALinkGoesWithWhatShowsIt(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(f fixture){
		"the dashboard names another": func(f fixture) {
			f.reads(insideHome, f.board("board", promName, "namespace/games"))
		},
		"the dashboard names nothing": func(f fixture) { f.reads(insideHome, f.board("board", promName)) },
		"it asks another server": func(f fixture) {
			f.reads(insideHome, f.board("board", "metrics.example.com:443", "namespace/media"))
		},
		"the server is gone": func(f fixture) {
			home := f.home()
			home[1].AnswersTo = nil
			f.record("home", RanHere, nil, home...)
		},
		"the namespace is gone": func(f fixture) { f.exec(`DELETE FROM assets WHERE id = 'media'`) },
		"Grafana is elsewhere now": func(f fixture) {
			f.reads([]string{"192.168.1.50:3000"}, f.board("board", promName, "namespace/media"))
		},
		"the pipeline is deleted": func(f fixture) { f.exec(`DELETE FROM asset_identifiers WHERE writer = $1`, writerOf("home")) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, nil)
			f.record("home", RanHere, nil, f.home()...)
			f.reads(insideHome, f.board("board", promName, "namespace/media"))
			require.Equal(t, []string{"media"}, ends(f.of(reader, "board")))
			change(f)
			assert.Empty(t, ends(f.of(reader, "board")))
			require.NoError(t, f.Join(context.Background()))
			assert.Zero(t, f.number(watching))
		})
	}
}

// The server a query asks is taken away and put back, while nothing else is read anew.
func TestALinkComesBackWithTheServer(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	home := f.home()
	f.record("home", RanHere, nil, home[0], Said{AssetID: "prometheus"}, home[2])
	f.reads(insideHome, f.board("board", promName, "namespace/media"))
	require.Empty(t, ends(f.of(reader, "board")))
	f.record("home", RanHere, nil, home...)
	assert.Equal(t, []string{"media"}, ends(f.of(reader, "board")))
	f.record("home", RanHere, nil, home[0], Said{AssetID: "prometheus"}, home[2])
	assert.Empty(t, ends(f.of(reader, "board")))
	assert.Zero(t, f.number(watching))
}

// Whoever may only push a run can neither vouch for a server nor put a true link in doubt.
func TestASentClusterVouchesForNothingReadHere(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	home := f.home()
	f.record("home", RanHere, nil, home[0], Said{AssetID: "prometheus"}, home[2])
	f.reads(insideHome, f.board("board", promName, "namespace/media"))
	f.sent("fake-prometheus", "run:fake/test#user:mallory", homeCluster, promName)
	assert.Empty(t, ends(f.of(reader, "board")))
	f.record("home", RanHere, nil, home...)
	fake := f.named("fake-media", "fake", homeCluster, "namespace/media")
	f.record("fake", Pushed, nil, fake)
	assert.Equal(t, []string{"media"}, ends(f.of(reader, "board")))
}

// An answer can't be in the place of an address, which only says where a pointer means.
func TestNothingAnswersInThePlaceOfAnAddress(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.named("media", "home", "host:prometheus.monitoring.svc/9090", "namespace/media"))
	f.reads(insideHome, f.board("board", promName, "namespace/media"))
	assert.Zero(t, f.number(`SELECT count(*) FROM asset_identifiers WHERE relation = ''`))
	assert.Empty(t, ends(f.of(reader, "board")))
}

// Whoever manages pipelines is asked once where Grafana runs, and only of clusters that have the server too.
func TestAPlaceIsOfferedWhereTheServerIs(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.home()...)
	f.record("lab", RanHere, nil, f.lab()...)
	f.reads(nil, f.board("board", promName, "namespace/media"), f.board("other", "prometheus.gone.svc:9090", "namespace/media"))
	of := f.of(manager, "board")
	require.Len(t, of.Places, 1)
	assert.Equal(t, homeCluster, of.Places[0].Scope)
	assert.Empty(t, of.Links)
	assert.Empty(t, f.of(reader, "board").Places)
	assert.Empty(t, f.of(manager, "other").Places)
	require.NoError(t, f.SayPlace(context.Background(), manager, "board", homeCluster))
	assert.Equal(t, []string{"media"}, ends(f.of(reader, "board")))
	assert.Empty(t, ends(f.of(reader, "other")))
	require.NoError(t, f.SayPlace(context.Background(), manager, "board", ""))
	assert.Empty(t, ends(f.of(reader, "board")))
}

func TestWhatWatchesAThingIsSeenByWhoSeesBoth(t *testing.T) {
	t.Parallel()
	hidden := map[string]bool{"board": true}
	f := newFixture(t, sightOf(func(_ context.Context, _ auth.Principal, ids []string) (map[string]bool, error) {
		seen := map[string]bool{}
		for _, id := range ids {
			seen[id] = !hidden[id]
		}
		return seen, nil
	}))
	f.record("home", RanHere, nil, f.home()...)
	f.reads(insideHome, f.board("board", promName, "namespace/media"), f.board("open", promName, "namespace/media"))
	of := f.of(manager, "media")
	assert.Equal(t, []string{"open"}, ends(of))
	assert.Equal(t, 1, of.Total)
	assert.Equal(t, "watches", of.Links[0].Relation)
	assert.False(t, of.Links[0].Outgoing)
	assert.Empty(t, of.Doubts)
}

// What is wrong is put on what a rule watches, by the links that hold and that this server read.
func TestWatched(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	watched := func(ids ...string) map[string][]string {
		got, err := f.Watched(context.Background(), ids)
		require.NoError(t, err)
		return got
	}
	f.record("home", RanHere, nil, f.home()...)
	f.reads(insideHome, f.board("rule", promName, "namespace/media"), f.board("vague", promName, "namespace/gone"))
	assert.Equal(t, map[string][]string{"rule": {"media"}}, watched("rule", "vague", "ds", "nobody"))
	assert.Empty(t, watched())
	f.record("fake", Pushed, insideHome, f.board("vague", promName, "namespace/media"))
	assert.Equal(t, map[string][]string{"rule": {"media"}}, watched("rule", "vague"))
	f.reads(insideHome, f.board("rule", promName))
	assert.Empty(t, watched("rule"))
}
