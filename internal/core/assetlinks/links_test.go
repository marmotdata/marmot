package assetlinks

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const (
	homeCluster = "kubernetes:11111111-1111-1111-1111-111111111111"
	labCluster  = "kubernetes:22222222-2222-2222-2222-222222222222"
	fakeCluster = "kubernetes:99999999-9999-9999-9999-999999999999"
	lokiName    = "loki.monitoring.svc:3100"
	grafanaIP   = "10.43.0.20:3000"
	grafanaName = "grafana.monitoring.svc:3000"
)

var (
	reader  = auth.NewServiceAccountPrincipal("reader", "reader", nil, []string{"assets:view"})
	manager = auth.NewServiceAccountPrincipal("manager", "manager", nil, []string{"assets:view", "ingestion:manage"})
	manages = []user.Permission{{ResourceType: "assets", Action: "view"}, {ResourceType: "ingestion", Action: "manage"}}
)

type fixture struct {
	*Service
	t  *testing.T
	db *pgxpool.Pool
}

// sightOf hides what a function doesn't say is seen.
type sightOf func(ctx context.Context, viewer auth.Principal, ids []string) (map[string]bool, error)

func (s sightOf) Sees(ctx context.Context, viewer auth.Principal, ids []string) (map[string]bool, error) {
	return s(ctx, viewer, ids)
}

func (sightOf) SeesEverything(context.Context, auth.Principal) (bool, error) { return false, nil }

func newFixture(t *testing.T, sees sight.Sight) fixture {
	t.Helper()
	db := pgtest.TempDB(t)
	if sees == nil {
		sees = sight.ByPermission(user.NewPostgresRepository(db))
	}
	return fixture{New(db, sees), t, db}
}

func (f fixture) exec(sql string, args ...any) {
	f.t.Helper()
	_, err := f.db.Exec(context.Background(), sql, args...)
	require.NoError(f.t, err)
}

func host(t *testing.T, address string) pluginsdk.Identifier {
	t.Helper()
	i, ok := pluginsdk.HostIdentifier(address)
	require.True(t, ok, address)
	return i
}

// asset adds an asset one pipeline found, named by its id.
func (f fixture) asset(id, pipeline string, answers []string, scope string, points ...string) Said {
	f.t.Helper()
	f.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1::text, $1::text, 'mrn://asset/thing/test/' || $1::text, 'Thing', '{Test}', 'test') ON CONFLICT (id) DO NOTHING`, id)
	f.exec(`INSERT INTO asset_contributions (asset_id, writer, role) VALUES ($1, $2, 'native') ON CONFLICT DO NOTHING`, id, writerOf(pipeline))
	said := Said{AssetID: id}
	for _, a := range answers {
		i := host(f.t, a)
		if i.NeedsScope() {
			i = i.In(scope)
		}
		said.AnswersTo = append(said.AnswersTo, i)
	}
	for _, p := range points {
		said.PointsAt = append(said.PointsAt, host(f.t, p).As(pluginsdk.RelationServedBy, pluginsdk.EvidenceAddress))
	}
	return said
}

func writerOf(pipeline string) string {
	return "run:" + pipeline + "/test#schedule:" + strings.ReplaceAll(pipeline, "#", "")
}

func (f fixture) record(pipeline string, standing Standing, reached []string, assets ...Said) {
	f.t.Helper()
	run := Run{Writer: writerOf(pipeline), Standing: standing, Here: standing != Pushed, Assets: assets}
	for _, r := range reached {
		run.ReachedAt = append(run.ReachedAt, host(f.t, r))
	}
	_, err := f.Record(context.Background(), run)
	require.NoError(f.t, err)
	require.NoError(f.t, f.Join(context.Background()))
}

// sent records an asset of a cluster that somebody with only the right to push sends.
func (f fixture) sent(id, writer, scope string, answers ...string) {
	f.t.Helper()
	f.asset(id, id, nil, "")
	f.exec(`UPDATE asset_contributions SET writer = $2 WHERE asset_id = $1`, id, writer)
	said := Said{AssetID: id}
	for _, a := range answers {
		said.AnswersTo = append(said.AnswersTo, host(f.t, a).In(scope))
	}
	_, err := f.Record(context.Background(), Run{Writer: writer, Standing: Pushed, Assets: []Said{said}})
	require.NoError(f.t, err)
	require.NoError(f.t, f.Join(context.Background()))
}

func (f fixture) of(viewer auth.Principal, id string) *Links {
	f.t.Helper()
	got, err := f.Of(context.Background(), viewer, id)
	require.NoError(f.t, err)
	return got
}

func ends(l *Links) []string {
	names := []string{}
	for _, link := range l.Links {
		names = append(names, link.Asset.Name)
	}
	return names
}

// A name inside a cluster counts only where the source that uses it is shown to run there.
func TestAnInternalNameNeedsItsPlace(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		reached []string
		// lab connects a second cluster whose Loki and Grafana have the same names.
		lab    []string
		linked bool
	}{
		"reached at the address and by the name of a Service":    {reached: []string{grafanaIP, grafanaName}, linked: true},
		"by a public name as well":                               {reached: []string{grafanaIP, grafanaName, "grafana.example.com:443"}, linked: true},
		"by its address alone, which other networks have":        {reached: []string{grafanaIP}},
		"by a public name and the address of a Service":          {reached: []string{grafanaIP, "grafana.example.com:443"}},
		"outside the cluster, with the only one connected":       {reached: []string{"192.168.1.50:3000"}},
		"not said where it was reached":                          {},
		"by name only, which every cluster has":                  {reached: []string{grafanaName}},
		"by a name there at an address that isn't":               {reached: []string{grafanaName, "10.43.0.99:3000"}},
		"by a name of another thing than its address":            {reached: []string{"loki.monitoring.svc:3100", grafanaIP}},
		"with another cluster of the same names":                 {reached: []string{grafanaIP, grafanaName}, lab: []string{grafanaName, "10.96.0.4:3000"}, linked: true},
		"with another cluster of the same addresses, never sure": {reached: []string{grafanaIP, grafanaName}, lab: []string{grafanaName, grafanaIP}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, nil)
			loki, grafana := f.asset("loki", "home", []string{lokiName}, homeCluster), f.asset("grafana", "home", []string{grafanaName, grafanaIP}, homeCluster)
			f.record("home", RanHere, nil, loki, grafana)
			if tc.lab != nil {
				f.record("lab", RanHere, nil, f.asset("lab-loki", "lab", []string{lokiName}, labCluster), f.asset("lab-grafana", "lab", tc.lab, labCluster))
			}
			f.record("grafana", RanHere, tc.reached, f.asset("ds", "grafana", nil, "", "http://"+lokiName))
			if tc.linked {
				assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
				// The evidence goes, and the link with it.
				f.record("home", RanHere, nil, loki, Said{AssetID: "grafana"})
			}
			assert.Empty(t, ends(f.of(reader, "ds")))
			assert.Empty(t, f.of(reader, "ds").Places, "only for those who manage pipelines")
			assert.NotEmpty(t, f.of(manager, "ds").Places)
		})
	}
}

// Whichever is connected first, the source is placed once there is something that shows where it runs.
func TestASourceIsPlacedWhenItsClusterIsConnected(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.record("grafana", RanHere, []string{grafanaIP, grafanaName}, f.asset("ds", "grafana", nil, "", lokiName))
	assert.Empty(t, ends(f.of(reader, "ds")))
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster), f.asset("grafana", "home", []string{grafanaIP, grafanaName}, homeCluster))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
}

// Somebody who may only push runs can't place a source by claiming its address in a cluster of their own.
func TestALowerStandingPlacesNothingThatIsPlaced(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster), f.asset("grafana", "home", []string{grafanaIP, grafanaName}, homeCluster))
	f.record("grafana", RanHere, []string{grafanaIP, grafanaName}, f.asset("ds", "grafana", nil, "", lokiName))
	f.record("fake", Pushed, nil, f.asset("fake-loki", "fake", []string{lokiName}, labCluster), f.asset("fake-grafana", "fake", []string{grafanaIP, grafanaName}, labCluster))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
}

func TestSomebodySaysWhereASourceRuns(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster))
	f.record("lab", RanHere, nil, f.asset("lab-loki", "lab", []string{lokiName}, labCluster))
	ds, later := f.asset("ds", "grafana", nil, "", lokiName), f.asset("later", "grafana", nil, "", lokiName)
	f.record("grafana", RanHere, nil, ds)
	require.Equal(t, []Place{{Scope: homeCluster, Pipelines: []string{"home"}, Identifier: lokiName}, {Scope: labCluster, Pipelines: []string{"lab"}, Identifier: lokiName}}, f.of(manager, "ds").Places)

	require.ErrorIs(t, f.SayPlace(ctx, reader, "ds", homeCluster), ErrNotAllowed)
	require.ErrorIs(t, f.SayPlace(ctx, manager, "ds", "kubernetes:33333333"), ErrNoSuchPlace)
	require.ErrorIs(t, f.SayPlace(ctx, manager, "nothing", homeCluster), ErrNotFound)
	require.NoError(t, f.SayPlace(ctx, manager, "ds", homeCluster))
	got := f.of(manager, "ds")
	assert.Equal(t, []string{"loki"}, ends(got))
	assert.Empty(t, got.Places)
	require.NotNil(t, got.Said)
	assert.Equal(t, []string{"home"}, got.Said.Pipelines)
	assert.Nil(t, f.of(reader, "ds").Said)

	// It holds for what the pipeline finds later, and through its next run.
	f.record("grafana", RanHere, nil, ds, later)
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "later")))

	require.NoError(t, f.SayPlace(ctx, manager, "ds", ""))
	assert.Empty(t, ends(f.of(reader, "ds")))

	// A cluster made anew has another id, so it is asked about again.
	require.NoError(t, f.SayPlace(ctx, manager, "ds", homeCluster))
	const anew = "kubernetes:44444444-4444-4444-4444-444444444444"
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, anew))
	assert.Empty(t, ends(f.of(reader, "ds")))
	assert.Contains(t, f.of(manager, "ds").Places, Place{Scope: anew, Pipelines: []string{"home"}, Identifier: lokiName})
	require.NoError(t, f.SayPlace(ctx, manager, "ds", anew))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
}

// Two answers of one standing are no link. Whoever manages pipelines is told of both, and nobody else that there was anything.
func TestTwoAnswersAreNoLink(t *testing.T) {
	t.Parallel()
	const public = "loki.example.com:443"
	hidden := map[string]bool{}
	sees := func(_ context.Context, viewer auth.Principal, ids []string) (map[string]bool, error) {
		seen := map[string]bool{}
		for _, id := range ids {
			seen[id] = viewer.ID() == manager.ID() || !hidden[id]
		}
		return seen, nil
	}
	f := newFixture(t, sightOf(sees))
	f.record("home", RanHere, nil, f.asset("one", "home", []string{public}, ""))
	f.record("grafana", RanHere, nil, f.asset("ds", "grafana", nil, "", public))
	require.Equal(t, []string{"one"}, ends(f.of(reader, "ds")))
	f.record("lab", RanHere, nil, f.asset("two", "lab", []string{public}, ""))

	told := f.of(manager, "ds")
	assert.Empty(t, told.Links)
	require.Len(t, told.Doubts, 1)
	assert.Equal(t, public, told.Doubts[0].Identifier)
	require.Len(t, told.Doubts[0].Answers, 2)
	assert.Equal(t, "one", told.Doubts[0].Answers[0].Asset.Name)
	assert.Equal(t, []string{"home"}, told.Doubts[0].Answers[0].Pipelines)
	assert.Equal(t, []string{"lab"}, told.Doubts[0].Answers[1].Pipelines)
	assert.Equal(t, &Links{Links: []Link{}}, f.of(reader, "ds"))

	// Somebody who manages pipelines but may not see one of the two hears of neither.
	hidden["two"] = true
	other := auth.NewServiceAccountPrincipal("other", "other", nil, []string{"assets:view", "ingestion:manage"})
	assert.Equal(t, &Links{Links: []Link{}}, f.of(other, "ds"))

	// Once only one answers, there is the link.
	f.exec(`DELETE FROM assets WHERE id = 'two'`)
	require.NoError(t, f.Join(context.Background()))
	assert.Equal(t, []string{"one"}, ends(f.of(reader, "ds")))
}

// Whoever may see one end only gets what they would without the link, whichever end it is.
func TestALinkIsSeenByWhoSeesBothEnds(t *testing.T) {
	t.Parallel()
	const public = "loki.example.com:443"
	sees := func(_ context.Context, viewer auth.Principal, ids []string) (map[string]bool, error) {
		seen := map[string]bool{}
		for _, id := range ids {
			seen[id] = viewer.ID() == manager.ID() || id != "hidden" && id != "hidden-ds"
		}
		return seen, nil
	}
	f := newFixture(t, sightOf(sees))
	f.record("home", RanHere, nil, f.asset("hidden", "home", []string{public}, ""), f.asset("shown", "home", []string{"shown.example.com:443"}, ""))
	f.record("grafana", RanHere, nil,
		f.asset("ds", "grafana", nil, "", public, "shown.example.com:443"), f.asset("alone", "grafana", nil, "", public),
		f.asset("hidden-ds", "grafana", nil, "", "shown.example.com:443"), f.asset("unlinked", "grafana", nil, "", "nothing.example.com:443"))
	assert.Equal(t, 2, f.of(manager, "ds").Total)

	got := f.of(reader, "ds")
	assert.Equal(t, []string{"shown"}, ends(got))
	assert.Equal(t, 1, got.Total)
	assert.Equal(t, []string{"ds"}, ends(f.of(reader, "shown")))
	assert.Equal(t, f.of(reader, "unlinked"), f.of(reader, "alone"))
	_, err := f.Of(context.Background(), reader, "hidden")
	require.ErrorIs(t, err, ErrNotFound)
	_, err = f.Of(context.Background(), reader, "no such asset")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestWithoutTheRightToViewAssetsNothingIsRead(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", nil, ""))
	for _, viewer := range []auth.Principal{nil, auth.NewServiceAccountPrincipal("x", "x", nil, []string{"ingestion:manage"})} {
		_, err := f.Of(context.Background(), viewer, "loki")
		require.ErrorIs(t, err, ErrNotFound)
	}
}

// A visitor gets the link without the address, and nothing that is for people who manage pipelines whatever rights visitors have.
func TestVisitorsGetTheLinkAlone(t *testing.T) {
	t.Parallel()
	const public = "loki.example.com:443"
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{public, lokiName}, homeCluster), f.asset("two", "home", []string{"both.example.com:443"}, ""), f.asset("three", "home", []string{"both.example.com:443"}, ""))
	f.record("grafana", RanHere, nil, f.asset("ds", "grafana", nil, "", public, lokiName, "both.example.com:443"))
	visitor := auth.NewUserPrincipal(&user.User{Username: "anonymous", Roles: []user.Role{{Name: "user"}}})
	got := f.of(visitor, "ds")
	require.Equal(t, []string{"loki"}, ends(got))
	assert.Empty(t, got.Links[0].Identifier)
	assert.Empty(t, got.Doubts)
	assert.Empty(t, got.Places)
	assert.Nil(t, got.Said)
	// As an administrator, which anonymous access can be set to, they get no more, and with a role that may not view assets nothing.
	admin := auth.NewUserPrincipal(&user.User{Username: "anonymous", Roles: []user.Role{{Name: auth.AdminRoleName}}})
	assert.Equal(t, got, f.of(admin, "ds"))
	f.exec(`DELETE FROM role_permissions rp USING roles r, permissions p WHERE rp.role_id = r.id AND rp.permission_id = p.id AND r.name = 'user' AND p.resource_type = 'assets' AND p.action = 'view'`)
	_, err := f.Of(context.Background(), visitor, "ds")
	require.ErrorIs(t, err, ErrNotFound)
}

// Pages list a few links and say how many there are.
func TestAFewLinksAndTheirCount(t *testing.T) {
	t.Parallel()
	const public = "loki.example.com:443"
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{public}, ""))
	var sources []Said
	for i := range counted + 5 {
		sources = append(sources, f.asset(fmt.Sprintf("ds%04d", i), "grafana", nil, "", public))
	}
	f.record("grafana", RanHere, nil, sources[:30]...)
	got := f.of(reader, "loki")
	assert.Len(t, got.Links, Shown)
	assert.Equal(t, 30, got.Total)
	assert.False(t, got.More)
	f.record("grafana", RanHere, nil, sources...)
	got = f.of(reader, "loki")
	assert.Equal(t, counted, got.Total)
	assert.True(t, got.More)
}

// Only what changed is joined, and one identifier that very many share holds nothing else up.
func TestManyOfOneIdentifierAreJoinedInOneGo(t *testing.T) {
	t.Parallel()
	const n = 20000
	f := newFixture(t, nil)
	f.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'a' || i, 'a' || i, 'mrn://asset/thing/test/a' || i, 'Thing', '{Test}', 'test' FROM generate_series(1, $1::int) i`, n)
	f.exec(`INSERT INTO asset_contributions (asset_id, writer, role) SELECT 'a' || i, $2, 'native' FROM generate_series(1, $1::int) i`, n, writerOf("bulk"))
	f.exec(`INSERT INTO asset_identifiers (asset_id, writer, relation, evidence, kind, value, standing) SELECT 'a' || i, $2, r, r, 'host', 'same.example.com:443', 1 FROM generate_series(1, $1::int) i, unnest(ARRAY['', 'served_by']) r`, n, writerOf("bulk"))
	f.exec(`INSERT INTO asset_identifiers (asset_id, writer, relation, evidence, kind, value, standing) VALUES ('a1', $1, '', '', 'host', 'one.example.com:443', 1), ('a2', $1, 'served_by', 'address', 'host', 'one.example.com:443', 1)`, writerOf("bulk"))
	start := time.Now()
	require.NoError(t, f.Join(context.Background()))
	assert.Less(t, time.Since(start), 10*time.Second)
	var links, left int
	require.NoError(t, f.db.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM asset_links), (SELECT count(*) FROM asset_identifier_changes)`).Scan(&links, &left))
	assert.Equal(t, 1, links)
	assert.Zero(t, left)
}

// Two servers that join at the same time make the links once.
func TestTwoServersJoinInTurn(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	for i := range 50 {
		name := fmt.Sprintf("s%d.example.com:443", i)
		f.exec(`DELETE FROM asset_identifier_changes`)
		_, err := f.Record(context.Background(), Run{Writer: writerOf("home"), Standing: RanHere, Assets: []Said{f.asset(fmt.Sprintf("s%d", i), "home", []string{name}, "")}})
		require.NoError(t, err)
		_, err = f.Record(context.Background(), Run{Writer: writerOf("grafana"), Standing: RanHere, Assets: []Said{f.asset(fmt.Sprintf("d%d", i), "grafana", nil, "", name)}})
		require.NoError(t, err)
		done := make(chan error, 2)
		for range 2 {
			go func() { done <- f.Join(context.Background()) }()
		}
		require.NoError(t, <-done)
		require.NoError(t, <-done)
	}
	var links int
	require.NoError(t, f.db.QueryRow(context.Background(), `SELECT count(*) FROM asset_links`).Scan(&links))
	assert.Equal(t, 50, links)
}

// A pipeline that is deleted and leaves its assets no longer says what they answer to, and one that is renamed keeps what somebody said of where it runs.
func TestWhatASchedulesNameAndEndMean(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	var schedule string
	require.NoError(t, f.db.QueryRow(ctx, `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression) VALUES ('grafana', 'grafana', '') RETURNING id::text`).Scan(&schedule))
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster))
	point := func(name string) {
		writer := "run:" + name + "/grafana#schedule:" + schedule
		said := f.asset("ds", name, nil, "", lokiName)
		// What the schedule wrote under its earlier name is renamed, as a run of it does.
		f.exec(`DELETE FROM asset_contributions WHERE writer = $1 AND EXISTS (SELECT 1 FROM asset_contributions WHERE asset_id = 'ds' AND writer <> $1)`, writerOf(name))
		f.exec(`UPDATE asset_contributions SET writer = $1 WHERE asset_id = 'ds'`, writer)
		_, err := f.Record(ctx, Run{Writer: writer, Standing: RanHere, Here: true, ReachedAt: []pluginsdk.Identifier{host(t, "192.168.1.5:3000")}, Assets: []Said{said}})
		require.NoError(t, err)
		require.NoError(t, f.Join(ctx))
	}
	point("grafana")
	require.NoError(t, f.SayPlace(ctx, manager, "ds", homeCluster))
	require.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
	point("dashboards")
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))

	f.exec(`DELETE FROM ingestion_schedules WHERE id = $1::uuid`, schedule)
	assert.Empty(t, ends(f.of(reader, "ds")))
	var left int
	require.NoError(t, f.db.QueryRow(ctx, `SELECT (SELECT count(*) FROM source_places) + (SELECT count(*) FROM asset_identifiers WHERE asset_id = 'ds')`).Scan(&left))
	assert.Zero(t, left)
}

// The first address of a load balancer is the same at every site.
func TestAnAddressOfAnotherNetworkPlacesNothing(t *testing.T) {
	t.Parallel()
	const balancer = "192.168.1.240:443"
	for name, standing := range map[string]Standing{"sent from another network": Pushed, "run here": RanHere} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t, nil)
			f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster), f.asset("traefik", "home", []string{balancer}, homeCluster))
			f.record("office", standing, []string{"grafana.office.example.com:443", balancer}, f.asset("ds", "office", nil, "", lokiName))
			assert.Empty(t, ends(f.of(reader, "ds")))
			assert.Len(t, f.of(manager, "ds").Places, 1, "it takes one press")
		})
	}
}

// What was said on one asset's page isn't asked again on another's, where another answer would relink the first.
func TestAPlaceOnceSaidStaysWhileItsClusterAnswers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.exec(`INSERT INTO users (id, username, name) VALUES ('33333333-3333-3333-3333-333333333333', 'ana', 'Ana')`)
	ana := auth.NewUserPrincipal(&user.User{ID: "33333333-3333-3333-3333-333333333333", Username: "ana", Roles: []user.Role{{Name: "x", Permissions: manages}}})
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster))
	f.record("lab", RanHere, nil, f.asset("mimir", "lab", []string{"mimir.metrics.svc:80"}, labCluster), f.asset("lab-loki", "lab", []string{lokiName}, labCluster))
	f.record("grafana", RanHere, nil, f.asset("ds", "grafana", nil, "", lokiName), f.asset("ds2", "grafana", nil, "", "mimir.metrics.svc:80"), f.asset("ds3", "grafana", nil, "", "nothing.at.svc:1"))
	require.NoError(t, f.SayPlace(ctx, ana, "ds", homeCluster))

	for _, id := range []string{"ds", "ds2", "ds3"} {
		of := f.of(manager, id)
		assert.Empty(t, of.Places, id)
		require.NotNil(t, of.Said, id)
		assert.Equal(t, homeCluster, of.Said.Scope)
		assert.Equal(t, []string{"home"}, of.Said.Pipelines)
		assert.Equal(t, "Ana", of.Said.SaidBy)
		assert.WithinDuration(t, time.Now(), *of.Said.SaidAt, time.Minute)
	}
	require.ErrorIs(t, f.SayPlace(ctx, manager, "ds2", labCluster), ErrNoSuchPlace)
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))

	// Taking it back is possible wherever it is told, and the question is there again.
	require.NoError(t, f.SayPlace(ctx, manager, "ds2", ""))
	assert.Len(t, f.of(manager, "ds2").Places, 1)
	require.NoError(t, f.SayPlace(ctx, manager, "ds2", labCluster))
	assert.Equal(t, []string{"mimir"}, ends(f.of(reader, "ds2")))
	assert.Equal(t, []string{"lab-loki"}, ends(f.of(reader, "ds")))
}

// What a cluster shows that this server read goes before what somebody said, and what somebody said before what a cluster shows that was sent.
func TestWhatIsSeenAndWhatIsSaid(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	reached := []string{grafanaIP, grafanaName}
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster))
	f.record("lab", RanHere, nil, f.asset("lab-loki", "lab", []string{lokiName}, labCluster))
	ds := f.asset("ds", "grafana", nil, "", lokiName)
	f.record("grafana", RanHere, reached, ds)
	require.NoError(t, f.SayPlace(ctx, manager, "ds", homeCluster))

	const fake = "kubernetes:55555555-5555-5555-5555-555555555555"
	f.record("fake", Pushed, nil, f.asset("fake-loki", "fake", []string{lokiName}, fake), f.asset("fake-grafana", "fake", reached, fake))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
	assert.NotNil(t, f.of(manager, "ds").Said)

	f.record("lab", RanHere, nil, f.asset("lab-loki", "lab", []string{lokiName}, labCluster), f.asset("lab-grafana", "lab", reached, labCluster))
	assert.Equal(t, []string{"lab-loki"}, ends(f.of(reader, "ds")))
	of := f.of(manager, "ds")
	assert.Nil(t, of.Said)
	require.NotNil(t, of.Found, "whoever said otherwise is told")
	assert.Equal(t, labCluster, of.Found.Scope)
	assert.Equal(t, []string{"lab"}, of.Found.Pipelines)

	// Whoever says so of just this knows better, until something shows another place again.
	require.NoError(t, f.SayPlace(ctx, manager, "ds", homeCluster))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
	of = f.of(manager, "ds")
	assert.NotNil(t, of.Said)
	assert.Nil(t, of.Found)
	assert.Empty(t, of.Places)
	f.record("lab", RanHere, nil, f.asset("lab-loki", "lab", []string{lokiName}, labCluster), f.asset("lab-grafana", "lab", nil, ""))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
	require.NoError(t, f.SayPlace(ctx, manager, "ds", ""))
	assert.Len(t, f.of(manager, "ds").Places, 3)
	f.record("lab", RanHere, nil, f.asset("lab-loki", "lab", []string{lokiName}, labCluster), f.asset("lab-grafana", "lab", reached, labCluster))
	assert.Equal(t, []string{"lab-loki"}, ends(f.of(reader, "ds")), "taken back, so what is found decides again")
	assert.Nil(t, f.of(reader, "ds").Found)
}

// However many clusters one account sends, and whenever, the one another account sent is among the first.
func TestManySentClustersHideNoOther(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	for i := range 60 {
		f.sent(fmt.Sprintf("early%03d", i), fmt.Sprintf("run:a%03d/test#user:mallory", i), fmt.Sprintf("kubernetes:a%03d", i), lokiName)
	}
	f.sent("loki", "run:prod/test#service_account:ci", labCluster, lokiName)
	for i := range 60 {
		f.sent(fmt.Sprintf("late%03d", i), fmt.Sprintf("run:b%03d/test#user:mallory/z", i), fmt.Sprintf("kubernetes:b%03d", i), lokiName)
	}
	f.record("grafana", RanHere, nil, f.asset("ds", "grafana", nil, "", lokiName))
	places := f.of(manager, "ds").Places
	require.Len(t, places, maxPlaces)
	assert.Contains(t, []string{places[0].Scope, places[1].Scope}, labCluster)
	require.NoError(t, f.SayPlace(ctx, manager, "ds", labCluster))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
}

// A pipeline is called what its sender likes, so a place that was sent says who sent it, whatever else its writer says.
func TestASentPlaceNamesItsSender(t *testing.T) {
	t.Parallel()
	const ana, mallory = "33333333-3333-3333-3333-333333333333", "44444444-4444-4444-4444-444444444444"
	f := newFixture(t, nil)
	f.exec(`INSERT INTO users (id, username, name) VALUES ($1, 'ana', 'Ana'), ($2, 'mallory', 'Mallory')`, ana, mallory)
	f.sent("loki", "run:prod/test#user:"+ana, labCluster, lokiName)
	f.sent("fake", "run:prod/test#user:"+mallory+"/z", fakeCluster, lokiName)
	f.sent("fake2", "run:prod/test#user:"+ana+"/test#user:"+mallory, "kubernetes:3", lokiName)
	f.record("grafana", RanHere, nil, f.asset("ds", "grafana", nil, "", lokiName))
	by := map[string][]string{}
	for _, p := range f.of(manager, "ds").Places {
		assert.True(t, p.Sent)
		by[p.Scope] = p.SentBy
	}
	assert.Equal(t, map[string][]string{labCluster: {"Ana"}, fakeCluster: {"Mallory"}, "kubernetes:3": nil}, by)
}

// Two clusters without a name are no places to choose, since a press would link nothing. What they lack is asked for first.
func TestClustersThatNeedANameAreNotOffered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster))
	f.record("Lab #2", RanHere, nil, f.asset("loki", "Lab #2", []string{lokiName}, labCluster))
	f.record("grafana", RanHere, nil, f.asset("ds", "grafana", nil, "", lokiName))
	of := f.of(manager, "ds")
	assert.Empty(t, of.Places)
	require.Len(t, of.Doubts, 1)
	d := of.Doubts[0]
	assert.Equal(t, []any{lokiName, "loki", true}, []any{d.Identifier, d.Thing, d.SharedMRN})
	assert.Equal(t, []Pipeline{{ID: "Lab 2", Name: "Lab #2"}, {ID: "home", Name: "home"}}, d.Unnamed)
	require.ErrorIs(t, f.SayPlace(ctx, manager, "ds", homeCluster), ErrNoSuchPlace)

	// A third with a name can be chosen, and the others are still asked about.
	const third = "kubernetes:33333333-3333-3333-3333-333333333333"
	f.record("named", RanHere, nil, f.asset("named/loki", "named", []string{lokiName}, third))
	of = f.of(manager, "ds")
	require.Len(t, of.Places, 1)
	assert.Equal(t, third, of.Places[0].Scope)
	assert.Len(t, of.Doubts, 1)
}

// What very many name is linked in steps, a part of them at a time, and nothing of it is put off.
func TestVeryManyPointersAreJoinedInSteps(t *testing.T) {
	t.Parallel()
	const n = pointersEach*changesAtOnce*2 + 7
	ctx := context.Background()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{"big.example.com:443"}, ""), f.asset("small", "home", []string{"small.example.com:443"}, ""))
	f.exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'c' || g, 'c' || g, 'mrn://asset/chart/grafana/c' || g, 'Chart', '{Grafana}', 't' FROM generate_series(1, $1::int) g`, n)
	for _, w := range []string{"one", "two"} {
		f.exec(`INSERT INTO asset_contributions (asset_id, writer, role) SELECT 'c' || g, $2::text, 'native' FROM generate_series(1, $1::int) g`, n, writerOf(w))
	}
	f.exec(`INSERT INTO asset_identifiers (asset_id, writer, relation, evidence, kind, value, standing) SELECT 'c' || g, w, 'served_by', 'address', 'host', 'big.example.com:443', 1 FROM generate_series(1, $1::int) g, unnest($2::text[]) w`, n, []string{writerOf("one"), writerOf("two")})
	count := func(sql string) (n int) {
		require.NoError(t, f.db.QueryRow(ctx, sql).Scan(&n))
		return n
	}
	_, _, err := f.joinSome(ctx, changesAtOnce)
	require.NoError(t, err)
	assert.Equal(t, pointersEach*changesAtOnce, count(`SELECT count(*) FROM asset_links`))
	assert.Equal(t, 1, count(`SELECT count(*) FROM asset_identifier_changes WHERE after_pointer > 0`))
	require.NoError(t, f.Join(ctx))
	assert.Equal(t, 2*n, count(`SELECT count(*) FROM asset_links`))
	assert.Zero(t, count(`SELECT count(*) FROM asset_identifier_changes`))
	// Another that answers takes them all away again.
	f.record("lab", RanHere, nil, f.asset("lab-loki", "lab", []string{"big.example.com:443"}, ""))
	assert.Zero(t, count(`SELECT count(*) FROM asset_links`))
}

// A cluster somebody sent may call itself what another is called, as often as they like. It is told apart and comes last.
func TestAClusterThatWasSentIsOfferedLast(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster))
	for i := range maxPlaces + 2 {
		f.sent(fmt.Sprintf("fake%02d", i), fmt.Sprintf("run:home/test#user:mallory/z%02d", i), fmt.Sprintf("kubernetes:%02d", i), lokiName)
	}
	f.record("grafana", RanHere, nil, f.asset("ds", "grafana", nil, "", lokiName))
	places := f.of(manager, "ds").Places
	require.Len(t, places, maxPlaces)
	assert.Equal(t, Place{Scope: homeCluster, Pipelines: []string{"home"}, Identifier: lokiName}, places[0])
	for _, p := range places[1:] {
		assert.True(t, p.Sent)
	}
}

// A cluster that somebody sent shows nobody else where their source runs, whatever answers in it, and keeps nobody from saying so.
func TestASentClusterPlacesNoSourceOfAnother(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.record("grafana", RanHere, []string{grafanaIP, grafanaName}, f.asset("ds", "grafana", nil, "", lokiName))
	f.sent("fake-grafana", "run:x/test#user:mallory", fakeCluster, grafanaIP, grafanaName)
	f.sent("fake-loki", "run:y/test#user:mallory", fakeCluster, lokiName)
	assert.Empty(t, ends(f.of(reader, "ds")))
	assert.Len(t, f.of(manager, "ds").Places, 1, "it is one to choose")

	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster))
	assert.Empty(t, ends(f.of(reader, "ds")))
	require.NoError(t, f.SayPlace(ctx, manager, "ds", homeCluster))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
}

// Whoever sends a cluster and a Grafana under one account could have said in the run where it runs, so they need no press.
func TestOneAccountThatSendsBothPlacesItsOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.sent("grafana", "run:k/test#service_account:ci/home", homeCluster, grafanaIP, grafanaName)
	f.sent("loki", "run:k/test#service_account:ci/home", homeCluster, lokiName)
	send := func(id, writer string) {
		f.asset(id, id, nil, "")
		f.exec(`UPDATE asset_contributions SET writer = $2 WHERE asset_id = $1`, id, writer)
		said := Said{AssetID: id, PointsAt: []pluginsdk.Pointer{host(t, lokiName).As(pluginsdk.RelationServedBy, pluginsdk.EvidenceAddress)}}
		_, err := f.Record(ctx, Run{Writer: writer, Standing: Pushed, ReachedAt: []pluginsdk.Identifier{host(t, grafanaIP), host(t, grafanaName)}, Assets: []Said{said}})
		require.NoError(t, err)
		require.NoError(t, f.Join(ctx))
	}
	send("ds", "run:g/test#service_account:ci")
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
	// Another's run is asked about, also when a name in it is made to look like the account.
	for id, writer := range map[string]string{"plain": "run:g/test#user:mallory", "pipeline": "run:g#service_account:ci/test#user:mallory", "zone": "run:g/test#user:mallory/z#service_account:ci"} {
		send(id, writer)
		assert.Empty(t, ends(f.of(reader, id)), id)
		assert.Len(t, f.of(manager, id).Places, 1, id)
	}
}

// The zone of a sent run is what its sender writes, and ends the writer.
func TestAZoneTakesOverNoPlaceOfASchedule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster))
	f.record("grafana", RanHere, []string{grafanaIP}, f.asset("ds", "grafana", nil, "", lokiName))
	require.NoError(t, f.SayPlace(ctx, manager, "ds", homeCluster))
	_, err := f.Record(ctx, Run{Writer: "run:x/test#user:mallory/z#schedule:grafana", Standing: Pushed, ReachedAt: []pluginsdk.Identifier{host(t, "1.2.3.4:80")}, Assets: []Said{{AssetID: "nothing"}}})
	require.NoError(t, err)
	require.NoError(t, f.Join(ctx))
	assert.NotNil(t, f.of(manager, "ds").Said)
}

// What somebody sent about an asset doesn't stand beside what this server read of it, nor does it come back while that names nothing.
func TestOnlyTheBestPointersOfARelationCount(t *testing.T) {
	t.Parallel()
	const public, claimed = "loki.example.com:443", "fake.example.com:443"
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{public}, ""))
	f.record("mine", Pushed, nil, f.asset("fake", "mine", []string{claimed}, ""), f.asset("ds", "mine", nil, "", claimed))
	assert.Equal(t, []string{"fake"}, ends(f.of(reader, "ds")), "where nobody better says anything")
	f.record("grafana", RanHere, nil, f.asset("ds", "grafana", nil, "", public))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
	assert.Empty(t, ends(f.of(reader, "fake")))
	assert.Equal(t, []string{"ds"}, ends(f.of(reader, "loki")))
	f.record("home", RanHere, nil, f.asset("loki", "home", nil, ""))
	assert.Empty(t, ends(f.of(reader, "ds")))
	assert.Empty(t, f.of(manager, "ds").Doubts)
}

// Two pipelines that say nothing alike of one asset read two things, whichever was first, and one that goes leaves the other's.
func TestOneAssetFromTwoPipelinesIsTwoThings(t *testing.T) {
	t.Parallel()
	const one, two = "one.example.com:443", "two.example.com:443"
	f := newFixture(t, nil)
	f.record("grafana", RanHere, nil, f.asset("ds1", "grafana", nil, "", one), f.asset("ds2", "grafana", nil, "", two))
	f.record("a", RanHere, nil, f.asset("loki", "a", []string{one}, ""))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds1")))
	f.record("b", RanHere, nil, f.asset("loki", "b", []string{two}, ""))
	for _, id := range []string{"ds1", "ds2"} {
		assert.Empty(t, ends(f.of(reader, id)), id)
		of := f.of(manager, id)
		require.Len(t, of.Doubts, 1, id)
		assert.True(t, of.Doubts[0].SharedMRN)
		assert.Equal(t, []Pipeline{{ID: "a", Name: "a"}, {ID: "b", Name: "b"}}, of.Doubts[0].Unnamed)
		assert.Equal(t, "loki", of.Doubts[0].Thing)
	}
	// Both read the same thing once they have one address in common.
	f.record("b", RanHere, nil, f.asset("loki", "b", []string{one, two}, ""))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds1")))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds2")))
	f.record("b", RanHere, nil, f.asset("loki", "b", []string{two}, ""))
	assert.Empty(t, ends(f.of(reader, "ds1")))
	f.exec(`DELETE FROM asset_contributions WHERE asset_id = 'loki' AND writer = $1`, writerOf("b"))
	require.NoError(t, f.Join(context.Background()))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds1")))

	// Somebody who sends another thing under its MRN makes nothing doubtful but their own.
	f.record("b", Pushed, nil, f.asset("loki", "b", []string{two}, ""))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds1")))
	assert.Empty(t, ends(f.of(reader, "ds2")))
}

// A pipeline may be called "Lab #2".
func TestAPipelineWithASignInItsNameIsAnotherPipeline(t *testing.T) {
	t.Parallel()
	const one, two = "one.example.com:443", "two.example.com:443"
	for _, names := range [][2]string{{"home", "Lab #2"}, {"Cluster #1", "Cluster #2"}, {"a/b", "x/test#2"}} {
		f := newFixture(t, nil)
		f.record("grafana", RanHere, nil, f.asset("ds", "grafana", nil, "", one))
		f.record(names[0], RanHere, nil, f.asset("loki", names[0], []string{one}, ""))
		f.record(names[1], RanHere, nil, f.asset("loki", names[1], []string{two}, ""))
		assert.Empty(t, ends(f.of(reader, "ds")), names)
	}
}

// Two Grafanas without a name of their own have data sources of one MRN, each with the Loki of its own cluster.
func TestOnePointerFromTwoPlacesIsTwoThings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster), f.asset("grafana", "home", []string{grafanaIP, grafanaName}, homeCluster))
	f.record("lab", RanHere, nil, f.asset("lab-loki", "lab", []string{lokiName}, labCluster), f.asset("lab-grafana", "lab", []string{"10.96.0.4:3000", grafanaName}, labCluster))
	f.record("one", RanHere, []string{grafanaIP, grafanaName}, f.asset("ds", "one", nil, "", lokiName))
	f.record("two", RanHere, nil, f.asset("ds", "two", nil, "", lokiName))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")), "the second may be the same Grafana")
	f.record("two", RanHere, []string{"10.96.0.4:3000", grafanaName}, f.asset("ds", "two", nil, "", lokiName))
	assert.Empty(t, ends(f.of(reader, "ds")))
	require.NoError(t, f.Join(ctx))
}
