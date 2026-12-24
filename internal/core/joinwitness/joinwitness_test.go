package joinwitness

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/sqlwitness"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestMain(m *testing.M) { os.Exit(pgtest.Main(m)) }

var day = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

type shop struct {
	t  *testing.T
	db *pgxpool.Pool
}

// place is an asset with SQL. What a test leaves out is that of a view a pipeline read.
type place struct {
	id, name, kind, provider, language, sql string
	reads                                   []string
	writer, role                            string
	// saw is what the writer sent, where that is not what the asset has
	saw string
	at  time.Time
}

func (s shop) exec(sql string, args ...any) {
	s.t.Helper()
	_, err := s.db.Exec(context.Background(), sql, args...)
	require.NoError(s.t, err)
}

func (s shop) asset(id, name, kind, provider string) {
	s.t.Helper()
	s.exec(`INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) SELECT $1::text, $2, 'mrn://asset/table/test/'||$1::text, $3, ARRAY[$4::text], '{"schema": "sales"}', id FROM users WHERE username = 'admin'`, id, name, kind, provider)
}

func (s shop) edge(from, to, kind string) {
	s.t.Helper()
	s.exec(`WITH e AS (INSERT INTO lineage_events (event_time, event_type, event_data) VALUES (now(), 'DIRECT', '{}') RETURNING event_id)
		INSERT INTO lineage_edges (source_mrn, target_mrn, event_id, type) SELECT 'mrn://asset/table/test/'||$1::text, 'mrn://asset/table/test/'||$2::text, event_id, $3 FROM e`, from, to, kind)
}

func (s shop) add(p place) {
	s.t.Helper()
	or := func(v *string, other string) {
		if *v == "" {
			*v = other
		}
	}
	or(&p.name, p.id)
	or(&p.kind, "View")
	or(&p.provider, "PostgreSQL")
	or(&p.language, "SQL")
	or(&p.writer, "run:shop/postgresql#schedule:1")
	or(&p.role, "native")
	or(&p.saw, p.sql)
	if p.at.IsZero() {
		p.at = day
	}
	if p.reads == nil {
		p.reads = []string{"orders", "customers"}
	}
	s.asset(p.id, p.name, p.kind, p.provider)
	s.exec(`UPDATE assets SET query = $2, query_language = $3 WHERE id = $1`, p.id, p.sql, p.language)
	s.exec(`INSERT INTO asset_contributions (asset_id, writer, role, fields, last_seen_at) VALUES ($1, $2, $3, jsonb_build_object('query', $4::text), $5)`, p.id, p.writer, p.role, p.saw, p.at)
	for _, table := range p.reads {
		s.edge(table, p.id, "DEPENDS_ON")
	}
}

var tables = []sqlwitness.Table{
	{ID: "orders", Path: []string{"shop", "sales", "orders"}, Columns: []sqlwitness.Column{{Name: "id"}, {Name: "Customer_ID"}, {Name: "region"}, {Name: "day"}}},
	{ID: "customers", Path: []string{"shop", "sales", "customers"}, Columns: []sqlwitness.Column{{Name: "id"}, {Name: "region"}, {Name: "since"}}},
	{ID: "refunds", Path: []string{"shop", "sales", "refunds"}, Columns: []sqlwitness.Column{{Name: "order_id"}}},
}

func newShop(t *testing.T) shop {
	s := shop{t, pgtest.TempDB(t)}
	for _, table := range tables {
		s.asset(table.ID, table.ID, "Table", "PostgreSQL")
	}
	return s
}

func (s shop) seen() []string {
	s.t.Helper()
	seen, err := New(s.db).JoinsSeen(context.Background(), tables)
	require.NoError(s.t, err)
	out := []string{}
	for _, j := range seen {
		line := fmt.Sprintf("%s(%s) = %s(%s): %s, %s, %s", j.A.Table, strings.Join(j.A.Columns, ","), j.B.Table, strings.Join(j.B.Columns, ","), j.Where, j.Asset, j.At.UTC().Format(time.DateOnly))
		if j.Converted {
			line += " converted"
		}
		assert.False(s.t, j.Directed)
		out = append(out, line)
	}
	return out
}

const joined = `SELECT * FROM sales.orders o JOIN sales.customers c ON o.customer_id = c.id`

func TestPlaces(t *testing.T) {
	for _, tt := range []struct {
		name string
		p    place
		want string
	}{
		{"view", place{sql: "CREATE VIEW sales.v AS " + joined}, "the view sales.x"},
		{"dbt model", place{kind: "Model", provider: "DBT", sql: joined}, "the dbt model x"},
		{"dashboard's query", place{kind: "Data Model Object", provider: "Superset", language: "sql", sql: joined}, "the Superset query x"},
		{"chart", place{kind: "Chart", provider: "Grafana", sql: joined}, "the Grafana chart x"},
		{"name on several lines", place{name: "a\n\u202eb\u200b  c", kind: "Chart", provider: "Grafana", sql: joined}, "the Grafana chart a b c"},
		{"filter in a dashboard", place{kind: "Chart", provider: "Redash", sql: joined + " WHERE c.region = '{{region}}'"}, "the Redash chart x"},

		{"raw dbt", place{kind: "Model", provider: "DBT", sql: "{{ config(x=1) }} " + joined}, ""},
		{"dbt in Python", place{kind: "Model", provider: "DBT", sql: "def model(dbt, session):\n    return session.sql(\"\"\"\n" + joined + "\n\"\"\")"}, ""},
		{"another language", place{language: "DAX", sql: joined}, ""},
		{"no language", place{language: " ", sql: joined}, ""},
		{"written through the API", place{sql: joined, writer: "api:user:1", role: "manual"}, ""},
		{"written in a chat", place{sql: joined, writer: "mcp:user:1", role: "manual"}, ""},
		{"writer from before writers were kept", place{sql: joined, writer: "legacy"}, ""},
		{"changed by hand since", place{sql: joined, saw: "SELECT 1"}, ""},
		{"no lineage", place{sql: joined, reads: []string{}}, ""},
		{"something else ties them too", place{sql: joined + " AND o.day >= c.since"}, ""},
		{"too long", place{sql: joined + strings.Repeat(" ", maxLength)}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newShop(t)
			tt.p.id = "x"
			s.add(tt.p)
			want := []string{}
			if tt.want != "" {
				want = append(want, "customers(id) = orders(Customer_ID): "+tt.want+", x, 2026-12-01")
			}
			assert.Equal(t, want, s.seen())
		})
	}
}

// A model whose sources are not catalogued is still tied to the table it makes.
func TestAModelIsTiedToWhatItCreates(t *testing.T) {
	s := newShop(t)
	s.add(place{id: "m", kind: "Model", provider: "DBT", reads: []string{}, sql: `SELECT * FROM shop.sales.orders o JOIN shop.sales.refunds r ON r.order_id = o.id`})
	assert.Empty(t, s.seen())
	s.edge("m", "customers", "CREATES")
	assert.Equal(t, []string{"orders(id) = refunds(order_id): the dbt model m, m, 2026-12-01"}, s.seen())
}

// Without a schema, orders and customers may be those of the other database the text reads.
func TestAnotherDatabaseWithTheSameNames(t *testing.T) {
	s := newShop(t)
	s.asset("crm.customers", "customers", "Table", "MySQL")
	const sql = `SELECT * FROM orders o JOIN customers c ON o.customer_id = c.id`
	s.add(place{id: "board", kind: "Chart", provider: "Tableau", sql: sql, reads: []string{"orders", "crm.customers"}})
	assert.Empty(t, s.seen())
	// Tied to both customers, either may be meant
	s.edge("customers", "board", "FEEDS")
	assert.Empty(t, s.seen())
}

func TestOneDefinitionCountsOnce(t *testing.T) {
	s := newShop(t)
	for i := range 20 {
		s.add(place{id: fmt.Sprintf("copy%02d", i), sql: joined + fmt.Sprintf(" WHERE c.region = 'r%d'", i), at: day.AddDate(0, 0, i%7)})
	}
	assert.Equal(t, []string{"customers(id) = orders(Customer_ID): the view sales.copy06, copy06, 2026-12-07"}, s.seen())
}

func TestTheNewestThree(t *testing.T) {
	s := newShop(t)
	for i, column := range []string{"o.id", "o.day", "o.region", "c.since", "c.region"} {
		s.add(place{id: fmt.Sprintf("v%d", i), sql: strings.Replace(joined, "*", column, 1), at: day.AddDate(0, 0, i)})
	}
	s.add(place{id: "two", sql: joined + ` AND o.region = c.region`, at: day.AddDate(0, 0, -9)})
	s.add(place{id: "cast", sql: strings.Replace(joined, "o.customer_id", "o.customer_id::text", 1)})
	assert.ElementsMatch(t, []string{
		"customers(id) = orders(Customer_ID): the view sales.v4, v4, 2026-12-05",
		"customers(id) = orders(Customer_ID): the view sales.v3, v3, 2026-12-04",
		"customers(id) = orders(Customer_ID): the view sales.v2, v2, 2026-12-03",
		"customers(id) = orders(Customer_ID): the view sales.cast, cast, 2026-12-01 converted",
		"customers(id,region) = orders(Customer_ID,region): the view sales.two, two, 2026-11-22",
	}, s.seen())
}

func TestNothingAndAnError(t *testing.T) {
	s := newShop(t)
	assert.Empty(t, s.seen())
	seen, err := New(s.db).JoinsSeen(context.Background(), nil)
	require.NoError(t, err)
	assert.Empty(t, seen)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = New(s.db).JoinsSeen(ctx, tables)
	require.Error(t, err)
}

// Each is given to PostgreSQL as a view, and both what was written and what PostgreSQL makes of it are in the catalogue as two assets that nothing ties.
func TestAStatementThatPostgreSQLGivesBackIsTheSame(t *testing.T) {
	for name, sql := range map[string]string{
		"brackets": `select o.id, c.region from sales.orders as o inner join sales.customers c on o.customer_id = c.id`,
		"casts":    `select o.id from sales.orders o join sales.customers c on o.customer_id = c.id where c.region = 'north' and o.region <> 'south'`,
		"a list":   `select o.id from sales.orders o join sales.customers c on o.customer_id = c.id where c.region in ('north', 'south') and c.since > '2020-01-01'`,
		"quotes":   `SELECT "o"."id" FROM "sales"."orders" "o" LEFT JOIN "sales"."customers" "c" ON "o"."customer_id" = "c"."id" WHERE cast("c"."region" as varchar(20)) = 'x'`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newShop(t)
			s.exec(`CREATE SCHEMA sales`)
			s.exec(`CREATE TABLE sales.orders (id integer, customer_id integer, region text, day date)`)
			s.exec(`CREATE TABLE sales.customers (id integer, region text, since date)`)
			s.exec(`CREATE VIEW sales.v AS ` + sql)
			var back string
			require.NoError(t, s.db.QueryRow(context.Background(), `SELECT pg_get_viewdef('sales.v'::regclass)`).Scan(&back))
			require.NotEqual(t, sql, back)
			s.add(place{id: "written", sql: sql})
			s.add(place{id: "back", sql: back})
			assert.Len(t, s.seen(), 1, back)
			s.add(place{id: "more", sql: strings.Replace(strings.Replace(sql, "select o.id", "select o.day, o.id", 1), `SELECT "o"."id"`, `SELECT "o"."day", "o"."id"`, 1)})
			assert.Len(t, s.seen(), 2, "another that adds a column")
		})
	}
}

func TestAModelThatOnlyReadsAnotherIsNoSecondPlace(t *testing.T) {
	s := newShop(t)
	s.add(place{id: "model", kind: "Model", provider: "DBT", sql: `select o.id, c.region from "shop"."sales"."orders" o join "shop"."sales"."customers" c on o.customer_id = c.id`})
	s.add(place{id: "view", sql: `SELECT o.id, c.region, 1 AS changed_since FROM sales.orders o JOIN sales.customers c ON o.customer_id = c.id`})
	s.edge("model", "view", "CREATES")
	s.add(place{id: "reads", kind: "Model", provider: "DBT", sql: `select id from "shop"."sales"."model"`})
	assert.Len(t, s.seen(), 1, "the view is the model's whatever its SQL has become")
	s.add(place{id: "second", kind: "Model", provider: "DBT", sql: `select o.id, o.day, c.region from "shop"."sales"."orders" o join "shop"."sales"."customers" c on o.customer_id = c.id`})
	assert.Len(t, s.seen(), 2, "one that writes the join itself")
}

func TestATextThatTakesTooLongIsLeftAloneUntilItChanges(t *testing.T) {
	s := newShop(t)
	s.add(place{id: "slow", sql: joined})
	read := func(each, all time.Duration) int {
		f := New(s.db)
		f.each, f.all = each, all
		seen, err := f.JoinsSeen(context.Background(), tables)
		require.NoError(t, err)
		return len(seen)
	}
	require.Equal(t, 1, read(time.Minute, time.Minute))
	assert.Zero(t, read(0, time.Minute))
	assert.Zero(t, read(time.Minute, time.Minute), "it is not tried again")
	s.exec(`UPDATE assets SET query = query || ' WHERE o.id > 5' WHERE id = 'slow'`)
	s.exec(`UPDATE asset_contributions SET fields = jsonb_set(fields, '{query}', to_jsonb((SELECT query FROM assets WHERE id = 'slow'))) WHERE asset_id = 'slow'`)
	assert.Equal(t, 1, read(time.Minute, time.Minute))
	assert.Zero(t, read(time.Minute, time.Nanosecond), "what there is no time for is left out")

	ctx, stop := context.WithCancel(context.Background())
	stop()
	_, err := New(s.db).JoinsSeen(ctx, tables)
	assert.Error(t, err)
}
