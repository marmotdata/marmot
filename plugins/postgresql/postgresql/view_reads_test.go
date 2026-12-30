package postgresql

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What a view is said to read, down to the column, must be what PostgreSQL recorded when the view was made, whatever is on the login's search path.
func TestViewsReadWhatPostgreSQLRecorded(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_PG_QUERY_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_PG_QUERY_DSN to read a real PostgreSQL")
	}
	for name, path := range map[string]string{"default path": `"$user", public`, "other path": `b, a, only_schema, "Odd Schema"`, "no path": `''`} {
		t.Run(name, func(t *testing.T) { viewsReadWhatPostgreSQLRecorded(t, dsn, path) })
	}
}

func viewsReadWhatPostgreSQLRecorded(t *testing.T, dsn, path string) {
	const database = "marmot_test_view_reads"
	ctx := context.Background()
	server, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	_, err = server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
	require.NoError(t, err)
	_, err = server.Exec(ctx, "CREATE DATABASE "+database)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
		_ = server.Close(ctx)
	})
	cc := server.Config().Copy()
	cc.Database = database
	conn, err := pgx.ConnectConfig(ctx, cc)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(ctx) })
	views, err := os.ReadFile("testdata/views.sql")
	require.NoError(t, err)
	_, err = conn.Exec(ctx, string(views))
	require.NoError(t, err)
	_, err = server.Exec(ctx, "ALTER DATABASE "+database+" SET search_path = "+path)
	require.NoError(t, err)

	s := connected(t, pluginsdk.RawConfig{"host": cc.Host, "port": int(cc.Port), "user": cc.User, "password": cc.Password, "ssl_mode": "disable"}, database)
	assets, err := s.discoverTablesAndViews(ctx, database)
	require.NoError(t, err)
	edges, err := s.discoverViewLineage(ctx, database, assets)
	require.NoError(t, err)

	// recorded is view, table and column, and once without the column.
	recorded := map[[3]string]bool{}
	rows, err := conn.Query(ctx, `SELECT vn.nspname, v.relname, v.relkind::text, rn.nspname, r.relname, r.relkind::text, coalesce(a.attname, '')
		FROM pg_rewrite w JOIN pg_depend d ON d.classid = 'pg_rewrite'::regclass AND d.objid = w.oid AND d.refclassid = 'pg_class'::regclass
		JOIN pg_class v ON v.oid = w.ev_class JOIN pg_namespace vn ON vn.oid = v.relnamespace
		JOIN pg_class r ON r.oid = d.refobjid JOIN pg_namespace rn ON rn.oid = r.relnamespace
		LEFT JOIN pg_attribute a ON a.attrelid = r.oid AND a.attnum = d.refobjsubid
		WHERE w.ev_type = '1' AND r.oid <> v.oid`)
	require.NoError(t, err)
	kinds := map[string]string{"v": "View", "m": "View", "r": "Table", "p": "Table", "f": "Foreign table"}
	var viewSchema, view, viewKind, schema, table, kind, column string
	_, err = pgx.ForEachRow(rows, []any{&viewSchema, &view, &viewKind, &schema, &table, &kind, &column}, func() error {
		viewMRN, tableMRN := assetMRN(s.config, kinds[viewKind], database, viewSchema, view), assetMRN(s.config, kinds[kind], database, schema, table)
		recorded[[3]string{viewMRN, tableMRN, column}], recorded[[3]string{viewMRN, tableMRN, ""}] = true, true
		return nil
	})
	require.NoError(t, err)

	wholeRow := []string{"v_whole", "v_json"}
	got := map[string][]string{}
	for _, e := range edges {
		assert.True(t, recorded[[3]string{e.Target, e.Source, ""}], "%s does not read %s", e.Target, e.Source)
		for _, c := range e.ColumnLineage {
			for _, from := range c.FromColumns {
				short := func(mrn string) string { return mrn[strings.Index(mrn, database)+len(database)+1:] }
				got[short(e.Target)+"."+c.ToColumn] = append(got[short(e.Target)+"."+c.ToColumn], short(e.Source)+"."+from)
				if !slices.ContainsFunc(wholeRow, func(v string) bool { return strings.HasSuffix(e.Target, "."+v) }) {
					assert.True(t, recorded[[3]string{e.Target, e.Source, from}], "%s does not read %s of %s", e.Target, from, e.Source)
				}
			}
		}
	}
	for view, want := range map[string][]string{
		"a.v_own.total":               {"a.orders.total"},
		"a.v_public.total":            {"public.orders.total"},
		"b.v_both.t":                  {"b.orders.total", "public.orders.total"},
		"b.v_both.mood":               {"public.orders.mood"},
		"a.v_own_catalog.relname":     nil,
		"a.v_like_catalog.id":         {"a.pg_class.id"},
		"a.v_rule.id":                 {"a.orders.id"},
		"public.v_customers.name":     {"public.customers.name"},
		"public.v_join.name":          {"a.customers.name"},
		"a.v_cte_of_other.region":     {"a.customers.region"},
		"a.v_cte_of_other.vip":        {"public.customers.vip"},
		"a.v_cte_nested.id":           {"public.orders.id"},
		"a.v_far_and_near.far_total":  nil,
		"a.v_far_and_near.a_only":     {"a.orders.a_only"},
		"only_schema.v_far_orders.id": nil,
		"only_schema.v_far_lonely.v":  nil,
		"b.vv2.total":                 {"a.vv1.total"},
		"b.v_row.twice":               {"b.holds_row.r"},
		"b.t_coalesce.m":              {"b.typed.mood"},
		"b.t_case.m":                  {"b.typed.id", "b.typed.mood", "b.typed.n"},
		"b.t_any.m":                   {"b.typed.mood"},
		"b.t_moods.m":                 {"b.typed.moods"},
		"b.t_odd.m":                   {"b.typed.odd"},
		"b.t_odd.n1":                  {"b.typed.n"},
		"b.t_domain.m":                {"b.typed.price"},
		"b.t_domain_array.m":          {"b.typed.n", "b.typed.words"},
		"b.t_span.m":                  {"b.typed.span"},
	} {
		assert.ElementsMatch(t, want, got[view], view)
	}
}

func TestCastTo(t *testing.T) {
	for sql, want := range map[string]string{
		`a = 'ok'::public.mood`:           `a = 'ok'::text`,
		`'{ok}'::public.mood[] || b`:      `'{ok}'::text[] || b`,
		`(a)::public.mood(3) + (b)`:       `(a)::text + (b)`,
		`a::public.moody, b::public.mood`: `a::public.moody, b::text`,
		`"::public.mood"`:                 `"::public.mood"`,
		`public.mood`:                     `public.mood`,
		`(a)::public.mood)`:               `(a)::text)`,
	} {
		assert.Equal(t, want, castTo(sql, "public.mood", "text"))
	}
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
