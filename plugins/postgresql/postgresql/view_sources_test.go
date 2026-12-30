package postgresql

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	sqllineage "github.com/marmotdata/plugin-sdk/lineage/sql"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sourceOf(schema, table string, columns ...string) sqllineage.ExtractSource {
	s := sqllineage.ExtractSource{MRN: schema + "." + table, Database: "db", Schema: schema, Table: table, Columns: map[string]string{}}
	for _, column := range columns {
		name, columnType, _ := strings.Cut(column, "|")
		s.Columns[name] = columnType
	}
	return s
}

// A view must be read the same from the sources picked for it as from every source there is.
func TestViewSourcesGiveTheSameLineage(t *testing.T) {
	all := []sqllineage.ExtractSource{
		sourceOf("public", "orders", "id|integer", "customer_id|integer", "total|numeric"),
		sourceOf("a", "orders", "id|integer", "customer_id|integer", "total|numeric", "a_only|text"),
		sourceOf("b", "orders", "id|integer", "customer_id|integer", "total|numeric", "b_only|text"),
		sourceOf("a", "customers", "id|integer", "name|text"),
		sourceOf("a", "Orders", "id|integer", "Mixed Case|text"),
		sourceOf("a", `with "quote"`, "id|integer", `c"q|text`),
		sourceOf(`q"s`, "inner_t", "id|integer"),
		sourceOf("Odd Schema", "Tab.le name", "id|integer", "v|text"),
		sourceOf("a", "Größe", "id|integer", "Maß|integer"),
		sourceOf("a", "text", "id|integer", "t|text"),
		sourceOf("sole", "lonely", "id|integer", "v|text"),
		sourceOf("a", "base_row", "x|integer", "amount|numeric"),
		sourceOf("b", "holds_row", "id|integer", "r|a.base_row", "n|integer"),
		sourceOf("b", "holds_holds", "id|integer", "h|b.holds_row", "amount|numeric"),
		sourceOf("a", "a_view", "id|integer", "total|numeric"),
	}
	for i := range 50 {
		all = append(all, sourceOf("other", fmt.Sprintf("table_%d", i), "id|integer", "total|numeric"))
	}
	for name, c := range map[string]struct {
		sql  string
		none bool
	}{
		"star":                          {sql: `SELECT * FROM a.orders`},
		"equal names":                   {sql: `SELECT x.id, y.total + z.total AS t, x.a_only, y.b_only FROM a.orders x JOIN b.orders y ON y.id = x.id JOIN public.orders z ON z.id = x.id`},
		"name on the search path":       {sql: `SELECT o.id, o.total FROM orders o`},
		"quoted, names differ in case":  {sql: `SELECT x.id, y."Mixed Case" AS "Out Name" FROM a.orders x, a."Orders" y`},
		"quotes in the names":           {sql: `SELECT id, "c""q" FROM a."with ""quote"""`},
		"quotes in the schema":          {sql: `SELECT id FROM "q""s".inner_t`},
		"dot and space in the names":    {sql: `SELECT id, v FROM "Odd Schema"."Tab.le name"`},
		"letters beyond ASCII":          {sql: `SELECT "Maß" FROM a."Größe"`},
		"table named as a type":         {sql: `SELECT id, t FROM a."text"`},
		"quote in a string":             {sql: `SELECT o.id, '"' AS q, x."Mixed Case" FROM a.orders o, a."Orders" x WHERE x."Mixed Case" <> 'one " mark'`},
		"CTE shadows a table":           {sql: `WITH customers AS (SELECT id, total AS name FROM a.orders) SELECT id, name FROM customers`},
		"CTE shadows what it reads":     {sql: `WITH orders AS (SELECT * FROM b.orders) SELECT o.id, o.b_only, c.name FROM orders o JOIN a.customers c ON c.id = o.customer_id`},
		"view on a view":                {sql: `SELECT v.id, v.total FROM a.a_view v`},
		"row of another table":          {sql: `SELECT h.id, (h.r).amount * 2 AS twice, h.n + 1 AS more FROM b.holds_row h`},
		"row in a row":                  {sql: `SELECT ((h.h).r).amount AS deep, h.amount * 3 AS a3 FROM b.holds_holds h`},
		"row of another, in a CTE":      {sql: `WITH c AS (SELECT sum(h.n) AS s, h.id FROM b.holds_row h GROUP BY h.id) SELECT s + 1 AS v, id FROM c`},
		"row in a row, in a subquery":   {sql: `SELECT v.s FROM (SELECT h.amount + 1 AS s FROM b.holds_holds h) v`},
		"row in a cast":                 {sql: `SELECT NULL::a.base_row AS nothing, id FROM b.orders`},
		"unknown table, name once":      {sql: `SELECT f.id, f.v FROM far.lonely f, no_such_function(1) x`},
		"unknown table, name repeated":  {sql: `SELECT f.id, f.total FROM far.orders f, no_such_function(1) x`, none: true},
		"unknown table beside a known":  {sql: `SELECT f.total, l.v FROM far.orders f JOIN sole.lonely l ON true`},
		"function the reader lacks":     {sql: `SELECT o.id, no_such_function(o.total) AS f FROM a.orders o`},
		"union and a subquery":          {sql: `SELECT id, id AS n FROM a.customers UNION SELECT id, (SELECT max(id) FROM b.orders) FROM public.orders`},
		"nothing of the database's own": {sql: `SELECT 1 AS one`, none: true},
	} {
		for _, viewSchema := range []string{"a", "b", "public", "Odd Schema"} {
			t.Run(name+" in "+viewSchema, func(t *testing.T) {
				read := func(sources []sqllineage.ExtractSource) (any, string) {
					var e sqllineage.Extractor
					edges, err := e.Extract(context.Background(), sqllineage.ExtractRequest{SQL: c.sql, Dialect: "postgres", DefaultDatabase: "db", DefaultSchema: viewSchema, Sources: sources})
					return edges, fmt.Sprint(err)
				}
				picked := newViewSources(all).of(c.sql, viewSchema)
				assert.Less(t, len(picked), 15, "tables the view does not name must stay out")
				want, wantErr := read(all)
				got, gotErr := read(picked)
				assert.Equal(t, want, got)
				assert.Equal(t, wantErr, gotErr)
				assert.Equal(t, c.none, len(got.(map[string][]pluginsdk.ColumnEdge)) == 0)
			})
		}
	}
}

// One view must cost the same in a small and in a large database, also when every schema has the same tables.
func TestViewSourcesDoNotGrowWithTheDatabase(t *testing.T) {
	picked := func(schemas, tables int) int {
		var all []sqllineage.ExtractSource
		for s := range schemas {
			for n := range tables {
				all = append(all, sourceOf(fmt.Sprintf("s%d", s), fmt.Sprintf("table_%d", n), "id|integer"))
			}
		}
		return len(newViewSources(all).of(`SELECT x.id FROM s1.table_1 x JOIN s1.table_2 y ON y.id = x.id`, "s1"))
	}
	assert.Equal(t, picked(3, 3), picked(500, 20))
}

// PostgreSQL takes at most 65,535 values with one statement, which a database of 32,768 tables and views would pass if each name went as a value.
func TestColumnsAreReadHoweverManyTables(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_PG_QUERY_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_PG_QUERY_DSN to read a real PostgreSQL")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	require.NoError(t, err)
	defer pool.Close()
	_, err = pool.Exec(ctx, `DROP SCHEMA IF EXISTS "Many ""tables" CASCADE; CREATE SCHEMA "Many ""tables"; CREATE TABLE "Many ""tables"."T 1"(id int PRIMARY KEY, name text)`)
	require.NoError(t, err)
	defer func() { _, _ = pool.Exec(ctx, `DROP SCHEMA "Many ""tables" CASCADE`) }()

	type asked = struct{ schema, table string }
	tables := []asked{{`Many "tables`, "T 1"}}
	for i := range 40_000 {
		tables = append(tables, asked{"no_such_schema", fmt.Sprintf("table_%d", i)})
	}
	columns, err := (&Source{pool: pool, config: &Config{}}).getBulkColumnInfo(ctx, tables)
	require.NoError(t, err)
	assert.Len(t, columns, 1)
	assert.Len(t, columns[`Many "tables.T 1`], 2)
}
