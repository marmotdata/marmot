package assetlinks

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
)

// around is what lineage has around an asset: each asset with how far away it is, and each edge.
func (f fixture) around(viewer auth.Principal, id string, depth int, direction string) (map[string]int, []string) {
	f.t.Helper()
	got, err := NewLineage(lineage.NewService(lineage.NewPostgresRepository(f.db), nil), f.Service).Around(context.Background(), viewer, id, depth, direction)
	require.NoError(f.t, err)
	names := map[string]string{}
	at := map[string]int{}
	for _, n := range got.Nodes {
		_, twice := names[n.ID]
		assert.False(f.t, twice, "%s is there twice", *n.Asset.Name)
		names[n.ID] = *n.Asset.Name
		at[*n.Asset.Name] = n.Depth
	}
	var edges []string
	for _, e := range got.Edges {
		require.Contains(f.t, names, e.Source, "an edge ends in nothing")
		require.Contains(f.t, names, e.Target, "an edge ends in nothing")
		edges = append(edges, names[e.Source]+" "+e.Type+" "+names[e.Target])
	}
	slices.Sort(edges)
	return at, edges
}

func (f fixture) edge(source, kind, target string) {
	f.t.Helper()
	const mrn = "mrn://asset/thing/test/"
	_, err := lineage.NewPostgresRepository(f.db).CreateDirectLineage(context.Background(), mrn+source, mrn+target, kind, "")
	require.NoError(f.t, err)
}

// A disk holds what a service stores, the service answers a data source and a dashboard reads that: one chain over two sources, whoever asks from wherever.
func TestLineageGoesOnAcrossSources(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.record("home", RanHere, []string{"10.0.0.1:6443"}, f.asset("disk", "home", nil, ""), f.asset("service", "home", []string{"loki.example.com:443"}, ""))
	f.record("grafana", RanHere, nil, f.asset("source", "grafana", nil, "", "loki.example.com:443"), f.asset("board", "grafana", nil, ""), f.asset("other", "grafana", nil, ""))
	f.edge("disk", "FEEDS", "service")
	f.edge("source", "FEEDS", "board")
	f.edge("other", "FEEDS", "board")

	at, edges := f.around(reader, "service", 10, "downstream")
	assert.Equal(t, map[string]int{"service": 0, "source": 1, "board": 2}, at)
	assert.Equal(t, []string{"service SERVES source", "source FEEDS board"}, edges)
	at, _ = f.around(reader, "disk", 10, "both")
	assert.Equal(t, map[string]int{"disk": 0, "service": 1, "source": 2, "board": 3}, at)
	at, _ = f.around(reader, "board", 10, "upstream")
	assert.Equal(t, map[string]int{"board": 0, "source": -1, "other": -1, "service": -2, "disk": -3}, at)

	at, _ = f.around(reader, "disk", 2, "both")
	assert.Equal(t, map[string]int{"disk": 0, "service": 1, "source": 2}, at, "no further than was asked")
	at, _ = f.around(reader, "disk", 1, "both")
	assert.Equal(t, map[string]int{"disk": 0, "service": 1}, at)
	at, _ = f.around(reader, "source", 10, "downstream")
	assert.Equal(t, map[string]int{"source": 0, "board": 1}, at, "only the side that was asked for")
}

func TestLineageHasNoLinkToWhatIsHidden(t *testing.T) {
	t.Parallel()
	hidden := map[string]bool{}
	f := newFixture(t, sightOf(func(_ context.Context, _ auth.Principal, ids []string) (map[string]bool, error) {
		seen := map[string]bool{}
		for _, id := range ids {
			seen[id] = !hidden[id]
		}
		return seen, nil
	}))
	f.record("home", RanHere, nil, f.asset("service", "home", []string{"loki.example.com:443"}, ""))
	f.record("grafana", RanHere, nil, f.asset("source", "grafana", nil, "", "loki.example.com:443"), f.asset("board", "grafana", nil, ""))
	f.edge("source", "FEEDS", "board")
	at, _ := f.around(reader, "service", 10, "both")
	require.Contains(t, at, "board")

	hidden["source"] = true
	at, edges := f.around(reader, "service", 10, "both")
	assert.Equal(t, map[string]int{"service": 0}, at)
	assert.Empty(t, edges)
}

func TestLineageGoesRoundOnce(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("a", "home", []string{"a.example.com:443"}, "", "b.example.com:443"))
	f.record("grafana", RanHere, nil, f.asset("b", "grafana", []string{"b.example.com:443"}, "", "a.example.com:443"))
	at, edges := f.around(reader, "a", 10, "both")
	assert.ElementsMatch(t, []string{"a", "b"}, slices.Collect(maps.Keys(at)))
	assert.Equal(t, []string{"a SERVES b", "b SERVES a"}, edges)
}

func TestLineageSaysThatItLeavesLinksOut(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{hub}, ""))
	f.charts(drawn+30, "one")
	require.NoError(t, f.Join(context.Background()))
	got, err := NewLineage(lineage.NewService(lineage.NewPostgresRepository(f.db), nil), f.Service).Around(context.Background(), reader, "loki", 1, "both")
	require.NoError(t, err)
	assert.Len(t, got.Edges, drawn)
	assert.Equal(t, 30, got.MoreLinks)
	other, err := NewLineage(lineage.NewService(lineage.NewPostgresRepository(f.db), nil), f.Service).Around(context.Background(), reader, "c7", 5, "both")
	require.NoError(t, err)
	assert.Len(t, other.Nodes, 2)
	assert.Zero(t, other.MoreLinks, "what else its Loki serves is not in its lineage")
	for _, e := range got.Edges {
		require.Equal(t, Origin, e.Origin, fmt.Sprint(e))
	}
}

// Every relation the SDK has is an edge, so that a source that sends a new one is told of everywhere.
func TestEveryRelationIsAnEdge(t *testing.T) {
	for _, r := range []pluginsdk.Relation{pluginsdk.RelationServedBy, pluginsdk.RelationWatches, pluginsdk.RelationDeployedFrom, pluginsdk.RelationRuns, pluginsdk.RelationBuiltFrom, pluginsdk.RelationReachedAt, pluginsdk.RelationSameAs, pluginsdk.RelationStoredOn, pluginsdk.RelationLinksTo} {
		assert.NotEmpty(t, edges[r].kind, r)
	}
}
