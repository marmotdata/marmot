package dataquery

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// closedTo is a sight that hides some assets.
type closedTo map[string]bool

func (c closedTo) SeesEverything(context.Context, auth.Principal) (bool, error) {
	return len(c) == 0, nil
}

func (c closedTo) Sees(_ context.Context, _ auth.Principal, ids []string) (map[string]bool, error) {
	seen := map[string]bool{}
	for _, id := range ids {
		seen[id] = !c[id]
	}
	return seen, nil
}

// server runs statements on a real PostgreSQL, in the database the config names or else in postgres, as the plugin does.
type server struct {
	databases    map[string]*pgxpool.Pool
	planned, ran []string
}

func (s *server) in(config map[string]any) (string, *pgxpool.Pool) {
	name := configString(config, "query_database")
	if name == "" {
		name = "postgres"
	}
	return name, s.databases[name]
}

func (s *server) PlanQuery(ctx context.Context, _ string, config map[string]any, req pluginsdk.QueryRequest) (*pluginsdk.QueryPlan, error) {
	name, pool := s.in(config)
	s.planned = append(s.planned, name)
	var plan []byte
	if err := pool.QueryRow(ctx, "EXPLAIN (FORMAT JSON, VERBOSE) "+req.Statement, pgx.QueryExecModeExec).Scan(&plan); err != nil {
		return nil, err
	}
	var doc any
	if err := json.Unmarshal(plan, &doc); err != nil {
		return nil, err
	}
	out := &pluginsdk.QueryPlan{}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, child := range v {
				walk(child)
			}
		case map[string]any:
			if table := metaString(v, "Relation Name"); table != "" {
				out.ReferencedMRNs = append(out.ReferencedMRNs, mrn.Asset("Table", "PostgreSQL", name, metaString(v, "Schema"), table).String())
			}
			for _, child := range v {
				walk(child)
			}
		}
	}
	walk(doc)
	return out, nil
}

func (s *server) ExecuteQuery(ctx context.Context, _ string, config map[string]any, req pluginsdk.QueryRequest) (pluginsdk.QueryStream, error) {
	name, pool := s.in(config)
	s.ran = append(s.ran, name)
	rows, err := pool.Query(ctx, req.Statement, pgx.QueryExecModeExec)
	if err != nil {
		return nil, err
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) ([]any, error) { return r.Values() })
	return &rowsOnce{rows: got}, err
}

func (s *server) Status() []plugin.InstanceStatus { return nil }

type rowsOnce struct {
	rows [][]any
	sent bool
}

func (r *rowsOnce) Recv() (*pluginsdk.QueryResultChunk, error) {
	if r.sent {
		return nil, io.EOF
	}
	r.sent = true
	return &pluginsdk.QueryResultChunk{Columns: []pluginsdk.QueryColumn{{Name: "v"}}, Rows: r.rows}, nil
}

func (r *rowsOnce) Close() error { return nil }

// serverBench is a catalog with a source whose settings name no database, and its server. Each table holds the name of its database.
type serverBench struct {
	*testing.T
	catalog *pgxpool.Pool
	server  *server
	source  *Source
	repo    *PostgresRepository
	suffix  string
}

func newServerBench(t *testing.T, pluginID string) *serverBench {
	_ = plugin.GetRegistry().Register(pluginsdk.Meta{ID: pluginID, Name: pluginID, SupportsQuery: true}, nopSource{})
	b := &serverBench{T: t, catalog: pgtest.TempDB(t), server: &server{databases: map[string]*pgxpool.Pool{}}}
	b.repo = NewPostgresRepository(b.catalog)
	b.source = &Source{Name: "server", PluginID: pluginID, Config: map[string]any{"host": "db", "user": "reader"}, Writer: "run:server"}
	require.NoError(t, b.catalog.QueryRow(t.Context(), `INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable) VALUES ('server', $1, '{}', '', true, true) RETURNING id`, pluginID).Scan(&b.source.ID))
	b.suffix = "_" + strings.ToLower(rand.Text())
	for _, name := range []string{"postgres", "shop", "billing", "hr"} {
		made := pgx.Identifier{name + b.suffix}.Sanitize()
		_, err := b.catalog.Exec(t.Context(), "CREATE DATABASE "+made)
		require.NoError(t, err)
		config := b.catalog.Config()
		config.ConnConfig.Database, config.MaxConns = name+b.suffix, 2
		pool, err := pgxpool.NewWithConfig(t.Context(), config)
		require.NoError(t, err)
		t.Cleanup(func() {
			pool.Close()
			_, err := b.catalog.Exec(context.Background(), "DROP DATABASE "+made+" WITH (FORCE)")
			assert.NoError(t, err)
		})
		b.server.databases[b.real("{"+name+"}")] = pool
	}
	return b
}

// real gives the databases in a text the names they have on the server, where others may be tested on it too.
func (b *serverBench) real(text string) string {
	for _, name := range []string{"shop", "billing", "hr"} {
		text = strings.ReplaceAll(text, "{"+name+"}", name+b.suffix)
	}
	return strings.ReplaceAll(text, "{postgres}", "postgres")
}

// only makes a table that the catalog doesn't know of.
func (b *serverBench) only(database, schema, name string) {
	b.Helper()
	at := pgx.Identifier{schema, name}.Sanitize()
	_, err := b.server.databases[b.real("{"+database+"}")].Exec(b.Context(), fmt.Sprintf(`CREATE SCHEMA IF NOT EXISTS %s; CREATE TABLE %s AS SELECT '%s'::text AS v, 1 AS id`, pgx.Identifier{schema}.Sanitize(), at, database))
	require.NoError(b, err)
}

func (b *serverBench) table(database, schema, name string) {
	b.Helper()
	b.only(database, schema, name)
	database = b.real("{" + database + "}")
	id := database + "." + schema + "." + name
	_, err := b.catalog.Exec(b.Context(), `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES ($1, $2, $3, 'Table', '{PostgreSQL}', jsonb_build_object('database', $4::text, 'schema', $5::text, 'table_name', $2::text), 'test')`,
		id, name, mrn.Asset("Table", "PostgreSQL", database, schema, name).String(), database, schema)
	require.NoError(b, err)
	_, err = b.catalog.Exec(b.Context(), `INSERT INTO asset_schedules (asset_id, schedule_id) VALUES ($1, $2)`, id, b.source.ID)
	require.NoError(b, err)
	_, err = b.catalog.Exec(b.Context(), `INSERT INTO asset_contributions (asset_id, writer, role, fields) SELECT id, $2, 'native', jsonb_build_object('name', name, 'metadata', metadata) FROM assets WHERE id = $1`, id, b.source.Writer)
	require.NoError(b, err)
}

func (b *serverBench) ask(statement string, hidden ...string) (*QueryResult, error) {
	return b.service(hidden...).Query(b.Context(), fakePrincipal{admin: true}, QueryInput{Source: "server", Statement: b.real(statement)}, ClientMCP)
}

func (b *serverBench) service(hidden ...string) Service {
	b.server.planned, b.server.ran = nil, nil
	closed := closedTo{}
	for _, id := range hidden {
		closed[b.real(id)] = true
	}
	return NewService(b.repo, &fakeSources{sources: map[string]*Source{"server": b.source}}, &fakeAssets{}, b.server, nil, nil, Options{QueryTimeout: time.Minute, MaxRowsDefault: 10, MaxRowsCap: 10, Sight: closed})
}

func (b *serverBench) lastLogged() *Query {
	b.Helper()
	got, _, err := b.repo.ListQueries(b.Context(), QueryFilter{Limit: 1})
	require.NoError(b, err)
	require.NotEmpty(b, got)
	return got[0]
}

func TestAQueryRunsInTheDatabaseOfItsTables(t *testing.T) {
	b := newServerBench(t, "postgresql")
	b.table("shop", "public", "orders")
	b.table("billing", "public", "orders")
	b.table("shop", "public", "customers")
	b.table("billing", "ledger", "entries")
	b.table("billing", "public", "Odd Name")
	b.table("hr", "public", "salaries")
	b.table("shop", "crm", "leads")
	b.table("postgres", "public", "jobs")
	b.table("postgres", "public", "plans")
	b.table("shop", "public", "plans")
	b.only("postgres", "public", "new")
	b.only("billing", "public", "drafts")

	for _, c := range []struct{ statement, want string }{
		{"SELECT v FROM customers", "shop"},
		{"SELECT v FROM Customers c", "shop"},
		{`SELECT v FROM "Odd Name"`, "billing"},
		{"SELECT v FROM ledger.entries", "billing"},
		{"SELECT v FROM {billing}.public.orders", "billing"},
		{"SELECT v FROM {shop}.public.orders", "shop"},
		{"SELECT o.v FROM orders o JOIN customers USING (id)", "shop"},
		{"SELECT v FROM public.orders WHERE id IN (SELECT id FROM ledger.entries)", "billing"},
		{"WITH orders AS (SELECT * FROM salaries) SELECT v FROM orders", "hr"},
		{"SELECT s.v FROM salaries s, pg_catalog.pg_class LIMIT 1", "hr"},
		{"SELECT v FROM {billing}.public.drafts", "billing"},
		{"SELECT v FROM jobs", "postgres"},
		{"SELECT v FROM plans", "postgres"},
		{"SELECT v FROM {shop}.public.plans", "shop"},
		{"SELECT v FROM new", "postgres"},
		{"SELECT j.v FROM jobs j JOIN new USING (id)", "postgres"},
	} {
		res, err := b.ask(c.statement)
		if !assert.NoError(t, err, c.statement) {
			continue
		}
		assert.Equal(t, c.want, res.Rows[0][0], c.statement)
		assert.Equal(t, b.real("{"+c.want+"}"), res.Database, c.statement)
		logged := b.lastLogged()
		assert.Equal(t, res.QueryID, logged.ID)
		assert.Equal(t, b.real("{"+c.want+"}"), logged.DecisionDetail["database"], c.statement)
	}
	res, err := b.ask("SELECT v FROM plans")
	require.NoError(t, err)
	assert.Equal(t, b.real("plans is also in {shop}. To read one there, write its database too, as in {shop}.public.plans."), res.Elsewhere)
	res, err = b.ask("SELECT v FROM plans", "{shop}.public.plans")
	require.NoError(t, err)
	assert.Empty(t, res.Elsewhere)
	res, err = b.ask("SELECT 1")
	require.NoError(t, err)
	assert.Empty(t, res.Database)

	for _, c := range []struct{ statement, want string }{
		{"SELECT v FROM orders", "query failed: orders is in several databases: {billing} and {shop}. Write the database of the one you mean too, as in {billing}.public.orders."},
		{"SELECT 1 FROM customers JOIN salaries USING (id)", "query failed: a statement reads one database, and these tables are in different ones: customers is in {shop}; salaries is in {hr}. Query each database on its own."},
		{"SELECT 1 FROM {shop}.public.orders JOIN {billing}.public.orders USING (id)", "query failed: a statement reads one database, and these tables are in different ones: {billing}.public.orders is in {billing}; {shop}.public.orders is in {shop}. Query each database on its own."},
	} {
		_, err := b.ask(c.statement)
		require.ErrorIs(t, err, ErrQueryFailed, c.statement)
		assert.EqualError(t, err, b.real(c.want))
		logged := b.lastLogged()
		assert.Equal(t, b.real(c.statement), logged.Statement)
		assert.Equal(t, StatusDenied, logged.Status)
		assert.Equal(t, strings.TrimPrefix(b.real(c.want), "query failed: "), *logged.Error)
	}
	_, err = b.ask("SELECT nothing FROM customers")
	require.ErrorContains(t, err, `column "nothing" does not exist`, "what the table's own database says is told")
}

// What somebody may not view is told neither by the choice nor by a refusal.
func TestAHiddenTableChoosesNoDatabase(t *testing.T) {
	b := newServerBench(t, "postgresql")
	b.table("shop", "public", "orders")
	b.table("billing", "public", "orders")
	b.table("hr", "public", "salaries")
	b.table("shop", "public", "customers")

	res, err := b.ask("SELECT v FROM orders", "{billing}.public.orders")
	require.NoError(t, err)
	assert.Equal(t, "shop", res.Rows[0][0], "it is the only one they know of")
	assert.Empty(t, res.Elsewhere)

	for _, statement := range []string{"SELECT v FROM salaries", "SELECT v FROM {hr}.public.salaries", "SELECT 1 FROM customers JOIN salaries USING (id)", "SELECT 1 FROM customers JOIN {hr}.public.salaries USING (id)"} {
		_, err = b.ask(statement, "{hr}.public.salaries")
		hidden := fmt.Sprint(err)
		require.Error(t, err)
		assert.NotContains(t, b.server.planned, b.real("{hr}"), statement)
		// It reads as one that isn't there
		_, err = b.ask(strings.ReplaceAll(strings.ReplaceAll(statement, "salaries", "nosuchxx"), "{hr}.", "zz."), "{hr}.public.salaries")
		assert.Equal(t, strings.ReplaceAll(strings.ReplaceAll(fmt.Sprint(err), "nosuchxx", "salaries"), "zz.", b.real("{hr}.")), hidden)
	}

	// Nor is one in the usual database, for a statement that means others
	b.table("postgres", "public", "orders")
	_, err = b.ask("SELECT v FROM orders", "postgres.public.orders")
	require.ErrorContains(t, err, b.real("orders is in several databases: {billing} and {shop}."))
	assert.Empty(t, b.server.ran)
}

// What ran before still runs, also where the catalog doesn't know all.
func TestWhatRanInTheUsualDatabaseStillDoes(t *testing.T) {
	b := newServerBench(t, "postgresql")
	b.table("shop", "public", "orders")
	b.table("billing", "public", "orders")
	b.only("postgres", "public", "orders")
	b.table("shop", "public", "people")
	b.only("postgres", "public", "people")
	b.only("postgres", "public", "notes")
	b.table("postgres", "app", "visits")
	b.table("shop", "public", "visits")

	res, err := b.ask("SELECT v FROM orders")
	require.NoError(t, err)
	assert.Equal(t, "postgres", res.Rows[0][0])
	assert.Equal(t, "postgres", res.Database)
	res, err = b.ask("SELECT p.v FROM people p JOIN notes USING (id)")
	require.NoError(t, err)
	assert.Equal(t, "postgres", res.Rows[0][0])

	// Whether a name alone finds a table in another schema is up to the login
	res, err = b.ask("SELECT v FROM visits")
	require.NoError(t, err)
	assert.Equal(t, "shop", res.Rows[0][0])
	usual := b.server.databases["postgres"].Config().ConnConfig.Database
	_, err = b.server.databases["postgres"].Exec(t.Context(), "ALTER DATABASE "+pgx.Identifier{usual}.Sanitize()+" SET search_path = app, public")
	require.NoError(t, err)
	b.server.databases["postgres"].Reset()
	res, err = b.ask("SELECT v FROM visits")
	require.NoError(t, err)
	assert.Equal(t, "postgres", res.Rows[0][0])
}

// Settings that name a database mean that one, and a source served elsewhere has its own.
func TestSettingsThatNameADatabaseKeepToIt(t *testing.T) {
	b := newServerBench(t, "timescale")
	b.table("shop", "public", "orders")
	b.table("billing", "public", "invoices")
	b.source.Config["query_database"] = b.real("{shop}")
	for _, statement := range []string{"SELECT v FROM invoices", "SELECT v FROM {billing}.public.invoices"} {
		_, err := b.ask(statement)
		require.Error(t, err)
		assert.Equal(t, []string{b.real("{shop}")}, b.server.planned)
	}
	res, err := b.ask("SELECT v FROM orders")
	require.NoError(t, err)
	assert.Empty(t, res.Database)

	delete(b.source.Config, "query_database")
	res, err = b.ask("SELECT v FROM invoices")
	require.NoError(t, err)
	assert.Equal(t, "billing", res.Rows[0][0])
	assert.NotContains(t, b.source.Config, "query_database")

	b.source.Config["database"] = b.real("{shop}")
	b.server.databases["postgres"] = b.server.databases[b.real("{shop}")]
	_, err = b.ask("SELECT v FROM invoices")
	require.Error(t, err, "discovery was kept to one")

	svc, ok := NewService(b.repo, nil, nil, b.server, nil, nil, Options{}).(*service)
	require.True(t, ok)
	at, err := svc.placeOf(t.Context(), fakePrincipal{admin: true}, &Source{ID: b.source.ID, PluginID: "postgresql", Served: true, Config: map[string]any{"host": "db"}}, "SELECT v FROM invoices")
	require.NoError(t, err)
	assert.Equal(t, []string{""}, at.tries)
}

// CockroachDB reads another database by its name, so nothing is refused that it can plan.
func TestCockroachReadsAcrossDatabases(t *testing.T) {
	f := newFixture(t)
	_ = plugin.GetRegistry().Register(pluginsdk.Meta{ID: "cockroachdb", Name: "CockroachDB", SupportsQuery: true}, nopSource{})
	f.sources.sources["crdb"] = &Source{ID: "src-9", Name: "crdb", PluginID: "cockroachdb", Config: map[string]any{"host": "db"}}
	f.repo.databases = []string{"billing", "defaultdb", "shop"}
	f.repo.placed = []PlacedTable{{"1", "shop", "public", "orders"}, {"2", "billing", "public", "invoices"}, {"3", "defaultdb", "public", "jobs"}}
	f.runner.plans = func(string, string) (*pluginsdk.QueryPlan, error) {
		return &pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN}}, nil
	}
	svc, ok := f.svc.(*service)
	require.True(t, ok)
	svc.opts.Sight = closedTo{}
	for statement, want := range map[string]string{
		"SELECT * FROM billing.invoices":                                "billing",
		"SELECT * FROM shop.public.orders@primary":                      "shop",
		"SELECT * FROM shop.public.orders, billing.public.invoices":     "",
		"SELECT * FROM shop.public.orders JOIN jobs ON true":            "",
		"SELECT * FROM jobs":                                            "",
		"SELECT * FROM shop.public.orders JOIN shop.public.more ON 1=1": "shop",
	} {
		f.runner.planned = nil
		_, err := f.svc.Query(t.Context(), fakePrincipal{admin: true}, QueryInput{Source: "crdb", Statement: statement}, ClientAPI)
		require.NoError(t, err, statement)
		assert.Equal(t, []string{want}, f.runner.planned, statement)
	}
	f.runner.plans = func(string, string) (*pluginsdk.QueryPlan, error) { return nil, errors.New("no such table") }
	_, err := f.svc.Query(t.Context(), fakePrincipal{admin: true}, QueryInput{Source: "crdb", Statement: "SELECT 1 FROM orders, invoices"}, ClientAPI)
	require.EqualError(t, err, "query failed: these tables are in different databases: invoices is in billing; orders is in shop. Write the database of each too, as in billing.public.invoices.")
}
