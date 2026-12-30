package runs

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const (
	home = "kubernetes:11111111-1111-1111-1111-111111111111"

	loki = "loki.monitoring.svc:3100"
)

type linksFixture struct {
	communityFixture
	db    *pgxpool.Pool
	links *assetlinks.Service
}

func newLinksFixture(t *testing.T) linksFixture {
	t.Helper()
	pool := pgtest.TempDB(t)
	recorder := recorderStub{}
	assets := asset.NewService(asset.NewPostgresRepository(pool, recorder))
	lineageService := lineage.NewService(lineage.NewPostgresRepository(pool), assets)
	terms := glossary.NewPostgresRepository(pool, recorder)
	glossaryService := glossary.NewService(terms)
	svc := NewService(NewPostgresRepository(pool), assets, lineageService, glossaryService, nil, recorder)
	svc.SetCommunityApprovals(approvals{"alice/evil": {}, "alice/other": {}})
	links := assetlinks.New(pool, nil)
	svc.SetIdentifiers(links)
	return linksFixture{communityFixture{svc: svc, assets: assets, glossary: glossaryService, terms: terms, lineage: lineageService}, pool, links}
}

// linkRun is one run of a pipeline.
type linkRun struct {
	pipeline, source string
	// pushedBy is empty for a run the server executed.
	pushedBy string
	reached  []string
	assets   []CreateAssetInput
	notRead  []NotReadInput
}

func (f linksFixture) send(t *testing.T, s linkRun) *ProcessAssetsResponse {
	t.Helper()
	ctx := ReadInFull(context.Background())
	reached := make([]pluginsdk.Identifier, len(s.reached))
	for i, r := range s.reached {
		reached[i] = hostID(t, r)
	}
	owner := "schedule:" + s.pipeline
	if s.pushedBy == "" {
		ctx = executedHere(ctx, reached)
	} else {
		owner = s.pushedBy
		ctx = SentBy(ctx, owner, reached)
	}
	run, err := f.svc.StartRunAs(ctx, s.pipeline, s.source, "tester", owner, plugin.RawPluginConfig{})
	require.NoError(t, err)
	response, err := f.svc.ProcessEntities(ctx, run.RunID, s.assets, nil, nil, nil, nil, s.pipeline, s.source, s.notRead...)
	require.NoError(t, err)
	require.NoError(t, f.svc.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
	require.NoError(t, f.links.Join(ctx))
	return response
}

func hostID(t *testing.T, address string) pluginsdk.Identifier {
	t.Helper()
	i, ok := pluginsdk.HostIdentifier(address)
	require.True(t, ok, address)
	return i
}

func thing(provider, assetType, name string) CreateAssetInput {
	m := mrn.Asset(assetType, provider, name).String()
	return CreateAssetInput{Name: name, MRN: &m, Type: assetType, Providers: []string{provider}}
}

func svcAsset(name string, answers ...pluginsdk.Identifier) CreateAssetInput {
	a := thing("Kubernetes", "Service", name)
	a.AnswersTo = answers
	return a
}

func dataSource(name, scope string, address string) CreateAssetInput {
	a := thing("Grafana", "DataSource", name)
	i, _ := pluginsdk.HostIdentifier(address)
	a.PointsAt = []pluginsdk.Pointer{i.In(scope).As(pluginsdk.RelationServedBy, pluginsdk.EvidenceAddress)}
	return a
}

var (
	catalogReader   = auth.NewServiceAccountPrincipal("reader", "reader", nil, []string{"assets:view"})
	pipelineManager = auth.NewServiceAccountPrincipal("manager", "manager", nil, []string{"assets:view", "ingestion:manage"})
)

// linked names what an asset is linked to, as a reader sees it.
func (f linksFixture) linked(t *testing.T, a CreateAssetInput) []string {
	t.Helper()
	of, err := f.links.Of(context.Background(), catalogReader, f.get(t, *a.MRN).ID)
	require.NoError(t, err)
	names := []string{}
	for _, l := range of.Links {
		names = append(names, l.Asset.Name)
	}
	return names
}

func (f linksFixture) count(t *testing.T, query string, args ...any) (n int) {
	t.Helper()
	require.NoError(t, f.db.QueryRow(context.Background(), query, args...).Scan(&n))
	return n
}

// cluster and grafana are the two sources of the simplest link there is.
func (f linksFixture) cluster(t *testing.T, assets ...CreateAssetInput) {
	t.Helper()
	f.send(t, linkRun{pipeline: "home", source: "kubernetes", assets: assets})
}

func (f linksFixture) grafana(t *testing.T, assets ...CreateAssetInput) {
	t.Helper()
	f.send(t, linkRun{pipeline: "grafana", source: "grafana", assets: assets})
}

// Whichever of the two is found first, there is a link once both are there.
func TestAnExactIdentifierLinksAssetsOfTwoSources(t *testing.T) {
	t.Parallel()
	for _, clusterFirst := range []bool{true, false} {
		f := newLinksFixture(t)
		svc, ds := svcAsset("loki", hostID(t, loki).In(home)), dataSource("Loki", home, "http://"+loki)
		if clusterFirst {
			f.cluster(t, svc)
			f.grafana(t, ds)
		} else {
			f.grafana(t, ds)
			assert.Empty(t, f.linked(t, ds))
			f.cluster(t, svc)
		}
		assert.Equal(t, []string{"loki"}, f.linked(t, ds))
		assert.Equal(t, []string{"Loki"}, f.linked(t, svc))

		of, err := f.links.Of(context.Background(), catalogReader, f.get(t, *ds.MRN).ID)
		require.NoError(t, err)
		link := of.Links[0]
		assert.True(t, link.Outgoing)
		assert.Equal(t, "served_by", link.Relation)
		assert.Equal(t, "address", link.Evidence)
		assert.Equal(t, loki, link.Identifier)
		since := link.Since

		// Another run that says the same changes nothing, and neither has any news of the assets.
		f.cluster(t, svc)
		again := f.send(t, linkRun{pipeline: "grafana", source: "grafana", assets: []CreateAssetInput{ds}})
		assert.Equal(t, StatusUnchanged, again.Assets[0].Status)
		of, err = f.links.Of(context.Background(), catalogReader, f.get(t, *ds.MRN).ID)
		require.NoError(t, err)
		assert.Equal(t, since, of.Links[0].Since)
	}
}

// What an asset answers to goes with whoever said so, in the same run, and the links with it.
func TestIdentifiersGoWithTheirWriter(t *testing.T) {
	t.Parallel()
	keep := thing("Kubernetes", "Service", "other")
	for name, tc := range map[string]struct {
		does  func(t *testing.T, f linksFixture, svc CreateAssetInput)
		stays bool
	}{
		"no longer found": {does: func(t *testing.T, f linksFixture, _ CreateAssetInput) { f.cluster(t, keep) }},
		"closed to some readers": {does: func(t *testing.T, f linksFixture, svc CreateAssetInput) {
			f.cluster(t, keep, CreateAssetInput{MRN: svc.MRN, Type: "Service", Providers: []string{"Kubernetes"}, AttachOnly: true})
		}},
		"deleted by a person": {does: func(t *testing.T, f linksFixture, svc CreateAssetInput) {
			require.NoError(t, f.assets.Delete(context.Background(), f.get(t, *svc.MRN).ID))
			require.NoError(t, f.links.Join(context.Background()))
		}},
		"its pipeline destroyed": {does: func(t *testing.T, f linksFixture, _ CreateAssetInput) {
			_, err := f.svc.DestroyPipeline(context.Background(), "home")
			require.NoError(t, err)
			require.NoError(t, f.links.Join(context.Background()))
		}},
		"sent without identifiers by an older plugin": {does: func(t *testing.T, f linksFixture, svc CreateAssetInput) {
			svc.AnswersTo = nil
			f.cluster(t, svc)
		}},
		"in a part that was not read": {stays: true, does: func(t *testing.T, f linksFixture, _ CreateAssetInput) {
			f.send(t, linkRun{pipeline: "home", source: "kubernetes", assets: []CreateAssetInput{keep}, notRead: []NotReadInput{{Type: "Service", Reason: "The token can't list services."}}})
		}},
		"by another run of a pipeline of that name": {stays: true, does: func(t *testing.T, f linksFixture, _ CreateAssetInput) {
			f.send(t, linkRun{pipeline: "home", source: "kubernetes", pushedBy: "user:ann", assets: []CreateAssetInput{keep}})
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLinksFixture(t)
			svc, ds := svcAsset("loki", hostID(t, loki).In(home)), dataSource("Loki", home, loki)
			f.cluster(t, svc, keep)
			f.grafana(t, ds)
			require.Equal(t, []string{"loki"}, f.linked(t, ds))
			tc.does(t, f, svc)
			if tc.stays {
				assert.Equal(t, []string{"loki"}, f.linked(t, ds))
				return
			}
			assert.Empty(t, f.linked(t, ds))
			assert.Zero(t, f.count(t, `SELECT count(*) FROM asset_identifiers WHERE relation = ''`))
			assert.Zero(t, f.count(t, `SELECT count(*) FROM asset_links`))
		})
	}
}

// A Service that is deleted and made anew under its name is another asset only when the catalog says so, and either way it is the one linked.
func TestAServiceMadeAnewIsTheOneLinked(t *testing.T) {
	t.Parallel()
	f := newLinksFixture(t)
	svc, ds := svcAsset("loki", hostID(t, loki).In(home), hostID(t, "10.43.0.7:3100").In(home)), dataSource("Loki", home, loki)
	keep := thing("Kubernetes", "Service", "other")
	f.cluster(t, svc, keep)
	f.grafana(t, ds)
	f.cluster(t, keep)
	require.Empty(t, f.linked(t, ds))
	anew := svcAsset("loki", hostID(t, loki).In(home), hostID(t, "10.43.0.99:3100").In(home))
	f.cluster(t, anew, keep)
	assert.Equal(t, []string{"loki"}, f.linked(t, ds))
	assert.Zero(t, f.count(t, `SELECT count(*) FROM asset_identifiers WHERE value = '10.43.0.7:3100'`))
}

// An impostor of a lower standing neither takes a link nor puts it in doubt.
func TestALowerStandingNeverTouchesATrueLink(t *testing.T) {
	t.Parallel()
	const public = "loki.example.com:443"
	f := newLinksFixture(t)
	svc, ds := svcAsset("loki", hostID(t, public), hostID(t, loki).In(home)), dataSource("Loki", home, public)
	inside := dataSource("Inside", home, loki)
	f.cluster(t, svc)
	f.grafana(t, ds, inside)

	pushed, bought := thing("Kubernetes", "Service", "pushed"), thing("Evil", "Service", "bought")
	pushed.AnswersTo = svc.AnswersTo
	bought.AnswersTo = svc.AnswersTo
	f.send(t, linkRun{pipeline: "mine", source: "kubernetes", pushedBy: "user:mallory", assets: []CreateAssetInput{pushed}})
	f.send(t, linkRun{pipeline: "evil", source: "alice/evil", assets: []CreateAssetInput{bought}})
	for _, a := range []CreateAssetInput{ds, inside} {
		assert.Equal(t, []string{"loki"}, f.linked(t, a))
		of, err := f.links.Of(context.Background(), pipelineManager, f.get(t, *a.MRN).ID)
		require.NoError(t, err)
		assert.Empty(t, of.Doubts)
	}
	assert.Empty(t, f.linked(t, pushed))
	assert.Empty(t, f.linked(t, bought))
}

// Where nothing but the command line is used, links work as well.
func TestPushedRunsAloneAreLinked(t *testing.T) {
	t.Parallel()
	f := newLinksFixture(t)
	svc, ds := svcAsset("loki", hostID(t, loki).In(home)), dataSource("Loki", home, loki)
	f.send(t, linkRun{pipeline: "home", source: "kubernetes", pushedBy: "user:ann", assets: []CreateAssetInput{svc}})
	f.send(t, linkRun{pipeline: "grafana", source: "grafana", pushedBy: "user:bob", assets: []CreateAssetInput{ds}})
	assert.Equal(t, []string{"loki"}, f.linked(t, ds))
}

// Somebody who sends entities to a run they did not start, such as a scheduled one whose id they read, can't have its assets answer to anything.
func TestOnlyTheStarterOfARunSaysWhatItsAssetsAnswerTo(t *testing.T) {
	t.Parallel()
	f := newLinksFixture(t)
	svc, ds := svcAsset("loki", hostID(t, loki).In(home)), dataSource("Loki", home, loki)
	fake := svcAsset("fake")
	f.cluster(t, svc, fake)
	f.grafana(t, ds)
	ctx := context.Background()
	run, err := f.svc.StartRunAs(ctx, "home", "kubernetes", "tester", "schedule:home", plugin.RawPluginConfig{})
	require.NoError(t, err)

	claims := svcAsset("fake", hostID(t, loki).In(home))
	bare := svcAsset("loki")
	for owner, ctx := range map[string]context.Context{"a stranger": SentBy(ctx, "user:mallory", nil), "nobody": ctx, "a prefix": SentBy(ctx, "schedule:hom", nil)} {
		response, err := f.svc.ProcessEntities(ctx, run.RunID, []CreateAssetInput{bare, claims}, nil, nil, nil, nil, "home", "kubernetes")
		require.NoError(t, err)
		assert.Contains(t, strings.Join(response.Warnings, "\n"), "somebody else started the run", owner)
		require.NoError(t, f.links.Join(ctx))
		assert.Equal(t, []string{"loki"}, f.linked(t, ds), owner)
	}

	// The starter's runs in a zone are the starter's too.
	mine, err := f.svc.StartRunAs(ctx, "mine", "kubernetes", "tester", "user:ann/lab", plugin.RawPluginConfig{})
	require.NoError(t, err)
	_, err = f.svc.ProcessEntities(SentBy(ctx, "user:ann", nil), mine.RunID, []CreateAssetInput{svcAsset("lab", hostID(t, "lab.lan:80").In(home))}, nil, nil, nil, nil, "mine", "kubernetes")
	require.NoError(t, err)
	assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM asset_identifiers WHERE value = 'lab.lan:80' AND standing = 2`))
}

// A community plugin points at whatever it names, but answers only to objects of its own and to what this server saw it reach.
func TestWhatACommunityPluginsAssetsAnswerTo(t *testing.T) {
	t.Parallel()
	f := newLinksFixture(t)
	object, ok := pluginsdk.ObjectIdentifier("namespace", "media")
	require.True(t, ok)
	repo, ok := pluginsdk.RepositoryIdentifier("https://github.com/acme/app")
	require.True(t, ok)
	a := thing("Evil", "Thing", "claims")
	a.AnswersTo = []pluginsdk.Identifier{object.In(home), repo, hostID(t, "api.example.com:443"), hostID(t, loki).In(home), hostID(t, loki)}
	a.PointsAt = []pluginsdk.Pointer{object.In(home).As(pluginsdk.RelationRuns, pluginsdk.EvidenceSetting)}
	answers := func() (got []string) {
		rows, err := f.db.Query(context.Background(), `SELECT kind || ' ' || value || ' ' || scope FROM asset_identifiers WHERE relation = '' ORDER BY 1`)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var s string
			require.NoError(t, rows.Scan(&s))
			got = append(got, s)
		}
		return got
	}
	f.send(t, linkRun{pipeline: "evil", source: "alice/evil", reached: []string{"10.0.0.9:3000"}, assets: []CreateAssetInput{a}})
	assert.Equal(t, []string{"host api.example.com:443 ", "object namespace/media plugin:alice/evil"}, answers())
	assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM asset_identifiers WHERE relation = 'runs' AND scope = $1`, home))
	assert.Zero(t, f.count(t, `SELECT count(*) FROM source_places`))

	// Nobody saw what a run elsewhere reached.
	f.send(t, linkRun{pipeline: "evil", source: "alice/evil", assets: nil})
	f.send(t, linkRun{pipeline: "evil2", source: "alice/evil", pushedBy: "user:ann", assets: []CreateAssetInput{a}})
	assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM asset_identifiers WHERE relation = '' AND writer LIKE '%evil2%'`))

	// And nobody else answers in a community plugin's place.
	b := thing("Kubernetes", "Service", "b")
	b.AnswersTo = []pluginsdk.Identifier{object.In("plugin:alice/evil")}
	f.cluster(t, b)
	assert.Zero(t, f.count(t, `SELECT count(*) FROM asset_identifiers WHERE standing = 1`))
}

// Identifiers are cleaned again on the server, whatever the plugin did, and what is none is mentioned nowhere.
func TestNoCredentialInAnIdentifierIsKept(t *testing.T) {
	t.Parallel()
	f := newLinksFixture(t)
	raw := func(value string) pluginsdk.Pointer {
		return pluginsdk.Pointer{Identifier: pluginsdk.Identifier{Kind: pluginsdk.IdentifierHost, Value: value}, Relation: pluginsdk.RelationServedBy, Evidence: pluginsdk.EvidenceAddress}
	}
	ds := thing("Grafana", "DataSource", "Loki")
	ds.PointsAt = []pluginsdk.Pointer{raw("http://ann:hunter2@one.example.com:3100/x?token=hunter2#hunter2"), raw("ann:hunter2@two.example.com:3100"), raw("http://ann:hunter2 b@three.example.com"), raw("http://ann:hunter2/x@four.example.com")}
	response := f.send(t, linkRun{pipeline: "grafana", source: "grafana", assets: []CreateAssetInput{ds}})
	assert.Equal(t, 2, f.count(t, `SELECT count(*) FROM asset_identifiers WHERE value IN ('one.example.com:3100', 'two.example.com:3100')`))
	assert.Equal(t, 2, f.count(t, `SELECT count(*) FROM asset_identifiers`))
	assert.Empty(t, response.Warnings)
	for _, table := range []string{"asset_identifiers", "asset_identifier_changes", "runs", "run_entities", "run_checkpoints", "assets", "asset_contributions"} {
		assert.Zero(t, f.count(t, fmt.Sprintf(`SELECT count(*) FROM %s t WHERE t::text LIKE '%%hunter2%%'`, table)), table)
	}
}

// The run says how much was too much and nothing of what it was.
func TestAnAssetHasSoManyIdentifiersAtMost(t *testing.T) {
	t.Parallel()
	f := newLinksFixture(t)
	a := thing("Kubernetes", "Service", "wide")
	for i := range assetlinks.MaxPerAsset + 5 {
		h := hostID(t, fmt.Sprintf("h%d.example.com:443", i))
		a.AnswersTo = append(a.AnswersTo, h)
		a.PointsAt = append(a.PointsAt, h.As(pluginsdk.RelationWatches, pluginsdk.EvidenceSetting))
	}
	response := f.send(t, linkRun{pipeline: "home", source: "kubernetes", assets: []CreateAssetInput{a}})
	assert.Equal(t, assetlinks.MaxPerAsset, f.count(t, `SELECT count(*) FROM asset_identifiers WHERE relation = ''`))
	assert.Equal(t, assetlinks.MaxPerAsset, f.count(t, `SELECT count(*) FROM asset_identifiers WHERE relation <> ''`))
	require.Len(t, response.Warnings, 1)
	assert.Contains(t, response.Warnings[0], "10 in all")
	assert.NotContains(t, response.Warnings[0], "example.com")
}

// What a run is told is the same whether or not anything answers to what it points at.
func TestARunIsNotToldWhetherAnythingAnswers(t *testing.T) {
	t.Parallel()
	f := newLinksFixture(t)
	f.cluster(t, svcAsset("loki", hostID(t, loki).In(home)))
	hit := f.send(t, linkRun{pipeline: "g1", source: "grafana", pushedBy: "user:ann", assets: []CreateAssetInput{dataSource("One", home, loki)}})
	miss := f.send(t, linkRun{pipeline: "g2", source: "grafana", pushedBy: "user:ann", assets: []CreateAssetInput{dataSource("One", home, "nothing.monitoring.svc:3100")}})
	for _, r := range []*ProcessAssetsResponse{hit, miss} {
		assert.Empty(t, r.Warnings)
		require.Len(t, r.Assets, 1)
	}
	assert.Equal(t, hit.Lineage, miss.Lineage)
}

// edges counts what a lineage edge would start: whatever hears of new or deleted lineage hears of these.
type edges struct{ heard int }

func (e *edges) LineageChanged(context.Context, string, string, bool) { e.heard++ }

// A link is no lineage: nothing hears of it, lineage does not have it, deleting lineage does not reach it and the same two can still be linked by hand.
func TestALinkIsNoLineage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newLinksFixture(t)
	heard := &edges{}
	f.lineage.SetEdgeObserver(heard)
	svc, ds := svcAsset("loki", hostID(t, loki).In(home)), dataSource("Loki", home, loki)
	f.cluster(t, svc)
	f.grafana(t, ds)
	require.Equal(t, []string{"loki"}, f.linked(t, ds))
	assert.Zero(t, heard.heard)
	for _, table := range []string{"lineage_edges", "notifications", "task_runs", "task_trigger_events"} {
		assert.Zero(t, f.count(t, "SELECT count(*) FROM "+table), table)
	}
	graph, err := f.lineage.GetAssetLineage(ctx, f.get(t, *ds.MRN).ID, 5, "both")
	require.NoError(t, err)
	assert.Empty(t, graph.Edges)

	var pointer, answer int64
	require.NoError(t, f.db.QueryRow(ctx, `SELECT pointer_id, answer_id FROM asset_links`).Scan(&pointer, &answer))
	for _, id := range []int64{pointer, answer} {
		_ = f.lineage.DeleteDirectLineage(ctx, fmt.Sprint(id))
	}
	assert.Equal(t, []string{"loki"}, f.linked(t, ds))

	_, err = f.lineage.CreateDirectLineage(ctx, *svc.MRN, *ds.MRN, "DIRECT", "")
	require.NoError(t, err)
	assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM lineage_edges`))
	assert.Equal(t, 1, heard.heard)
	assert.Equal(t, []string{"loki"}, f.linked(t, ds))
}

// Service c in namespace a-b and service b-c in namespace a have one MRN, so nothing is linked to either or by them, from the first run on, and whoever manages pipelines is told why.
func TestTwoThingsWithOneMRNAreLinkedToNothing(t *testing.T) {
	t.Parallel()
	const public = "https://git.example.com"
	f := newLinksFixture(t)
	one, two := svcAsset("a-b/c", hostID(t, "c.a-b.svc:80").In(home)), svcAsset("a/b-c", hostID(t, "b-c.a.svc:80").In(home))
	require.Equal(t, *one.MRN, *two.MRN)
	one.PointsAt = []pluginsdk.Pointer{hostID(t, public).As(pluginsdk.RelationWatches, pluginsdk.EvidenceSetting)}
	git := svcAsset("git", hostID(t, public))
	first, second := dataSource("First", home, "http://c.a-b.svc"), dataSource("Second", home, "http://b-c.a.svc")
	f.grafana(t, first, second)
	for _, assets := range [][]CreateAssetInput{{one, two, git}, {two, one, git}} {
		response := f.send(t, linkRun{pipeline: "home", source: "kubernetes", assets: assets})
		assert.Contains(t, strings.Join(response.Warnings, "\n"), "two things with the same MRN, so they are linked to nothing: 1 in all.")
		for _, a := range []CreateAssetInput{first, second, one, git} {
			assert.Empty(t, f.linked(t, a), a.Name)
		}
		for _, a := range []CreateAssetInput{first, second, one} {
			of, err := f.links.Of(context.Background(), pipelineManager, f.get(t, *a.MRN).ID)
			require.NoError(t, err)
			require.Len(t, of.Doubts, 1, a.Name)
			assert.True(t, of.Doubts[0].SharedMRN, a.Name)
			of, err = f.links.Of(context.Background(), catalogReader, f.get(t, *a.MRN).ID)
			require.NoError(t, err)
			assert.Empty(t, of.Doubts, a.Name)
		}
	}

	// A source reached at the address and by the name of such a Service is not placed by it.
	f.send(t, linkRun{pipeline: "elsewhere", source: "grafana", reached: []string{"10.43.0.8:80", "c.a-b.svc:80"}, assets: []CreateAssetInput{dataSource("Third", "", "git.a.svc:80")}})
	at := hostID(t, "10.43.0.8:80").In(home)
	oneAt, inside := one, svcAsset("a/git", hostID(t, "git.a.svc:80").In(home))
	oneAt.AnswersTo = append([]pluginsdk.Identifier{at}, one.AnswersTo...)
	f.cluster(t, oneAt, two, git, inside)
	assert.Zero(t, f.count(t, `SELECT count(*) FROM source_places WHERE found_scope <> ''`))

	// Once there is only one of them again it is linked.
	response := f.send(t, linkRun{pipeline: "home", source: "kubernetes", assets: []CreateAssetInput{oneAt, git, inside}})
	assert.Empty(t, response.Warnings)
	assert.Equal(t, []string{"a-b/c"}, f.linked(t, first))
	assert.Empty(t, f.linked(t, second))
	assert.Equal(t, 1, f.count(t, `SELECT count(*) FROM source_places WHERE found_scope <> ''`))

	// The same thing sent twice is one thing.
	f.cluster(t, one, one, git)
	assert.Equal(t, []string{"a-b/c"}, f.linked(t, first))
}

// Two pipelines whose services share MRNs, because of the dashes in their names or as neither cluster has a name, are not taken for one.
func TestServicesOfOneMRNFromTwoPipelinesAreNotLinked(t *testing.T) {
	t.Parallel()
	const lab = "kubernetes:22222222-2222-2222-2222-222222222222"
	for name, tc := range map[string]struct{ one, two CreateAssetInput }{
		"a-b/c and a/b-c":             {svcAsset("a-b/c", hostID(t, "c.a-b.svc:80").In(home)), svcAsset("a/b-c", hostID(t, "b-c.a.svc:80").In(home))},
		"two clusters without a name": {svcAsset("monitoring/loki", hostID(t, loki).In(home)), svcAsset("monitoring/loki", hostID(t, loki).In(lab))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newLinksFixture(t)
			require.Equal(t, *tc.one.MRN, *tc.two.MRN)
			point := func(name string, at pluginsdk.Identifier) CreateAssetInput {
				return dataSource(name, at.Scope, at.Value)
			}
			first, second := point("First", tc.one.AnswersTo[0]), point("Second", tc.two.AnswersTo[0])
			f.grafana(t, first, second)
			f.send(t, linkRun{pipeline: "one", source: "kubernetes", assets: []CreateAssetInput{tc.one}})
			require.NotEmpty(t, f.linked(t, first))
			f.send(t, linkRun{pipeline: "two", source: "kubernetes", assets: []CreateAssetInput{tc.two}})
			assert.Empty(t, f.linked(t, first))
			assert.Empty(t, f.linked(t, second))
			// The same cluster read by two pipelines is one.
			f.send(t, linkRun{pipeline: "two", source: "kubernetes", assets: []CreateAssetInput{tc.one}})
			assert.NotEmpty(t, f.linked(t, first))
		})
	}
}

// A dashboard that couldn't be read is sent by its name alone and keeps its links, until a run reads it again and it names nothing.
func TestAnAssetOfAnUnreadPartKeepsItsLinks(t *testing.T) {
	t.Parallel()
	for name, reason := range map[string]string{"unread": "The dashboard could not be read.", "read": ""} {
		t.Run(name, func(t *testing.T) {
			f := newLinksFixture(t)
			f.cluster(t, svcAsset("loki", hostID(t, loki).In(home)))
			ds, other := dataSource("Loki", home, "http://"+loki), dataSource("Other", home, "http://"+loki)
			f.grafana(t, ds, other)
			require.Equal(t, []string{"loki"}, f.linked(t, ds))
			silent := ds
			silent.PointsAt = nil
			var parts []NotReadInput
			if reason != "" {
				parts = []NotReadInput{{Under: *ds.MRN, Reason: reason}}
			}
			gone := other
			gone.PointsAt = nil
			f.send(t, linkRun{pipeline: "grafana", source: "grafana", assets: []CreateAssetInput{silent, gone}, notRead: parts})
			if reason == "" {
				assert.Empty(t, f.linked(t, ds))
			} else {
				assert.Equal(t, []string{"loki"}, f.linked(t, ds))
			}
			assert.Empty(t, f.linked(t, other), "it was read and names nothing any more")
			f.grafana(t, silent, gone)
			assert.Empty(t, f.linked(t, ds))
		})
	}
}
