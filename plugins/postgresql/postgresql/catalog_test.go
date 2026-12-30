package postgresql

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// alikeFunctions are functions of a schema on the search path that fit the arguments of Marmot's statements more closely than PostgreSQL's own.
var alikeFunctions = []string{
	"col_description(oid, int2)", "obj_description(oid, name)", "unnest(int2[])", "unnest(oid[])", "unnest(text[])", "to_jsonb(pg_catalog.pg_collation)",
	"to_jsonb(pg_catalog.pg_constraint)", "strpos(text, name)", "concat_ws(text, text, text)", "format(text, text, text)", "format(text, text, text, text)",
	"format(text, name, name)", "format(text, text, text, text, text)", "array_to_string(name[], text)", "array_to_string(text[], text)", "set_config(text, text, bool)",
}

// sameFunctions gives a schema functions that take what PostgreSQL's own do, which only a search path that names pg_catalog later prefers.
const sameFunctions = `DO $do$
DECLARE f record;
BEGIN
	FOR f IN SELECT proname, pg_get_function_identity_arguments(oid) AS takes, prorettype::regtype AS gives, proretset AS many FROM pg_proc
		WHERE pronamespace = 'pg_catalog'::regnamespace AND prokind = 'f' AND proargmodes IS NULL AND proname IN ('pg_get_viewdef', 'pg_get_expr', 'pg_get_constraintdef', 'pg_get_indexdef', 'pg_get_partkeydef', 'format_type',
			'col_description', 'obj_description', 'pg_relation_size', 'pg_total_relation_size', 'pg_table_is_visible', 'pg_function_is_visible', 'pg_backend_pid', 'row_security_active', 'current_setting', 'set_config', 'regexp_replace', 'unnest',
			'to_jsonb', 'strpos', 'pg_get_userbyid', 'current_database', 'pg_database_size', 'version', 'has_schema_privilege', 'has_database_privilege', 'array_to_string', 'pg_encoding_to_char', 'now')
	LOOP
		EXECUTE format('CREATE OR REPLACE FUNCTION public.%I(%s) RETURNS %s%s LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION ''same function''; END $$', f.proname, f.takes, CASE WHEN f.many THEN 'SETOF ' ELSE '' END, f.gives);
	END LOOP;
END $do$`

// alikeOperators gives a schema an operator for each pair of types, those that PostgreSQL has one for too.
const alikeOperators = `DO $do$
DECLARE one text; other text; sign text; gives text;
BEGIN
	FOREACH one IN ARRAY ARRAY['int2','int4','int8','oid','name','text','"char"','regclass','regtype','regnamespace','jsonb','numeric','float4','float8'] LOOP
		FOREACH other IN ARRAY ARRAY['int2','int4','int8','oid','name','text','"char"','regclass','regtype','regnamespace','jsonb','numeric','float4','float8'] LOOP
			FOREACH gives IN ARRAY ARRAY['bool','text'] LOOP
				EXECUTE format('CREATE OR REPLACE FUNCTION public.alike_%s(%s, %s) RETURNS %s LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION ''alike operator''; END $$', gives, one, other, gives);
			END LOOP;
			FOREACH sign IN ARRAY ARRAY['=','<>','<','>','<=','>=','~','!~','~~','!~~','||','->>'] LOOP
				EXECUTE format('CREATE OPERATOR public.%s (LEFTARG = %s, RIGHTARG = %s, FUNCTION = public.alike_%s)', sign, one, other, CASE WHEN sign IN ('||', '->>') THEN 'text' ELSE 'bool' END);
			END LOOP;
		END LOOP;
	END LOOP;
END $do$`

// makeAlike fills the public schema with functions and operators that are like PostgreSQL's own and fail when they run.
func makeAlike(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	ctx := context.Background()
	_, err := conn.Exec(ctx, "SET search_path = pg_catalog")
	require.NoError(t, err)
	for _, f := range alikeFunctions {
		_, err := conn.Exec(ctx, `CREATE FUNCTION public.`+f+` RETURNS text LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'alike function'; END $$`)
		require.NoError(t, err, f)
	}
	for _, typ := range []string{"int4", "text", "public.mood"} {
		_, err := conn.Exec(ctx, fmt.Sprintf(`CREATE FUNCTION public.alike_count(int8, %[1]s) RETURNS int8 LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'alike aggregate'; END $$;
			CREATE AGGREGATE public.count(%[1]s) (SFUNC = public.alike_count, STYPE = int8, INITCOND = '0')`, typ))
		require.NoError(t, err)
	}
	for _, all := range []string{sameFunctions, alikeOperators} {
		_, err = conn.Exec(ctx, all)
		require.NoError(t, err)
	}
}

// What Marmot reads of a database, and how it writes it, is the same whatever functions and operators the schemas on its search path hold.
func TestStatementsUseWhatPostgreSQLBrings(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_PG_QUERY_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_PG_QUERY_DSN to read a real PostgreSQL")
	}
	// The second path is a login's that looks among PostgreSQL's own names last
	for _, path := range []string{`"$user", public`, "public, pg_catalog"} {
		t.Run(path, func(t *testing.T) { useWhatPostgreSQLBrings(t, dsn, path) })
	}
}

func useWhatPostgreSQLBrings(t *testing.T, dsn, path string) {
	const database = "marmot_test_catalog"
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
	cfg := server.Config().Copy()
	cfg.Database = database
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(ctx) })
	_, err = conn.Exec(ctx, `
		CREATE TYPE mood AS ENUM ('calm', 'cross');
		CREATE DOMAIN code AS text CHECK (VALUE ~ '^[A-Z]');
		CREATE FUNCTION greeting() RETURNS text LANGUAGE sql AS 'SELECT ''hello''';
		CREATE TABLE people (id int PRIMARY KEY, name text, kind mood DEFAULT 'calm', status text CHECK (status IN ('open', 'shut')), code code, UNIQUE (id, name));
		CREATE TABLE orders (id int PRIMARY KEY, person int REFERENCES people, name text, FOREIGN KEY (person, name) REFERENCES people (id, name));
		CREATE TABLE visits (id int, kind mood) PARTITION BY LIST (kind);
		CREATE TABLE visits_calm PARTITION OF visits FOR VALUES IN ('calm');
		CREATE VIEW calm AS SELECT id, name, kind FROM people WHERE kind = 'calm';
		CREATE MATERIALIZED VIEW counted AS SELECT kind, count(*) AS n FROM people GROUP BY kind;
		CREATE INDEX calm_people ON people (kind) WHERE kind = 'calm';
		COMMENT ON TABLE people IS 'Everyone';
		COMMENT ON COLUMN people.kind IS 'How they are';
		INSERT INTO people (id, name, status, code) VALUES (1, 'Ada', 'open', 'A'), (2, 'Ben', 'shut', 'B');
		ALTER TABLE people ENABLE ROW LEVEL SECURITY;
		CREATE POLICY everyone ON people USING (kind = 'calm' OR name <> '');
		ANALYZE`)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, "ALTER DATABASE "+database+" SET search_path = "+path)
	require.NoError(t, err)

	raw := pluginsdk.RawConfig{"host": cfg.Host, "port": int(cfg.Port), "user": cfg.User, "password": cfg.Password, "query_database": database, "ssl_mode": "disable",
		"tools": map[string]any{"comment_tables": []any{database + ".public.*"}}}
	s := &Source{}
	t.Cleanup(func() { s.closeConnection() })
	discover := func() (assets []pluginsdk.Asset, edges, numbers []string) {
		t.Helper()
		found, err := s.Discover(ctx, raw)
		require.NoError(t, err)
		require.Empty(t, found.NotRead)
		ours := map[string]bool{}
		for _, a := range found.Assets {
			if a.Metadata["database"] == database {
				for i := range a.Sources {
					a.Sources[i].LastSyncAt = time.Time{}
				}
				ours[*a.MRN] = a.Type != "Database"
				assets = append(assets, a)
			}
		}
		for _, e := range found.Lineage {
			if _, is := ours[e.Target]; is {
				edges = append(edges, fmt.Sprint(e))
			}
		}
		for _, n := range found.Statistics {
			// The size of the database itself grows with what the test puts in it
			if ours[n.AssetMRN] {
				numbers = append(numbers, fmt.Sprint(n))
			}
		}
		slices.Sort(edges)
		slices.Sort(numbers)
		return assets, edges, numbers
	}
	read := func(identity, statement string) (rows [][]any, err error) {
		err = s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement, Identity: identity}, func(c pluginsdk.QueryResultChunk) error {
			rows = append(rows, c.Rows...)
			return nil
		})
		return rows, err
	}
	index := func() string {
		t.Helper()
		res, err := s.ExecuteTool(ctx, raw, pluginsdk.ToolRequest{Tool: toolIndexUsage, Params: map[string]any{"database": database, "schema": "public", "table": "people"}})
		require.NoError(t, err)
		return string(res.Output)
	}

	shapes := func() map[tableKey]tableShape {
		t.Helper()
		found, err := connShapeReader{mustConfig(t, raw)}.shapes(ctx, database, []string{"public"})
		require.NoError(t, err)
		return found
	}

	assets, edges, numbers := discover()
	byName := map[string]pluginsdk.Asset{}
	for _, a := range assets {
		byName[*a.Name] = a
	}
	columns := byName["people"].Schema["columns"]
	assert.Contains(t, columns, `"data_type":"mood"`, "a type is written as people write it")
	assert.Contains(t, columns, `"column_default":"'calm'::mood"`)
	assert.Contains(t, columns, `"comment":"How they are"`)
	assert.Contains(t, columns, `"allowed_values":["open","shut"]`)
	assert.Equal(t, "LIST (kind)", byName["visits"].Metadata["partition_key"])
	require.NotNil(t, byName["calm"].Query)
	assert.NotContains(t, *byName["calm"].Query, "public.")
	assert.NotContains(t, *byName["counted"].Query, "public.")
	assert.NotEmpty(t, edges)
	assert.NotEmpty(t, numbers)
	indexes := index()
	assert.Contains(t, indexes, "'calm'::mood")

	tables := shapes()
	assert.Equal(t, "mood", tables[tableKey{database, "public", "people"}].columns["kind"])
	assert.Contains(t, tables[tableKey{database, "public", "orders"}].constraints["orders_person_fkey"], "REFERENCES people(id)")

	makeAlike(t, conn)

	assetsAfter, edgesAfter, numbersAfter := discover()
	assert.Equal(t, assets, assetsAfter)
	assert.Equal(t, edges, edgesAfter)
	assert.Equal(t, numbers, numbersAfter)
	assert.Equal(t, indexes, index())
	found, err := hasTables(ctx, mustConfig(t, raw), database)
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, tables, shapes())

	params := map[string]any{"database": database, "schema": "public", "table": "people", "column": "kind", "comment": "Their mood"}
	change := pluginsdk.ToolRequest{Tool: toolSetColumnComment, Params: params}
	planned, err := s.PlanTool(ctx, raw, change)
	require.NoError(t, err)
	change.Precondition = planned.Precondition
	_, err = s.ExecuteTool(ctx, raw, change)
	require.NoError(t, err)

	for _, statement := range []string{"SELECT greeting()", "SELECT name FROM calm", "SELECT code FROM people", "TABLE visits"} {
		_, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: statement, Identity: "user:ada"})
		require.NoError(t, err, statement)
	}
	rows, err := read("user:ada", "SELECT greeting()")
	require.NoError(t, err)
	assert.Equal(t, [][]any{{"hello"}}, rows, "a person's query finds functions where the login does")
	_, err = read("user:ada", "SELECT count(id) FROM people")
	require.ErrorContains(t, err, "alike aggregate", "and those too")

	const counting = "SELECT count(id), count(name), count(kind) FROM public.people"
	_, err = s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: counting, Identity: "marmot"})
	require.NoError(t, err)
	rows, err = read("marmot", counting)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "2 2 2", strings.Trim(fmt.Sprint(rows[0]), "[]"))
}

func mustConfig(t *testing.T, raw pluginsdk.RawConfig) *Config {
	t.Helper()
	config, err := parseConfig(raw)
	require.NoError(t, err)
	return config
}
