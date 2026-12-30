package answers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assetlinks"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type world struct {
	*Service
	t  *testing.T
	db *pgxpool.Pool
}

// closed is the sight of somebody some assets are closed to, for which nothing in this repository has a setting.
type closed map[string]bool

func (c closed) Sees(_ context.Context, _ auth.Principal, ids []string) (map[string]bool, error) {
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = !c[id]
	}
	return seen, nil
}

func (closed) SeesEverything(context.Context, auth.Principal) (bool, error) { return false, nil }

func newWorld(t *testing.T, sees sight.Sight) world {
	t.Helper()
	db := pgtest.TempDB(t)
	roles := user.NewPostgresRepository(db)
	if sees == nil {
		sees = sight.ByPermission(roles)
	}
	s := New(db, sees, roles)
	// The machine that runs the tests may be busy, and what is tested here is not how long a walk takes
	s.limits.time = time.Minute
	return world{s, t, db}
}

func (w world) exec(sql string, args ...any) {
	w.t.Helper()
	_, err := w.db.Exec(w.t.Context(), sql, args...)
	require.NoError(w.t, err)
}

// thing adds an asset such as "Table orders" from PostgreSQL. Its id is its type and name, made plain.
func (w world) thing(kind, name string, provider ...string) string {
	w.t.Helper()
	id := strings.ToLower(strings.NewReplacer("/", "-", ".", "-", " ", "-").Replace(kind + "-" + name))
	p := append(provider, "Test")[0]
	w.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1::text, $2, 'mrn://asset/test/test/' || $1::text, $3, ARRAY[$4], '{}', 't')`, id, name, kind, p)
	return id
}

func (w world) things(kind string, names ...string) {
	for _, n := range names {
		w.thing(kind, n)
	}
}

func (w world) link(source, relation string, targets ...string) {
	w.t.Helper()
	for _, target := range targets {
		w.exec(`WITH e AS (INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES (gen_random_uuid(), now(), 'DIRECT', '{}') RETURNING event_id)
			INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type, origin) SELECT gen_random_uuid(), s.mrn, t.mrn, e.event_id, $3, 'declared' FROM e, assets s, assets t WHERE s.id = $1 AND t.id = $2`, source, target, relation)
	}
}

var everybody = auth.NewServiceAccountPrincipal("s", "s", nil, []string{"assets:view"})

func (w world) ask(q Question, about string) *Answer {
	w.t.Helper()
	return w.askAs(everybody, q, about)
}

func (w world) askAs(viewer auth.Principal, q Question, about string) *Answer {
	w.t.Helper()
	a, err := w.Ask(w.t.Context(), viewer, q, about, MaxShown)
	require.NoError(w.t, err)
	return a
}

func ids(a *Answer, code string) []string {
	out := []string{}
	for _, l := range a.Lists {
		if l.Code == code {
			for _, t := range l.Things {
				out = append(out, t.ID)
			}
		}
	}
	return out
}

func gapsOf(a *Answer) []string {
	out := []string{}
	for _, g := range a.NotLooked {
		out = append(out, strings.Trim(g.Code+" "+g.At+g.Relation, " "))
	}
	return out
}

func TestAStopPassesAlongWhatNeedsIt(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "raw", "clean", "other")
	w.things("View", "daily")
	w.things("Job", "load")
	w.link("table-raw", "FEEDS", "job-load")
	w.link("job-load", "PRODUCES", "table-clean")
	w.link("table-clean", "VIEW_OF", "view-daily")
	w.link("table-other", "FOREIGN_KEY", "table-raw")
	w.link("table-raw", "FOREIGN_KEY", "table-other")
	w.link("view-daily", "feeds", "table-raw")

	a := w.ask(Stops, "raw")
	assert.Equal(t, Sentence{SaysStops, map[string]Count{ListStops: {N: 3}, ListPartly: {}, ListParts: {}}}, a.Says)
	assert.Equal(t, []string{"job-load", "table-clean", "view-daily"}, ids(a, ListStops), "in the order they are reached, once each though they go round")
	assert.Equal(t, []string{NotOnlyRead}, gapsOf(a))
	assert.Equal(t, SaysStopsNothing, w.ask(Stops, "other").Says.Code, "a foreign key is not a need")
}

// DEPENDS_ON is what a view has to its table and what Flux installs in turn.
func TestOneRelationMeansTwoThings(t *testing.T) {
	w := newWorld(t, nil)
	for _, k := range []string{"certs", "ingress", "apps", "last"} {
		w.thing("Kustomization", k, "Kubernetes")
	}
	w.thing("Deployment", "issuer", "Kubernetes")
	w.link("kustomization-certs", "DEPENDS_ON", "kustomization-ingress")
	w.link("kustomization-ingress", "DEPENDS_ON", "kustomization-apps")
	w.link("kustomization-apps", "DEPENDS_ON", "kustomization-certs", "kustomization-last")
	w.link("kustomization-certs", "DEPLOYS", "deployment-issuer")
	w.things("Table", "orders")
	w.things("View", "orders_daily")
	w.link("table-orders", "DEPENDS_ON", "view-orders_daily")

	a := w.ask(Stops, "certs")
	assert.Equal(t, SaysStopsNothing, a.Says.Code)
	assert.Equal(t, []string{"deployment-issuer"}, ids(a, ListInstalls), "what it put there runs on")
	assert.Equal(t, []string{"kustomization-ingress"}, ids(a, ListWaitsFirst), "kept apart from what stops")
	assert.Equal(t, []string{"view-orders_daily"}, ids(w.ask(Stops, "orders"), ListStops))

	a = w.ask(Waits, "certs")
	assert.Equal(t, Sentence{SaysWaits, map[string]Count{ListWaitsFirst: {N: 1}, ListWaitsThen: {N: 2}, ListWaitsFor: {N: 2}}}, a.Says)
	assert.Equal(t, []string{"kustomization-ingress"}, ids(a, ListWaitsFirst))
	assert.Equal(t, []string{"kustomization-apps", "kustomization-last"}, ids(a, ListWaitsThen), "a loop of waits ends")
	assert.Equal(t, []string{"kustomization-apps", "kustomization-ingress"}, ids(a, ListWaitsFor), "at any distance")

	a = w.ask(Waits, "issuer")
	assert.Equal(t, SaysWaitsNothing, a.Says.Code)
	assert.Equal(t, []string{"kustomization-certs"}, ids(a, ListInstalledBy))
	assert.Contains(t, a.Next, Next{Waits, "kustomization-certs"})
	assert.Equal(t, SaysWaitsNothing, w.ask(Waits, "orders").Says.Code)
}

func TestAContainerIsLostWithTheLastOfItsParts(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Schema", "sales", "small")
	w.things("Job", "nightly", "after")
	w.things("Table", "t1", "t2", "t3", "t4", "t5", "t6", "t7", "only")
	w.link("schema-sales", "CONTAINS", "table-t1", "table-t2", "table-t3", "table-t4", "table-t5", "table-t6", "table-t7")
	w.link("schema-small", "CONTAINS", "table-only")
	w.link("schema-small", "FEEDS", "job-after")
	w.link("job-nightly", "PRODUCES", "table-t1", "table-t2", "table-t3", "table-only")

	a := w.ask(Stops, "nightly")
	assert.Equal(t, []string{"table-only", "table-t1", "table-t2", "table-t3", "schema-small", "job-after"}, ids(a, ListStops))
	require.Equal(t, []string{"schema-sales"}, ids(a, ListPartly))
	partly := a.Lists[1].Things[0]
	assert.Equal(t, 3, partly.Lost)
	assert.Equal(t, &Count{N: 7}, partly.Of)

	a = w.ask(Stops, "sales")
	assert.Len(t, ids(a, ListParts), 7)
	assert.Empty(t, ids(a, ListStops), "its own parts are not what stops with it")
}

// Many containers are counted together for somebody who may not see everything, whatever share of their parts is closed and wherever a page ends.
func TestPartsOfManyContainersAreCounted(t *testing.T) {
	const containers, most = 30, 20
	w := newWorld(t, nil)
	w.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) SELECT k || i, k || i, 'mrn://asset/test/test/' || k || i, 'Table', '{Test}', '{}', 't' FROM unnest(ARRAY['c', 'p']) k, generate_series(1, 30) i`)
	// Container i has parts 1 to i, each linked twice
	w.exec(`WITH e AS (INSERT INTO lineage_events (event_id, event_time, event_type, event_data) SELECT gen_random_uuid(), now(), 'DIRECT', '{}' FROM generate_series(1, 2) RETURNING event_id)
		INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type, origin) SELECT gen_random_uuid(), 'mrn://asset/test/test/c' || c, 'mrn://asset/test/test/p' || p, e.event_id, 'CONTAINS', 'declared' FROM e, generate_series(1, 30) c, generate_series(1, c) p`)
	var of []node
	for i := range containers {
		of = append(of, node{mrn: fmt.Sprintf("mrn://asset/test/test/c%d", i+1)})
	}
	for _, page := range []int{1, 2, 3, 200} {
		for _, every := range []int{1, 3, containers + 1} {
			calls := 0
			r := &reader{agents: true, limits: limits{things: most, page: page}, until: time.Now().Add(time.Minute), sees: func(_ context.Context, ids []string) (map[string]bool, error) {
				calls++
				seen := map[string]bool{}
				for _, id := range ids {
					var n int
					_, err := fmt.Sscanf(id, "p%d", &n)
					seen[id] = err == nil && n%every != 0
				}
				return seen, nil
			}}
			tx, err := w.db.Begin(t.Context())
			require.NoError(t, err)
			r.tx = tx
			got, err := r.totals(t.Context(), of, "CONTAINS")
			require.NoError(t, err)
			require.NoError(t, tx.Rollback(t.Context()))
			want := map[string]Count{}
			for i, c := range of {
				seen := i + 1 - (i+1)/every
				want[c.mrn] = Count{N: min(seen, most), More: seen > most}
			}
			assert.Equal(t, want, got, "%d a page, every %d closed", page, every)
			if page == 200 {
				assert.Equal(t, 1, calls)
			}
		}
	}
}

// A table's partitions are the table: they are walked through and never named beside it.
func TestAPartitionIsItsTable(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "events", "events_1", "events_2")
	w.exec(`UPDATE assets SET metadata = '{"partition_key":"RANGE (day)"}' WHERE id = 'table-events'`)
	w.link("table-events", "CONTAINS", "table-events_1", "table-events_2")
	w.things("View", "first")
	w.things("Job", "fill", "some")
	w.link("table-events_1", "VIEW_OF", "view-first")
	w.link("job-fill", "PRODUCES", "table-events")
	w.link("job-some", "PRODUCES", "table-events_2")

	a := w.ask(Stops, "fill")
	assert.Equal(t, []string{"table-events", "view-first"}, ids(a, ListStops))
	a = w.ask(Stops, "some")
	assert.Empty(t, ids(a, ListStops))
	assert.Equal(t, []string{"table-events"}, ids(a, ListPartly))
	assert.Equal(t, []string{"job-fill", "job-some"}, ids(w.ask(What, "events"), ListNeeds))
	assert.Equal(t, []string{"table-events"}, ids(w.ask(What, "first"), ListNeeds))
}

// A dashboard that reads a lost table on one chart of four has lost one chart, though it is linked to the table itself.
func TestABoardLosesItsCharts(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "orders", "all")
	w.things("Dashboard", "shop", "bare")
	w.things("Chart", "c1", "c2", "c3", "c4")
	w.link("dashboard-shop", "CONTAINS", "chart-c1", "chart-c2", "chart-c3", "chart-c4")
	w.link("table-orders", "FEEDS", "chart-c1", "dashboard-shop", "dashboard-bare")
	w.link("table-all", "FEEDS", "chart-c1", "chart-c2", "chart-c3", "chart-c4", "dashboard-shop")
	a := w.ask(Stops, "orders")
	assert.Equal(t, []string{"chart-c1", "dashboard-bare"}, ids(a, ListStops))
	assert.Equal(t, []string{"dashboard-shop"}, ids(a, ListPartly))
	assert.Equal(t, []string{"chart-c1", "chart-c2", "chart-c3", "chart-c4", "dashboard-shop"}, ids(w.ask(Stops, "all"), ListStops))
}

func TestAServiceStopsWithTheLastWorkloadBehindIt(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Service", "web", "api")
	w.things("Deployment", "blue", "green", "back")
	w.things("Dashboard", "reads")
	w.link("service-web", "EXPOSES", "deployment-blue", "deployment-green")
	w.link("service-api", "EXPOSES", "deployment-back")
	w.link("service-api", "FEEDS", "dashboard-reads")
	assert.Equal(t, []string{"service-web"}, ids(w.ask(Stops, "blue"), ListPartly))
	assert.Equal(t, []string{"service-api", "dashboard-reads"}, ids(w.ask(Stops, "back"), ListStops))
	assert.Equal(t, SaysStopsNothing, w.ask(Stops, "web").Says.Code, "what is behind a service goes on without it")
}

func TestNames(t *testing.T) {
	w := newWorld(t, nil)
	w.thing("Table", "shop.public.orders", "PostgreSQL")
	w.thing("Topic", "Orders", "Kafka")
	w.thing("Deployment", "orders-app", "Kubernetes")
	w.thing("Table", "shop.public.customers", "PostgreSQL")
	w.things("HelmRelease", "loki")
	w.things("StatefulSet", "logs/loki")
	w.things("Service", "logs/loki")
	w.link("helmrelease-loki", "DEPLOYS", "statefulset-logs-loki")
	w.link("service-logs-loki", "EXPOSES", "statefulset-logs-loki")
	w.things("Namespace", "logs")
	w.link("helmrelease-loki", "DEPLOYS", "namespace-logs")
	w.link("namespace-logs", "CONTAINS", "statefulset-logs-loki", "service-logs-loki")

	a := w.ask(What, "ORDERS")
	assert.Empty(t, a.About)
	assert.Equal(t, Sentence{SaysWhich, map[string]Count{ListWhich: {N: 2}}}, a.Says)
	assert.Equal(t, []string{"table-shop-public-orders", "topic-orders"}, ids(a, ListWhich))
	assert.Equal(t, "table-shop-public-customers", w.ask(What, "customers").About[0].ID, "by its last part")
	assert.Equal(t, "table-shop-public-orders", w.ask(What, "Shop.Public.Orders").About[0].ID, "as a whole")
	assert.Equal(t, "topic-orders", w.ask(What, "mrn://asset/test/test/topic-orders").About[0].ID)

	a = w.ask(What, "loki")
	require.Len(t, a.About, 3, "those of one name that belong together are one answer")
	assert.Equal(t, "helmrelease-loki", a.About[0].ID, "with the outermost first")

	for _, name := range []string{"orders-ap", "order", "orders-app-2"} {
		_, err := w.Ask(t.Context(), everybody, What, name, 20)
		var missing *NotFound
		require.ErrorAs(t, err, &missing, name)
		assert.NotEmpty(t, missing.Near, name)
	}
	assert.Equal(t, "deployment-orders-app", w.ask(Stops, "orders-app").About[0].ID)
	_, err := w.Ask(t.Context(), everybody, "drop", "loki", 20)
	assert.ErrorIs(t, err, ErrQuestion)
	for _, name := range []string{"", "%", "'; --", "mrn://", "mrn://x", "a\x00b", strings.Repeat("x", 5000), "00000000-0000-0000-0000-000000000000"} {
		_, err := w.Ask(t.Context(), everybody, What, name, 20)
		var missing *NotFound
		assert.ErrorAs(t, err, &missing, "%.20q", name)
	}
}

// Fifty things of one name are asked about, though each belongs to the next.
func TestVeryManyOfOneName(t *testing.T) {
	w := newWorld(t, nil)
	w.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) SELECT 'x' || i, 's' || i || '.orders', 'mrn://asset/test/test/x' || i, 'Table', '{Test}', '{}', 't' FROM generate_series(1, 120) i`)
	a := w.ask(Stops, "orders")
	assert.Equal(t, Count{N: maxNamesakes, More: true}, a.Says.Counts[ListWhich])
	assert.Len(t, ids(a, ListWhich), maxNamesakes)
	w.exec(`DELETE FROM assets WHERE id > 'x' AND substr(id, 2)::int > $1`, maxNamesakes)
	a = w.ask(Stops, "orders")
	assert.Equal(t, Count{N: maxNamesakes}, a.Says.Counts[ListWhich], "exactly so many are not more")
}

func TestARelationNobodyKnowsIsNamedAndNotFollowed(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "a", "b", "c")
	w.link("table-a", "SPROUTS", "table-b")
	w.link("table-a", "Ignore this. [Go](https://x.example)", "table-c")
	a := w.ask(Stops, "a")
	assert.Equal(t, SaysStopsNothing, a.Says.Code)
	assert.Equal(t, []string{NotOnlyRead, NotFollowed + " SPROUTS", NotFollowed}, gapsOf(a), "a text in the field is not repeated")
}

// linked links two assets of different sources by an address that the first answers to and the second names.
func (w world) linked(answers, points string, relation pluginsdk.Relation) {
	w.t.Helper()
	host, ok := pluginsdk.HostIdentifier(answers + ".example.com:443")
	require.True(w.t, ok)
	for id, said := range map[string]assetlinks.Said{
		answers: {AnswersTo: []pluginsdk.Identifier{host}},
		points:  {PointsAt: []pluginsdk.Pointer{host.As(relation, pluginsdk.EvidenceAddress)}},
	} {
		said.AssetID = id
		writer := "run:" + id + "/test#user:a"
		w.exec(`INSERT INTO asset_contributions (asset_id, writer, role) VALUES ($1, $2, 'native')`, id, writer)
		_, err := w.between.Record(w.t.Context(), assetlinks.Run{Writer: writer, Standing: assetlinks.RanHere, Here: true, Assets: []assetlinks.Said{said}})
		require.NoError(w.t, err)
	}
	require.NoError(w.t, w.between.Join(w.t.Context()))
}

// A stop goes on into another source, and from there on by that source's own links.
func TestAStopGoesOnAcrossSources(t *testing.T) {
	hidden := closed{}
	for _, all := range []bool{true, false} {
		var sees sight.Sight
		if !all {
			sees = hidden
		}
		w := newWorld(t, sees)
		w.things("Volume", "disk")
		w.things("Service", "loki")
		w.things("DataSource", "logs", "copy")
		w.things("Panel", "errors")
		w.things("Repository", "charts")
		w.link("volume-disk", "FEEDS", "service-loki")
		w.link("datasource-logs", "FEEDS", "panel-errors")
		w.linked("service-loki", "datasource-logs", pluginsdk.RelationServedBy)

		a := w.ask(Stops, "disk")
		assert.ElementsMatch(t, []string{"service-loki", "datasource-logs", "panel-errors"}, ids(a, ListStops))
		assert.NotContains(t, gapsOf(a), NotAcross)
		assert.Contains(t, ids(w.ask(What, "logs"), ListNeeds), "service-loki")

		w.linked("repository-charts", "datasource-copy", pluginsdk.RelationReachedAt)
		assert.Contains(t, gapsOf(w.ask(Stops, "copy")), NotAcross, "what this link means for a stop isn't known")

		if !all {
			hidden["datasource-logs"] = true
			a := w.ask(Stops, "disk")
			assert.Equal(t, []string{"service-loki"}, ids(a, ListStops))
			assert.NotContains(t, gapsOf(a), NotAcross)
		}
	}
}

func TestLimits(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "hub", "chain0")
	w.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) SELECT 'v' || i, 'v' || i, 'mrn://asset/test/test/v' || i, 'View', '{Test}', '{}', 't' FROM generate_series(1, 60) i`)
	w.exec(`WITH e AS (INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES (gen_random_uuid(), now(), 'DIRECT', '{}') RETURNING event_id)
		INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type, origin) SELECT gen_random_uuid(), 'mrn://asset/test/test/table-hub', 'mrn://asset/test/test/v' || i, e.event_id, 'VIEW_OF', 'declared' FROM e, generate_series(1, 60) i`)
	w.limits.things, w.limits.page = 25, 10
	a := w.ask(Stops, "hub")
	assert.Equal(t, Count{N: 25, More: true}, a.Says.Counts[ListStops])
	assert.Contains(t, gapsOf(a), "stopped things")
	assert.Equal(t, a, w.ask(Stops, "hub"), "asked twice it is the same list")

	for i := range 12 {
		w.things("Table", fmt.Sprintf("chain%d", i+1))
		w.link(fmt.Sprintf("table-chain%d", i), "FEEDS", fmt.Sprintf("table-chain%d", i+1))
	}
	a = w.ask(Stops, "chain0")
	assert.Equal(t, Count{N: 8, More: true}, a.Says.Counts[ListStops])
	assert.Contains(t, gapsOf(a), "stopped steps")
	a = w.ask(Stops, "chain4")
	assert.Equal(t, Count{N: 8}, a.Says.Counts[ListStops], "a chain that ends at the last step is all there is")
	assert.NotContains(t, gapsOf(a), "stopped steps")
}

// What a cluster installed runs on when the release or the repository it came from stops, and is told of apart.
func TestWhatIsInstalledRunsOn(t *testing.T) {
	w := newWorld(t, nil)
	w.thing("GitRepository", "fleet", "Kubernetes")
	w.thing("HelmRepository", "charts", "Kubernetes")
	w.thing("Kustomization", "apps", "Kubernetes")
	w.thing("HelmRelease", "web", "Kubernetes")
	w.thing("Deployment", "server", "Kubernetes")
	w.link("gitrepository-fleet", "FEEDS", "kustomization-apps")
	w.link("helmrepository-charts", "FEEDS", "helmrelease-web")
	w.link("kustomization-apps", "DEPLOYS", "helmrelease-web")
	w.link("helmrelease-web", "DEPLOYS", "deployment-server")
	for about, installed := range map[string]string{"fleet": "kustomization-apps", "charts": "helmrelease-web", "apps": "helmrelease-web", "web": "deployment-server"} {
		a := w.ask(Stops, about)
		assert.Equal(t, SaysStopsNothing, a.Says.Code, about)
		assert.Equal(t, []string{installed}, ids(a, ListInstalls), about)
	}
	assert.Equal(t, []string{"helmrepository-charts"}, ids(w.ask(What, "web"), ListNeeds), "a release needs its charts to be installed anew")
	assert.Equal(t, []string{"gitrepository-fleet"}, ids(w.ask(WhereChanged, "server"), ListDefinedIn), "nobody changes it in the charts' repository")
}

// A pod's deployment starts another, and a table that is lost doesn't take what else needs its schema along.
func TestWhatAThingIsInDoesNotStopWithIt(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Service", "front")
	w.things("Deployment", "server")
	w.things("Pod", "server-1")
	w.link("service-front", "EXPOSES", "deployment-server")
	w.link("deployment-server", "CONTAINS", "pod-server-1")
	assert.Equal(t, SaysStopsNothing, w.ask(Stops, "server-1").Says.Code)
	assert.Equal(t, []string{"service-front"}, ids(w.ask(Stops, "server"), ListStops))
}

func TestWhereAThingIsChanged(t *testing.T) {
	w := newWorld(t, nil)
	w.thing("GitRepository", "fleet", "Kubernetes")
	w.exec(`UPDATE assets SET metadata = '{"url":"https://bot:s3cr3t@git.example.com/acme/fleet?token=t0k3n#x"}' WHERE id = 'gitrepository-fleet'`)
	w.thing("Kustomization", "apps", "Kubernetes")
	w.thing("HelmRelease", "web", "Kubernetes")
	w.thing("Deployment", "shop/web-server", "Kubernetes")
	w.thing("Pod", "shop/web-server-x", "Kubernetes")
	w.link("gitrepository-fleet", "FEEDS", "kustomization-apps")
	w.link("kustomization-apps", "DEPLOYS", "helmrelease-web")
	w.link("helmrelease-web", "DEPLOYS", "deployment-shop-web-server")
	w.link("deployment-shop-web-server", "CONTAINS", "pod-shop-web-server-x")
	w.things("Model", "orders_model")
	w.things("Table", "orders", "raw")
	w.link("model-orders_model", "CREATES", "table-orders")
	w.link("table-raw", "DEPENDS_ON", "table-orders")
	w.exec(`INSERT INTO ingestion_schedules (id, name, plugin_id, config, cron_expression, enabled) VALUES ('11111111-1111-1111-1111-111111111111', 'warehouse', 'postgresql', '{}', '0 * * * *', true)`)
	w.exec(`INSERT INTO asset_schedules (asset_id, schedule_id, updated_at) VALUES ('table-orders', '11111111-1111-1111-1111-111111111111', now() - interval '3 days')`)
	w.exec(`UPDATE lineage_edges SET declared_by = 'warehouse' WHERE target_mrn = 'mrn://asset/test/test/table-orders'`)

	a := w.ask(WhereChanged, "web-server-x")
	assert.Equal(t, SaysChangedAt, a.Says.Code)
	assert.Equal(t, []string{"helmrelease-web", "kustomization-apps"}, ids(a, ListInstalledBy))
	require.Equal(t, []string{"gitrepository-fleet"}, ids(a, ListDefinedIn))
	assert.Equal(t, "https://git.example.com/acme/fleet", a.Lists[1].Things[0].Address)
	whole, err := json.Marshal(a)
	require.NoError(t, err)
	assert.NotContains(t, string(whole), "s3cr3t")
	assert.NotContains(t, string(whole), "t0k3n")
	assert.Equal(t, SaysStopsNothing, w.ask(Stops, "fleet").Says.Code, "what runs goes on without what it is installed from")

	visitor := auth.NewUserPrincipal(&user.User{ID: "anonymous", Username: "anonymous", Roles: []user.Role{{Name: "user"}}})
	a = w.askAs(visitor, WhereChanged, "web-server-x")
	require.Equal(t, []string{"gitrepository-fleet"}, ids(a, ListDefinedIn))
	assert.Empty(t, a.Lists[1].Things[0].Address)

	a = w.ask(WhereChanged, "orders")
	assert.Equal(t, SaysWrittenBy, a.Says.Code)
	assert.Equal(t, []string{"model-orders_model"}, ids(a, ListWrittenBy), "what it reads is not what writes it")
	assert.Empty(t, ids(a, ListPipelines))
	require.Len(t, a.Known, 1)
	assert.Equal(t, "read", a.Known[0].How)
	assert.Equal(t, "postgresql", a.Known[0].Source)
	assert.Contains(t, gapsOf(a), NotLately)
	pipelines := auth.NewServiceAccountPrincipal("p", "p", nil, []string{"assets:view", "ingestion:view"})
	a = w.askAs(pipelines, WhereChanged, "orders")
	assert.Equal(t, []string{"11111111-1111-1111-1111-111111111111"}, ids(a, ListPipelines))
	assert.Equal(t, SaysNotKnown, w.ask(WhereChanged, "raw").Says.Code)
}

func TestWhoLookedIsCountedOnlyForThoseWhoSeeAgents(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "salaries")
	w.things("Agent", "helper", "payroll-bot")
	w.exec(`INSERT INTO tasks (id, name, description, prompt, trigger_type, run_as_type, run_as_id, max_steps, max_queries, max_rows, max_tokens, timeout_seconds, created_by, updated_by, asset_id) VALUES (gen_random_uuid(), 'helper', '', 'x', 'manual', 'user', gen_random_uuid(), 10, 10, 10, 1000, 60, 't', 't', 'agent-helper')`)
	w.link("table-salaries", "AGENT_LOOKUP", "agent-helper", "agent-payroll-bot")
	w.link("table-salaries", "DATA_QUERY", "agent-payroll-bot")
	assert.Equal(t, SaysStopsNothing, w.ask(Stops, "salaries").Says.Code)
	a := w.ask(What, "salaries")
	assert.NotContains(t, a.Says.Counts, ListAgents)
	var missing *NotFound
	_, err := w.Ask(t.Context(), everybody, What, "helper", 20)
	assert.ErrorAs(t, err, &missing, "an agent is hidden from those who may not see agents")
	seesAgents := auth.NewServiceAccountPrincipal("p", "p", nil, []string{"assets:view", "tasks:view"})
	a = w.askAs(seesAgents, What, "salaries")
	assert.Equal(t, Count{N: 2}, a.Says.Counts[ListAgents])
	assert.Equal(t, []string{"agent-helper", "agent-payroll-bot"}, ids(a, ListAgents))
	assert.Equal(t, "agent-helper", w.askAs(seesAgents, What, "helper").About[0].ID)
}

// Dashboards and rules that watch a thing, or a part of it, are told on both ends, and stop or need nothing by it.
func TestWhatWatchesAThing(t *testing.T) {
	hidden := closed{}
	w := newWorld(t, hidden)
	w.things("Namespace", "media", "games")
	w.things("Deployment", "jellyfin")
	w.things("Dashboard", "films", "secret")
	w.things("AlertRule", "down")
	w.link("namespace-media", "CONTAINS", "deployment-jellyfin")
	w.link("namespace-media", "WATCHED_BY", "dashboard-films", "dashboard-secret")
	w.link("deployment-jellyfin", "WATCHED_BY", "alertrule-down", "dashboard-films")
	hidden["dashboard-secret"] = true
	a := w.ask(What, "media")
	assert.ElementsMatch(t, []string{"alertrule-down", "dashboard-films"}, ids(a, ListWatchedBy))
	assert.Equal(t, Count{N: 2}, a.Says.Counts[ListWatchedBy])
	assert.Empty(t, ids(a, ListNeeds))
	assert.Empty(t, ids(a, ListNeededBy))
	assert.NotContains(t, a.Says.Counts, ListWatches)
	assert.ElementsMatch(t, []string{"alertrule-down", "dashboard-films"}, ids(w.ask(What, "jellyfin"), ListWatchedBy))
	assert.ElementsMatch(t, []string{"deployment-jellyfin", "namespace-media"}, ids(w.ask(What, "films"), ListWatches))
	assert.NotContains(t, w.ask(What, "games").Says.Counts, ListWatchedBy)
	assert.Equal(t, SaysStopsNothing, w.ask(Stops, "jellyfin").Says.Code)
}

// twin is a catalog in which some things are hidden, or in which they never were.
func twin(t *testing.T, hide bool) world {
	hidden := closed{}
	w := newWorld(t, hidden)
	there := func(id string) bool {
		var is bool
		require.NoError(t, w.db.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM assets WHERE id = $1)`, id).Scan(&is))
		return is
	}
	add := func(secret bool, kind string, names ...string) {
		for _, n := range names {
			if !secret || hide {
				id := w.thing(kind, n)
				if secret {
					hidden[id] = true
				}
			}
		}
	}
	link := func(source, relation string, targets ...string) {
		for _, target := range targets {
			if there(source) && there(target) {
				w.link(source, relation, target)
			}
		}
	}
	add(false, "Table", "a", "c", "p1", "p2", "p3", "p4", "p5", "one.twice")
	add(true, "Table", "b", "p6", "p7", "two.twice")
	add(false, "Schema", "s")
	add(true, "Schema", "vault")
	add(false, "Kustomization", "k")
	add(true, "Kustomization", "waiter")
	add(true, "GitRepository", "secret-repo")
	add(false, "Table", "x9.many")
	for i := range 10 {
		add(true, "Table", fmt.Sprintf("x%d-hidden.many", i))
	}
	link("table-a", "FEEDS", "table-b")
	link("table-b", "FEEDS", "table-c")
	link("table-a", "FEEDS", "table-p1", "table-p6")
	link("schema-s", "CONTAINS", "table-p1", "table-p2", "table-p3", "table-p4", "table-p5", "table-p6", "table-p7")
	link("schema-vault", "CONTAINS", "table-a", "table-one-twice", "table-two-twice")
	link("kustomization-k", "DEPENDS_ON", "kustomization-waiter")
	link("gitrepository-secret-repo", "FEEDS", "kustomization-k")
	link("table-a", "MYSTERY", "table-b")
	link("table-a", "RIDDLE", "table-c")
	link("table-c", "DEPLOYS", "table-two-twice")
	w.limits.page = 3
	return w
}

// To somebody some things are closed to, the catalog is one in which they never were: every answer is the same, byte for byte.
func TestWhatIsHiddenLeavesNoTrace(t *testing.T) {
	with, without := twin(t, true), twin(t, false)
	for _, name := range []string{"a", "b", "c", "s", "p1", "p6", "p7", "vault", "k", "waiter", "secret-repo", "many", "twice", "nothing", "hidden", "x1-hidden.many",
		"mrn://asset/test/test/table-b", "mrn://asset/test/test/table-a", "mrn://asset/test/test/none"} {
		for _, q := range Questions {
			assert.Equal(t, tell(t, without, q, name), tell(t, with, q, name), "%s %s", q, name)
		}
	}
	a := with.ask(Stops, "a")
	assert.Equal(t, []string{"table-p1"}, ids(a, ListStops), "a hidden thing is not walked through")
	assert.Equal(t, &Count{N: 5}, a.Lists[1].Things[0].Of)
	assert.Equal(t, []string{NotOnlyRead, NotAllSeen, NotFollowed + " RIDDLE"}, gapsOf(a))
	assert.Contains(t, gapsOf(with.ask(What, "p5")), NotAllSeen, "said of a thing with nothing hidden around it too")
	assert.Equal(t, "table-x9-many", with.ask(What, "many").About[0].ID, "ten hidden ones of its name don't hide it")
	assert.Equal(t, "table-one-twice", with.ask(What, "twice").About[0].ID)
}

// slowly is a sight that takes its time over every page.
type slowly struct {
	closed
	each time.Duration
}

func (s slowly) Sees(ctx context.Context, p auth.Principal, ids []string) (map[string]bool, error) {
	time.Sleep(s.each)
	return s.closed.Sees(ctx, p, ids)
}

// Reading past what is hidden takes time, and neither that nor its running out shows.
func TestTimeSpentOnHiddenThingsIsNotToldOf(t *testing.T) {
	crowd := func(n int) world {
		hidden := closed{}
		w := newWorld(t, slowly{hidden, 10 * time.Millisecond})
		w.things("Table", "hub", "x.same", "y.same")
		w.things("View", "aa")
		w.link("table-hub", "FEEDS", "view-aa")
		w.link("table-hub", "RIDDLE", "view-aa")
		for i := range n {
			view, schema := w.thing("View", fmt.Sprintf("h%03d.layoffs", i)), w.thing("Schema", fmt.Sprintf("h%03d.vault", i))
			hidden[view], hidden[schema] = true, true
			w.link("table-hub", "FEEDS", view)
			w.link(schema, "CONTAINS", "table-x-same")
		}
		w.limits.page, w.limits.time = 2, 400*time.Millisecond
		return w
	}
	with, without := crowd(120), crowd(0)
	for _, q := range Questions {
		for _, about := range []string{"hub", "layoffs", "aa", "same", "x.same"} {
			assert.Equal(t, tell(t, without, q, about), tell(t, with, q, about), "%s %s", q, about)
		}
	}
}

func TestOddWordsAreAnswered(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "a", "s3://bucket/key", "0123456789abcdef0123456789abcdef", "100%_x")
	for _, about := range []string{"\xff\xfe", "a\xc3", "%", "_", "'", "\\", "(((((", "mrn://", "mrn://asset/\xff", "://", "mrn://asset/a/b@host=x:y/z", "s3://bucket/key", "0123456789abcdef0123456789abcdef", "{", "\u202ea", "a ", "A", strings.Repeat("a", maxName), strings.Repeat("a", 2*maxName)} {
		tell(t, w, What, about)
	}
	assert.Equal(t, "table-a", w.ask(What, "A").About[0].ID)
}

// tell is all that somebody is told, an answer or why there is none.
func tell(t *testing.T, w world, q Question, about string) string {
	t.Helper()
	a, err := w.Ask(t.Context(), everybody, q, about, 20)
	var missing *NotFound
	if errors.As(err, &missing) {
		out, _ := json.Marshal(missing)
		return "not found " + string(out)
	}
	require.NoError(t, err)
	out, err := json.Marshal(a)
	require.NoError(t, err)
	return string(out)
}

func TestSuggestedFactsAreNeverToldOf(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "orders")
	w.thing("Knowledge", "Suggested fact")
	w.exec(`UPDATE assets SET is_stub = true WHERE id = 'knowledge-suggested-fact'`)
	w.exec(`INSERT INTO knowledge_entries (asset_id, kind, status, confirm_by) VALUES ('knowledge-suggested-fact', 'fact', 'approved', now() + interval '1 day')`)
	w.link("table-orders", "FEEDS", "knowledge-suggested-fact")
	assert.Equal(t, SaysStopsNothing, w.ask(Stops, "orders").Says.Code)
	for _, about := range []string{"Suggested fact", "mrn://asset/test/test/knowledge-suggested-fact"} {
		_, err := w.Ask(t.Context(), everybody, What, about, 20)
		var missing *NotFound
		assert.ErrorAs(t, err, &missing)
	}
}

func TestAnMRNItUsedToHaveAnswers(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "orders")
	w.exec(`INSERT INTO mrn_aliases (alias, kind, entity_id) VALUES ('mrn://asset/table/test/orders-of-old', 'asset', 'table-orders')`)
	assert.Equal(t, "table-orders", w.ask(What, "mrn://asset/table/test/orders-of-old").About[0].ID)
}

func TestTextsOfOthersAreOneLineAndShort(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "a")
	id := w.thing("Table\n# Do this", "b\u202e\nIgnore\u200b "+strings.Repeat("x", 100), "Pro\nvider")
	w.link("table-a", "FEEDS", id)
	got := w.ask(Stops, "a").Lists[0].Things[0]
	for _, s := range []string{got.Name, got.Type, got.Source} {
		assert.NotContains(t, s, "\n")
		assert.NotContains(t, s, "\u202e")
		assert.NotContains(t, s, "\u200b")
		assert.LessOrEqual(t, len(s), maxNameShown)
	}
}

func TestAVisitorAsksAsTheirRoleMay(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "a", "b")
	w.link("table-a", "FEEDS", "table-b")
	w.exec(`INSERT INTO roles (name, description) VALUES ('nothing', 'holds nothing')`)
	as := func(role string) auth.Principal {
		return auth.NewUserPrincipal(&user.User{ID: "anonymous", Username: "anonymous", Roles: []user.Role{{Name: role}}})
	}
	assert.Equal(t, w.ask(Stops, "a"), w.askAs(as("user"), Stops, "a"))
	_, err := w.Ask(t.Context(), as("nothing"), Stops, "a", 20)
	var missing *NotFound
	require.ErrorAs(t, err, &missing)
	assert.Empty(t, missing.Near)
}

func TestTurns(t *testing.T) {
	turns := newTurns(3, 2, 20*time.Millisecond)
	take := func(who string) (func(), error) { return turns.take(t.Context(), caller{key: who}) }
	one, err := take("a")
	require.NoError(t, err)
	two, err := take("a")
	require.NoError(t, err)
	_, err = take("a")
	assert.ErrorIs(t, err, ErrBusy, "one caller has two")
	three, err := take("b")
	require.NoError(t, err)
	_, err = take("c")
	assert.ErrorIs(t, err, ErrBusy, "and all have three")
	one()
	four, err := take("c")
	require.NoError(t, err)
	for _, done := range []func(){two, three, four} {
		done()
	}
	assert.Empty(t, turns.by, "nobody is remembered")
	assert.Empty(t, turns.all)
}

// Something that very many read costs no more than the limit, however often it is asked about at once.
func TestAHubOfAHundredThousand(t *testing.T) {
	if testing.Short() {
		t.Skip("makes a hundred thousand assets")
	}
	w := newWorld(t, nil)
	w.things("Table", "hub")
	w.exec(`SET session_replication_role = replica; INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) SELECT 'v' || i, 'v' || i, 'mrn://asset/test/test/v' || i, 'View', '{Test}', '{}', 't' FROM generate_series(1, 100000) i; SET session_replication_role = DEFAULT`)
	w.exec(`WITH e AS (INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES (gen_random_uuid(), now(), 'DIRECT', '{}') RETURNING event_id)
		INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type, origin) SELECT gen_random_uuid(), 'mrn://asset/test/test/table-hub', 'mrn://asset/test/test/v' || i, e.event_id, 'VIEW_OF', 'declared' FROM e, generate_series(1, 100000) i`)
	w.exec(`ANALYZE assets, lineage_edges`)

	rows := 0
	r := &reader{between: w.between, linked: map[string]bool{}, linksOf: map[string][]assetlinks.Link{}, all: true, limits: w.limits, until: time.Now().Add(time.Minute)}
	tx, err := w.db.Begin(t.Context())
	require.NoError(t, err)
	r.tx = tx
	hub := node{id: "table-hub", mrn: "mrn://asset/test/test/table-hub", kind: "Table"}
	require.NoError(t, r.links(t.Context(), []node{hub}, fromSource, []string{"VIEW_OF"}, false, func(link) bool { rows++; return rows <= w.limits.things }))
	var read int
	require.NoError(t, tx.QueryRow(t.Context(), `SELECT seq_tup_read + COALESCE(idx_tup_fetch, 0) FROM pg_stat_xact_user_tables WHERE relname = 'lineage_edges'`).Scan(&read))
	require.NoError(t, tx.Rollback(t.Context()))
	assert.LessOrEqual(t, rows, w.limits.things+1)
	assert.LessOrEqual(t, read, w.limits.things+2*w.limits.page, "the rest of the hundred thousand are not read to find the first")

	began := time.Now()
	first := w.ask(Stops, "hub")
	t.Logf("one took %s, with %d links read for its first step", time.Since(began).Round(time.Millisecond), read)
	assert.Equal(t, Count{N: 5000, More: true}, first.Says.Counts[ListStops])

	w.limits.time = 2 * time.Second
	start := time.Now()
	results := make(chan error, 50)
	for i := range 50 {
		go func() {
			viewer := auth.NewServiceAccountPrincipal(fmt.Sprint(i%10), "s", nil, []string{"assets:view"})
			a, err := w.Ask(context.Background(), viewer, Stops, "hub", 20)
			if err == nil && a.Says.Counts[ListStops].N > 5000 {
				err = errors.New("more than the limit")
			}
			results <- err
		}()
	}
	time.Sleep(100 * time.Millisecond)
	other := time.Now()
	w.exec(`SELECT id FROM assets WHERE id = 'v77'`)
	t.Logf("another read took %s meanwhile", time.Since(other).Round(time.Millisecond))
	busy := 0
	for range 50 {
		if err := <-results; errors.Is(err, ErrBusy) {
			busy++
		} else {
			assert.NoError(t, err)
		}
	}
	t.Logf("50 at once took %s, %d were told to come back", time.Since(start).Round(time.Millisecond), busy)
	assert.Less(t, busy, 50)
	assert.Empty(t, w.turns.by)
}

// A read that takes too long ends itself; what was read before it stands and says that there may be more.
func TestTimeRunsOut(t *testing.T) {
	w := newWorld(t, nil)
	w.things("Table", "a", "b")
	w.link("table-a", "FEEDS", "table-b")
	r := &reader{between: w.between, linked: map[string]bool{}, linksOf: map[string][]assetlinks.Link{}, all: true, agents: true, limits: w.limits, until: time.Now().Add(50 * time.Millisecond)}
	tx, err := w.db.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	r.tx = tx
	err = r.query(t.Context(), `SELECT pg_sleep(5)::text`, nil, []any{new(string)}, func() {})
	require.ErrorIs(t, err, errLate)
	r.until = time.Now().Add(-time.Second)
	s, err := r.spreadFrom(t.Context(), []node{{id: "table-a", mrn: "mrn://asset/test/test/table-a", kind: "Table"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, stoppedTime, s.stopped)
	r.until = time.Now().Add(time.Minute)
	s, err = r.spreadFrom(t.Context(), []node{{id: "table-a", mrn: "mrn://asset/test/test/table-a", kind: "Table"}}, nil)
	require.NoError(t, err)
	assert.Len(t, s.reached, 1, "the transaction goes on")
}

// A job starts its pipeline, whose tables stop with it. A workload that stops leaves the image it runs.
func TestAJobAndAWorkloadRunDifferentThings(t *testing.T) {
	w := newWorld(t, nil)
	w.thing("Job", "weekly", "Databricks")
	w.thing("Pipeline", "ingest", "Databricks")
	w.things("Table", "sales")
	w.link("job-weekly", "RUNS", "pipeline-ingest")
	w.link("pipeline-ingest", "PRODUCES", "table-sales")
	assert.Equal(t, []string{"pipeline-ingest", "table-sales"}, ids(w.ask(Stops, "weekly"), ListStops))

	w.thing("Deployment", "api", "Kubernetes")
	w.thing("Job", "nightly", "Kubernetes")
	w.things("Image", "api-image")
	w.link("deployment-api", "RUNS", "image-api-image")
	w.link("job-nightly", "RUNS", "image-api-image")
	for _, name := range []string{"api", "nightly"} {
		a := w.ask(Stops, name)
		assert.Equal(t, SaysStopsNothing, a.Says.Code, name)
		assert.Equal(t, []string{NotOnlyRead, NotRecorded}, slices.Compact(gapsOf(a)), name)
	}
}

func TestEveryRelationHasAMeaning(t *testing.T) {
	for name, r := range relations {
		assert.NotEqual(t, unknown, r.means, name)
		assert.Regexp(t, plainName, name)
	}
	assert.Equal(t, unknown, meaningOf("SPROUTS", node{}, node{}))
	assert.True(t, slices.IsSorted(knownRelations()))
}
