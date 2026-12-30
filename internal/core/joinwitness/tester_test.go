package joinwitness

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/joinfinder"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/sqlwitness"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// These cases are by a tester who did not write the package. All data goes in through the services a pipeline goes through, in the shape the plugins send it.

type noRecorder struct{}

func (noRecorder) RecordSearchQuery(context.Context, string, string)               {}
func (noRecorder) RecordAssetView(context.Context, string, string, string, string) {}
func (noRecorder) RecordDBQuery(context.Context, string, time.Duration, bool)      {}
func (noRecorder) WrapDBQuery(_ context.Context, _ string, fn func() error) error  { return fn() }
func (noRecorder) RecordCustomMetrics(context.Context, []metrics.Metric) error     { return nil }

type world struct {
	t      *testing.T
	db     *pgxpool.Pool
	runs   runs.Service
	assets asset.Service
	// asked are the tables JoinsSeen is given, and names what a line of the answer calls each.
	asked []sqlwitness.Table
	names map[string]string
}

func newWorld(t *testing.T) *world {
	db := pgtest.TempDB(t)
	assets := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	edges := lineage.NewService(lineage.NewPostgresRepository(db), assets)
	return &world{t: t, db: db, assets: assets, runs: runs.NewService(runs.NewPostgresRepository(db), assets, edges, nil, nil, noRecorder{}), names: map[string]string{}}
}

type thing = runs.CreateAssetInput
type edge = runs.LineageInput

// named is an asset's MRN, whose path is written with dots. A zone goes behind an @.
func named(kind, provider, path string) string {
	path, zone, _ := strings.Cut(path, "@")
	return mrn.Asset(kind, provider, strings.Split(path, ".")...).WithZone(zone).String()
}

func item(kind, provider, path, sql string) thing {
	m := named(kind, provider, path)
	parts := strings.Split(strings.Split(path, "@")[0], ".")
	a := thing{Name: parts[len(parts)-1], MRN: &m, Type: kind, Providers: []string{provider}, Metadata: map[string]any{}}
	if len(parts) > 1 {
		a.Metadata["schema"] = parts[len(parts)-2]
	}
	if sql != "" {
		language := "sql"
		a.Query, a.QueryLanguage = &sql, &language
	}
	return a
}

func (w *world) ingest(pipeline, source, owner string, assets []thing, edges ...edge) {
	w.t.Helper()
	ctx := context.Background()
	run, err := w.runs.StartRunAs(ctx, pipeline, source, "tester", owner, plugin.RawPluginConfig{})
	require.NoError(w.t, err)
	got, err := w.runs.ProcessEntities(ctx, run.RunID, assets, edges, nil, nil, nil, pipeline, source)
	require.NoError(w.t, err)
	for _, a := range got.Assets {
		require.Empty(w.t, a.Error)
	}
	require.NoError(w.t, w.runs.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""))
}

func (w *world) id(m string) string {
	w.t.Helper()
	a, err := w.assets.GetByMRN(context.Background(), m)
	require.NoError(w.t, err)
	return a.ID
}

// source catalogues the tables of one source and has JoinsSeen asked about them.
func (w *world) source(provider string, paths ...string) {
	w.t.Helper()
	var assets []thing
	for _, p := range paths {
		assets = append(assets, item("Table", provider, p, ""))
	}
	w.ingest("tables-"+provider, strings.ToLower(provider), "schedule:1", assets)
	for _, p := range paths {
		id := w.id(named("Table", provider, p))
		path := strings.Split(strings.Split(p, "@")[0], ".")
		w.names[id] = p
		w.asked = append(w.asked, sqlwitness.Table{ID: id, Path: path, Columns: []sqlwitness.Column{{Name: "id"}, {Name: "customer_id"}, {Name: "order_id"}, {Name: "region"}}})
	}
}

func from(target, kind string, sources ...string) []edge {
	var out []edge
	for _, s := range sources {
		out = append(out, edge{Source: s, Target: target, Type: kind})
	}
	return out
}

func (w *world) ask() []joinfinder.Seen {
	w.t.Helper()
	seen, err := New(w.db).JoinsSeen(context.Background(), w.asked)
	require.NoError(w.t, err)
	return seen
}

func (w *world) seen() []string {
	w.t.Helper()
	out := []string{}
	for _, j := range w.ask() {
		// Which side comes first says nothing, so they are written by their names
		sides := []string{w.names[j.A.Table] + "(" + strings.Join(j.A.Columns, ",") + ")", w.names[j.B.Table] + "(" + strings.Join(j.B.Columns, ",") + ")"}
		slices.Sort(sides)
		out = append(out, strings.Join(sides, " = ")+": "+j.Where)
	}
	return out
}

const (
	pgOrders    = "shop.sales.orders"
	pgCustomers = "shop.sales.customers"
	pgRefunds   = "shop.sales.refunds"
	theJoin     = "shop.sales.customers(id) = shop.sales.orders(customer_id): "
	bareSQL     = `SELECT * FROM orders o JOIN customers c ON o.customer_id = c.id`
	schemaSQL   = `SELECT * FROM sales.orders o JOIN sales.customers c ON o.customer_id = c.id`
	compiledSQL = `with o as (select * from "shop"."sales"."orders"), c as (select * from "shop"."sales"."customers") select o.id, c.region from o left join c on o.customer_id = c.id`
	rawDbt      = `with o as (select * from {{ source('sales', 'orders') }}), c as (select * from {{ source('sales', 'customers') }}) select o.id, c.region from o left join c on o.customer_id = c.id`
)

func pg(path string) string { return named("Table", "PostgreSQL", path) }

// dbt is a run of the dbt plugin: its sources, one model, the table it makes and the lineage between them.
func (w *world) dbt(sql string, sources ...string) {
	w.t.Helper()
	assets := []thing{item("Model", "DBT", "shop.marts.enriched", sql), item("Table", "PostgreSQL", "shop.marts.enriched", "")}
	model := *assets[0].MRN
	// run_results.json gives each model how long it took, so its metadata is another every time
	assets[0].Metadata["last_run_execution_time"] = time.Now().UnixNano()
	edges := []edge{{Source: model, Target: *assets[1].MRN, Type: "CREATES"}}
	for _, s := range sources {
		assets = append(assets, item("Table", "PostgreSQL", s, ""))
		edges = append(edges, from(model, "DEPENDS_ON", pg(s))...)
	}
	w.ingest("dbt", "dbt", "schedule:2", assets, edges...)
}

func shopWorld(t *testing.T) *world {
	w := newWorld(t)
	w.source("PostgreSQL", pgOrders, pgCustomers, pgRefunds)
	return w
}

// 2. What a pipeline really writes.

func TestTesterDbtThroughTheRealServices(t *testing.T) {
	w := shopWorld(t)
	w.dbt(rawDbt, pgOrders, pgCustomers)
	assert.Empty(t, w.seen(), "a raw model says nothing")
	w.dbt(compiledSQL, pgOrders, pgCustomers)
	first := w.ask()
	require.Equal(t, []string{theJoin + "the dbt model enriched"}, w.seen())
	assert.Equal(t, w.id(named("Model", "DBT", "shop.marts.enriched")), first[0].Asset)
	assert.WithinDuration(t, time.Now(), first[0].At, time.Minute)

	w.dbt(compiledSQL, pgOrders, pgCustomers)
	again := w.ask()
	require.Len(t, again, 1, "an unchanged run is still a run")
	assert.True(t, again[0].At.After(first[0].At))

	w.dbt(rawDbt, pgOrders, pgCustomers)
	assert.Empty(t, w.seen(), "and back to raw, after dbt parse")
}

func TestTesterPluginsThroughTheRealServices(t *testing.T) {
	for _, tt := range []struct {
		name, provider, source, kind, path, sql, edge, want string
	}{
		{"Timescale's view", "PostgreSQL", "timescale", "View", "shop.sales.v", schemaSQL + ";", "VIEW_OF", "the view sales.v"},
		{"Superset's dataset", "Superset", "superset", "Data Model Object", "main.joined", schemaSQL, "FEEDS", "the Superset query joined"},
		{"Metabase's question", "Metabase", "metabase", "Chart", "Finance.Revenue", schemaSQL + " [[WHERE c.region = {{region}}]]", "FEEDS", "the Metabase chart Revenue"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := shopWorld(t)
			a := item(tt.kind, tt.provider, tt.path, tt.sql)
			w.ingest("tool", tt.source, "user:alice", []thing{a}, from(*a.MRN, tt.edge, pg(pgOrders), pg(pgCustomers))...)
			assert.Equal(t, []string{theJoin + tt.want}, w.seen())
		})
	}
}

func TestTesterSQLServerView(t *testing.T) {
	w := newWorld(t)
	w.source("SQL Server", "Shop.dbo.Orders", "Shop.dbo.Customers")
	v := item("View", "SQL Server", "Shop.dbo.vOrders", "CREATE VIEW [dbo].[vOrders] WITH SCHEMABINDING AS\nSELECT o.[id] FROM [dbo].[Orders] o INNER JOIN dbo.Customers c ON c.id = o.customer_id")
	w.ingest("mssql", "mssql", "schedule:3", []thing{v}, from(*v.MRN, "VIEW_OF", named("Table", "SQL Server", "Shop.dbo.Orders"), named("Table", "SQL Server", "Shop.dbo.Customers"))...)
	assert.Equal(t, []string{"Shop.dbo.Customers(id) = Shop.dbo.Orders(customer_id): the view dbo.vOrders"}, w.seen())
}

// Who wrote it, each through the service that writes it.
func TestTesterWriters(t *testing.T) {
	ctx := context.Background()
	sql, language, other := schemaSQL, "SQL", "SELECT 1 FROM sales.orders"
	view := func(sql string) (thing, []edge) {
		v := item("View", "PostgreSQL", "shop.sales.v", sql)
		return v, from(*v.MRN, "VIEW_OF", pg(pgOrders), pg(pgCustomers))
	}
	for _, tt := range []struct {
		name          string
		pipeline      string
		writer, role  string
		contributed   *string
		gone          bool
		wantSomething bool
	}{
		{"a person's edit over the pipeline's text", other, "api:user:1", asset.RoleManual, &sql, false, false},
		{"a person's edit of a text that had the join", sql, "api:user:1", asset.RoleManual, &other, false, false},
		{"a person sent the pipeline's own text", sql, "api:user:1", asset.RoleManual, &sql, false, true},
		{"a person wrote where the pipeline has no text", "", "ui", asset.RoleManual, &sql, false, false},
		{"OpenLineage's native role", "", "openlineage", asset.RoleNative, &sql, false, false},
		{"a community plugin's run", "", "run:tool/alice:lightboard#schedule:9", asset.RoleCommunity, &sql, false, true},
		{"the pipeline withdrew and a person's words keep the asset", sql, "api:user:1", asset.RoleManual, nil, true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := shopWorld(t)
			v, edges := view(tt.pipeline)
			w.ingest("views", "postgresql", "schedule:4", []thing{v}, edges...)
			_, err := w.assets.Contribute(ctx, w.id(*v.MRN), tt.writer, tt.role, asset.ContributionFields{Query: tt.contributed, QueryLanguage: &language}, true)
			require.NoError(t, err)
			if tt.gone {
				_, err := w.assets.Withdraw(ctx, w.id(*v.MRN), "run:views/postgresql#schedule:4")
				require.NoError(t, err)
			}
			if tt.wantSomething {
				assert.Len(t, w.seen(), 1)
			} else {
				assert.Empty(t, w.seen())
			}
		})
	}
}

// 1. Is it about these tables?

// A run sends an edge to MySQL's tables, which nobody catalogued, and Marmot leaves it out, so the text looks as if it read Postgres alone. Only the tables it is tied to may be meant.
func TestTesterTwoConnectionsOneOfThemNotCatalogued(t *testing.T) {
	w := shopWorld(t)
	ds := item("Data Model Object", "Tableau", "Finance.Sales", "SELECT id, region FROM sales.orders;\n\n"+bareSQL)
	w.ingest("tableau", "tableau", "schedule:5", []thing{ds}, from(*ds.MRN, "FEEDS", pg(pgOrders), named("Table", "MySQL", "crm.orders"), named("Table", "MySQL", "crm.customers"))...)
	assert.Empty(t, w.seen(), "the join is in MySQL's crm")
}

// Both Postgres tables are read, each by itself, and the join is said of MySQL's, which are catalogued as well.
func TestTesterTwoConnectionsBothCatalogued(t *testing.T) {
	w := shopWorld(t)
	w.ingest("crm", "mysql", "schedule:6", []thing{item("Table", "MySQL", "crm.orders", ""), item("Table", "MySQL", "crm.customers", "")})
	ds := item("Data Model Object", "Tableau", "Finance.Sales", "SELECT id FROM sales.customers;\n\nSELECT id FROM sales.orders;\n\n"+bareSQL)
	w.ingest("tableau", "tableau", "schedule:5", []thing{ds}, from(*ds.MRN, "FEEDS", pg(pgOrders), pg(pgCustomers), named("Table", "MySQL", "crm.orders"), named("Table", "MySQL", "crm.customers"))...)
	assert.Empty(t, w.seen(), "the join is in MySQL's crm")
}

// The view's own database has a Customers that a filter keeps out of the catalogue, and the plugin sends no edge for it. The other database's Customers, which the view never reads, must not stand in for it.
func TestTesterAFilteredTableOfTheSameName(t *testing.T) {
	w := newWorld(t)
	w.source("SQL Server", "Shop.dbo.Orders", "Shop.dbo.Customers")
	v := item("View", "SQL Server", "Reporting.dbo.vOrders", "CREATE VIEW dbo.vOrders AS SELECT o.id FROM Shop.dbo.Orders o JOIN dbo.Customers c ON c.id = o.customer_id")
	w.ingest("mssql", "mssql", "schedule:3", []thing{v}, from(*v.MRN, "VIEW_OF", named("Table", "SQL Server", "Shop.dbo.Orders"))...)
	assert.Empty(t, w.seen())
}

// As above with Reporting's Customers catalogued but not asked about, for instance since it is marked as sensitive. Then the lineage saves it.
func TestTesterATableOfTheSameNameThatIsNotAskedAbout(t *testing.T) {
	w := newWorld(t)
	w.source("SQL Server", "Shop.dbo.Orders", "Shop.dbo.Customers")
	own := item("Table", "SQL Server", "Reporting.dbo.Customers", "")
	v := item("View", "SQL Server", "Reporting.dbo.vOrders", "CREATE VIEW dbo.vOrders AS SELECT o.id FROM Shop.dbo.Orders o JOIN dbo.Customers c ON c.id = o.customer_id")
	w.ingest("mssql", "mssql", "schedule:3", []thing{v, own}, from(*v.MRN, "VIEW_OF", named("Table", "SQL Server", "Shop.dbo.Orders"), *own.MRN)...)
	assert.Empty(t, w.seen())
}

// The view joins its own database's orders, itself a view and so not asked about, and raw's orders is only read beside it.
func TestTesterAViewOfTheSameNameBesideTheTable(t *testing.T) {
	w := newWorld(t)
	w.source("Snowflake", "RAW.SALES.ORDERS", "RAW.SALES.CUSTOMERS")
	own := item("View", "Snowflake", "ANALYTICS.SALES.ORDERS", "")
	v := item("View", "Snowflake", "ANALYTICS.SALES.CHECKED", `create view checked as select o.id from sales.orders o join raw.sales.customers c on o.customer_id = c.id where o.id not in (select r.id from raw.sales.orders r where r.region is null)`)
	w.ingest("snowflake", "snowflake", "schedule:3", []thing{v, own}, from(*v.MRN, "DEPENDS_ON", *own.MRN, named("Table", "Snowflake", "RAW.SALES.ORDERS"), named("Table", "Snowflake", "RAW.SALES.CUSTOMERS"))...)
	assert.Empty(t, w.seen())
}

// The same database on two servers, one zone each: staging's view says nothing of production.
func TestTesterAnotherZone(t *testing.T) {
	w := newWorld(t)
	w.source("PostgreSQL", pgOrders+"@prod", pgCustomers+"@prod")
	staging := []thing{item("Table", "PostgreSQL", pgOrders+"@staging", ""), item("Table", "PostgreSQL", pgCustomers+"@staging", ""), item("View", "PostgreSQL", "shop.sales.v@staging", schemaSQL)}
	w.ingest("staging", "postgresql", "schedule:8", staging, from(*staging[2].MRN, "VIEW_OF", *staging[0].MRN, *staging[1].MRN)...)
	assert.Empty(t, w.seen())
}

// With discover_sources off a model is tied to nothing but what it makes. Its names are whole, so another database's are not taken for these.
func TestTesterDbtWithoutSources(t *testing.T) {
	for want, sql := range map[int]string{1: compiledSQL, 0: strings.ReplaceAll(compiledSQL, `"shop"`, `"lake"`)} {
		w := shopWorld(t)
		w.asked = append(w.asked, sqlwitness.Table{ID: "later", Path: []string{"shop", "marts", "enriched"}})
		w.dbt(sql)
		w.asked[len(w.asked)-1].ID = w.id(pg("shop.marts.enriched"))
		assert.Len(t, w.seen(), want, sql)
	}
}

// 3. Templates and Python.

func TestTesterTemplatesAndPython(t *testing.T) {
	branches := "SELECT * FROM sales.orders o JOIN sales.customers c ON {% if by_region %} o.region = c.region {% else %} o.customer_id = c.id {% endif %}"
	for _, tt := range []struct{ name, provider, kind, sql string }{
		{"Superset's virtual dataset with branches", "Superset", "Data Model Object", branches},
		{"a dbt model with branches", "DBT", "Model", branches},
		{"dbt with nothing but a trailing macro", "DBT", "Model", schemaSQL + "\n{{ limit_in_dev() }}"},
		{"Python with types", "DBT", "Model", "import pandas\n\ndef model(dbt: Any, session: Session) -> DataFrame:\n    return session.sql('''\n;" + schemaSQL + ";\n''')"},
		{"Python over several lines", "DBT", "Model", "def model(\n    dbt,\n    session,\n):\n    q = '''\n;" + schemaSQL + ";\n'''\n    return session.sql(q)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w := shopWorld(t)
			a := item(tt.kind, tt.provider, "shop.main.x", tt.sql)
			w.ingest("tool", strings.ToLower(tt.provider), "schedule:5", []thing{a}, from(*a.MRN, "FEEDS", pg(pgOrders), pg(pgCustomers))...)
			assert.Empty(t, w.seen())
		})
	}
}

// 4. Where, Asset and At.

// A text with several statements is one place, so that it does not push out one somebody may view.
func TestTesterOnePlaceDoesNotTakeAllThree(t *testing.T) {
	w := shopWorld(t)
	add := func(name, sql string) string {
		a := item("Data Model Object", "Tableau", "Finance."+name, sql)
		w.ingest("tableau-"+name, "tableau", "schedule:5", []thing{a}, from(*a.MRN, "FEEDS", pg(pgOrders), pg(pgCustomers))...)
		return w.id(*a.MRN)
	}
	older := add("Older", schemaSQL)
	var many []string
	for _, c := range []string{"o.id", "o.region", "c.region", "o.order_id"} {
		many = append(many, strings.Replace(schemaSQL, "*", c, 1))
	}
	newer := add("Newer", strings.Join(many, ";\n\n"))
	var places []string
	for _, j := range w.ask() {
		places = append(places, j.Asset)
	}
	assert.Equal(t, []string{newer, older}, places)
}

// Each join is told with the asset, name and time of its own text.
func TestTesterEachJoinHasItsOwnPlace(t *testing.T) {
	w := shopWorld(t)
	texts := map[string]string{
		"a": schemaSQL,
		"b": `SELECT * FROM sales.refunds r JOIN sales.orders o ON r.order_id = o.id`,
		"c": `SELECT * FROM sales.refunds r JOIN sales.customers c ON r.customer_id = c.id`,
	}
	for name, sql := range texts {
		v := item("Materialized View", "PostgreSQL", "shop.mart_"+name+"."+name, sql)
		w.ingest("p-"+name, "timescale", "schedule:5", []thing{v}, from(*v.MRN, "VIEW_OF", pg(pgOrders), pg(pgCustomers), pg(pgRefunds))...)
	}
	assert.ElementsMatch(t, []string{
		theJoin + "the materialized view mart_a.a",
		"shop.sales.orders(id) = shop.sales.refunds(order_id): the materialized view mart_b.b",
		"shop.sales.customers(id) = shop.sales.refunds(customer_id): the materialized view mart_c.c",
	}, w.seen())
	for _, j := range w.ask() {
		var name string
		var at time.Time
		require.NoError(t, w.db.QueryRow(context.Background(), `SELECT name, (SELECT max(last_seen_at) FROM asset_contributions WHERE asset_id = id) FROM assets WHERE id = $1`, j.Asset).Scan(&name, &at))
		assert.True(t, strings.HasSuffix(j.Where, "."+name))
		assert.True(t, at.Equal(j.At))
	}
}

// 5. Errors and steadiness.

func TestTesterAnErrorIsNeverAnEmptyList(t *testing.T) {
	ctx := context.Background()
	for _, broken := range []string{`ALTER TABLE asset_contributions RENAME TO gone`, `ALTER TABLE assets RENAME COLUMN providers TO gone`, `ALTER TABLE lineage_edges RENAME TO gone`} {
		w := shopWorld(t)
		_, err := w.db.Exec(ctx, broken)
		require.NoError(t, err)
		_, err = New(w.db).JoinsSeen(ctx, w.asked)
		assert.Error(t, err, broken)
	}
}

// The connection ends while the texts are being read.
func TestTesterAnErrorHalfWay(t *testing.T) {
	w := shopWorld(t)
	var assets []thing
	var edges []edge
	for i := range 400 {
		v := item("View", "PostgreSQL", fmt.Sprintf("shop.sales.v%d", i), fmt.Sprintf("SELECT o.id AS c%d, '%s' FROM sales.orders o JOIN sales.customers c ON o.customer_id = c.id", i, strings.Repeat("x", 100_000)))
		assets, edges = append(assets, v), append(edges, from(*v.MRN, "VIEW_OF", pg(pgOrders), pg(pgCustomers))...)
	}
	w.ingest("views", "timescale", "schedule:5", assets, edges...)
	start := time.Now()
	require.NotEmpty(t, w.seen())
	whole := time.Since(start)
	for _, part := range []float64{0.2, 0.5, 0.8} {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(part*float64(whole)))
		seen, err := New(w.db).JoinsSeen(ctx, w.asked)
		cancel()
		assert.True(t, err != nil || len(seen) == maxPlaces, "%v of the way: %d and no error", part, len(seen))
	}
}

func TestTesterTheSameAnswerTwice(t *testing.T) {
	w := shopWorld(t)
	var assets []thing
	var edges []edge
	for i := range 60 {
		v := item("View", "PostgreSQL", fmt.Sprintf("shop.sales.v%d", i), []string{schemaSQL, strings.Replace(schemaSQL, "*", "o.id", 1), schemaSQL + " AND o.region = c.region", `SELECT 1 FROM sales.refunds r JOIN sales.orders o ON r.order_id = o.id`}[i%4])
		assets, edges = append(assets, v), append(edges, from(*v.MRN, "VIEW_OF", pg(pgOrders), pg(pgCustomers), pg(pgRefunds))...)
	}
	w.ingest("views", "timescale", "schedule:5", assets, edges...)
	// All of one time, where the order is easiest to lose
	_, err := w.db.Exec(context.Background(), `UPDATE asset_contributions SET last_seen_at = '2026-12-01'`)
	require.NoError(t, err)
	want := w.ask()
	require.NotEmpty(t, want)
	for range 10 {
		slices.Reverse(w.asked)
		_, err := w.db.Exec(context.Background(), `UPDATE assets SET updated_at = now() WHERE random() < 0.5`)
		require.NoError(t, err)
		require.Equal(t, want, w.ask())
	}
}

// An empty list means nothing is there any more, so raw models must not use up the texts that are read.
func TestTesterMoreTextsThanAreRead(t *testing.T) {
	w := shopWorld(t)
	v := item("View", "PostgreSQL", "shop.sales.v", schemaSQL)
	w.ingest("views", "timescale", "schedule:5", []thing{v}, from(*v.MRN, "VIEW_OF", pg(pgOrders), pg(pgCustomers))...)
	require.Len(t, w.seen(), 1)
	w.fill(maxTexts, "Model", "DBT", "0", "2020-01-01", "SELECT id FROM {{ ref('orders') }}", []string{pg(pgOrders)})
	assert.Len(t, w.seen(), 1)
}

// fill puts n assets with SQL in the catalogue by hand, as the services would take long, all of which read the tables. Their IDs start with prefix.
func (w *world) fill(n int, kind, provider, prefix, at, sql string, reads []string) {
	w.t.Helper()
	ctx := context.Background()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO assets (id, name, mrn, type, providers, metadata, query, query_language, created_by)
			SELECT $5 || lpad(i::text, 9, '0'), 'f' || i, 'mrn://asset/fill/' || $5 || '/' || i, $2, ARRAY[$3::text], '{"schema": "fill"}', replace($4, '#', i::text), 'sql', (SELECT id FROM users WHERE username = 'admin')
			FROM generate_series(1, $1::int) i`, []any{n, kind, provider, sql, prefix}},
		{`INSERT INTO asset_contributions (asset_id, writer, role, fields, last_seen_at)
			SELECT id, 'run:fill/x#schedule:1', 'native', jsonb_build_object('query', query), $2::timestamptz FROM assets WHERE mrn LIKE 'mrn://asset/fill/' || $1 || '/%'`, []any{prefix, at}},
		{`WITH e AS (INSERT INTO lineage_events (event_time, event_type, event_data) VALUES (now(), 'DIRECT', '{}') RETURNING event_id)
			INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type) SELECT r, a.mrn, e.event_id, 'DEPENDS_ON' FROM assets a, unnest($2::text[]) r, e WHERE a.mrn LIKE 'mrn://asset/fill/' || $1 || '/%'`, []any{prefix, reads}},
		{`ANALYZE`, nil},
	} {
		_, err := w.db.Exec(ctx, q.sql, q.args...)
		require.NoError(w.t, err)
	}
}

// True joins that are easily lost.

// The two databases hold tables of the same names, as one for each customer or stage does, and the view is tied by lineage to one of them, which says which are meant.
func TestTesterLostTheSameNamesInTwoDatabases(t *testing.T) {
	w := newWorld(t)
	w.source("SQL Server", "Shop.dbo.Orders", "Shop.dbo.Customers", "Test.dbo.Orders", "Test.dbo.Customers")
	v := item("View", "SQL Server", "Shop.dbo.v", "CREATE VIEW dbo.v AS SELECT o.id FROM dbo.Orders o JOIN dbo.Customers c ON c.id = o.customer_id")
	w.ingest("mssql", "mssql", "schedule:3", []thing{v}, from(*v.MRN, "VIEW_OF", named("Table", "SQL Server", "Shop.dbo.Orders"), named("Table", "SQL Server", "Shop.dbo.Customers"))...)
	assert.Equal(t, []string{"Shop.dbo.Customers(id) = Shop.dbo.Orders(customer_id): the view dbo.v"}, w.seen())
}

// orders comes in through an ephemeral model, whose edge leads to a table that never is, and the model also reads a view. The compiled text has all names whole.
func TestTesterLostBehindAnEphemeralModel(t *testing.T) {
	w := shopWorld(t)
	w.dbt(`with __dbt__cte__stg_orders as (select * from "shop"."sales"."orders") select o.id from __dbt__cte__stg_orders o join "shop"."sales"."customers" c on o.customer_id = c.id cross join "shop"."marts"."settings"`, pgCustomers, "shop.marts.settings")
	assert.Equal(t, []string{theJoin + "the dbt model enriched"}, w.seen())
}

func TestTesterBackticks(t *testing.T) {
	w := newWorld(t)
	w.source("Databricks", "main.sales.orders", "main.sales.customers")
	m := item("Model", "DBT", "main.marts.x", "select o.id from `main`.`sales`.`orders` o join `main`.`sales`.`customers` c on o.customer_id = c.id")
	w.ingest("dbt", "dbt", "schedule:3", []thing{m}, from(*m.MRN, "DEPENDS_ON", named("Table", "Databricks", "main.sales.orders"), named("Table", "Databricks", "main.sales.customers"))...)
	assert.Equal(t, []string{"main.sales.customers(id) = main.sales.orders(customer_id): the dbt model x"}, w.seen())
}

// 6. Cost, at a small part of the size it was measured at: 5,000 tables, 5,000 texts of 20,000 characters and 100,000 assets beside them took 0.15 s in Postgres and 19 s with the reading, on a busy machine at low priority.
func TestTesterCost(t *testing.T) {
	const part = 100
	w := shopWorld(t)
	ctx := context.Background()
	_, err := w.db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by)
		SELECT 't' || i, 't' || i, 'mrn://asset/table/postgresql/shop.many.t' || i, 'Table', ARRAY['PostgreSQL'], '{}', (SELECT id FROM users WHERE username = 'admin') FROM generate_series(1, 5000) i`)
	require.NoError(t, err)
	for i := range 5000 {
		w.asked = append(w.asked, sqlwitness.Table{ID: fmt.Sprintf("t%d", i+1), Path: []string{"shop", "many", fmt.Sprintf("t%d", i+1)}, Columns: []sqlwitness.Column{{Name: "id"}, {Name: "customer_id"}}})
	}
	w.ingest("other", "mysql", "schedule:6", []thing{item("Table", "MySQL", "crm.elsewhere", "")})
	w.fill(100_000/part, "Chart", "Grafana", "z", "2026-01-01", "SELECT # FROM elsewhere", []string{named("Table", "MySQL", "crm.elsewhere")})
	long := "SELECT o.id AS c#, " + strings.Repeat("CASE WHEN c.region = 'north' THEN o.id ELSE c.id END, ", 370) + "1 FROM sales.orders o JOIN sales.customers c ON o.customer_id = c.id JOIN many.t# t ON t.customer_id = c.id"
	w.fill(maxTexts/part, "Model", "DBT", "m", "2026-01-01", long, []string{pg(pgOrders), pg(pgCustomers)})

	start := time.Now()
	seen := w.ask()
	t.Logf("%d texts of %d characters, %d joins, %s", maxTexts/part, len(long), len(seen), time.Since(start))
	assert.NotEmpty(t, seen)
	assert.Less(t, time.Since(start), 30*time.Second)
}
