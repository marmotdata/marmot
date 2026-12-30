package assetlinks

import (
	"context"
	"fmt"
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
	lokiName    = "loki.monitoring.svc:3100"
	grafanaIP   = "10.43.0.20:3000"
	grafanaName = "grafana.monitoring.svc:3000"
)

var (
	reader  = auth.NewServiceAccountPrincipal("reader", "reader", nil, []string{"assets:view"})
	manager = auth.NewServiceAccountPrincipal("manager", "manager", nil, []string{"assets:view", "ingestion:manage"})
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

func writerOf(pipeline string) string { return "run:" + pipeline + "/test#schedule:" + pipeline }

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
		"reached at the address of a Service there":              {reached: []string{grafanaIP}, linked: true},
		"by its name there as well":                              {reached: []string{grafanaIP, grafanaName}, linked: true},
		"by a public name and the address of a Service":          {reached: []string{grafanaIP, "grafana.example.com:443"}, linked: true},
		"outside the cluster, with the only one connected":       {reached: []string{"192.168.1.50:3000"}},
		"not said where it was reached":                          {},
		"by name only, which every cluster has":                  {reached: []string{grafanaName}},
		"by a name there at an address that isn't":               {reached: []string{grafanaName, "10.43.0.99:3000"}},
		"by a name of another thing than its address":            {reached: []string{"loki.monitoring.svc:3100", grafanaIP}},
		"with another cluster of the same names":                 {reached: []string{grafanaIP}, lab: []string{grafanaName, "10.96.0.4:3000"}, linked: true},
		"with another cluster of the same addresses, never sure": {reached: []string{grafanaIP}, lab: []string{grafanaName, grafanaIP}},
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
	f.record("grafana", RanHere, []string{grafanaIP}, f.asset("ds", "grafana", nil, "", lokiName))
	assert.Empty(t, ends(f.of(reader, "ds")))
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster), f.asset("grafana", "home", []string{grafanaIP}, homeCluster))
	assert.Equal(t, []string{"loki"}, ends(f.of(reader, "ds")))
}

// Somebody who may only push runs can't place a source by claiming its address in a cluster of their own.
func TestALowerStandingPlacesNothingThatIsPlaced(t *testing.T) {
	t.Parallel()
	f := newFixture(t, nil)
	f.record("home", RanHere, nil, f.asset("loki", "home", []string{lokiName}, homeCluster), f.asset("grafana", "home", []string{grafanaIP}, homeCluster))
	f.record("grafana", RanHere, []string{grafanaIP}, f.asset("ds", "grafana", nil, "", lokiName))
	f.record("fake", Pushed, nil, f.asset("fake-loki", "fake", []string{lokiName}, labCluster), f.asset("fake-grafana", "fake", []string{grafanaIP}, labCluster))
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
	require.Equal(t, []Place{{Scope: homeCluster, Pipelines: []string{"home"}}, {Scope: labCluster, Pipelines: []string{"lab"}}}, f.of(manager, "ds").Places)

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
	assert.Contains(t, f.of(manager, "ds").Places, Place{Scope: anew, Pipelines: []string{"home"}})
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
