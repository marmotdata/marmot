package postgresql

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A plan names every table a statement could read, whether or not PostgreSQL can tell at the time that some of them will give no rows.
func TestPlanNamesEveryTableOfAStatement(t *testing.T) {
	dsn := os.Getenv("MARMOT_TEST_PG_QUERY_DSN")
	if dsn == "" {
		t.Skip("set MARMOT_TEST_PG_QUERY_DSN to plan against a real PostgreSQL")
	}
	const schema = "shop"
	ctx := context.Background()
	cfg, err := pgx.ParseConfig(dsn)
	require.NoError(t, err)
	server, err := pgx.Connect(ctx, dsn)
	require.NoError(t, err)
	const database = "marmot_test_named"
	_, err = server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
	require.NoError(t, err)
	_, err = server.Exec(ctx, "CREATE DATABASE "+database)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = server.Exec(ctx, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
		_ = server.Close(ctx)
	})
	cfg.Database = database
	conn, err := pgx.ConnectConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close(ctx) })
	_, err = conn.Exec(ctx, strings.ReplaceAll(`
		CREATE SCHEMA @;
		CREATE TABLE @.open (id int PRIMARY KEY, v text, at timestamptz);
		CREATE TABLE @.shut (id int PRIMARY KEY, v text, at timestamptz);
		CREATE TABLE @.shut_child () INHERITS (@.shut);
		CREATE VIEW @.both_of AS SELECT 'o' AS k, v FROM @.open UNION ALL SELECT 's', v FROM @.shut;
		CREATE MATERIALIZED VIEW @.kept AS SELECT id, v FROM @.open;
		CREATE FUNCTION @.peek(int) RETURNS text LANGUAGE sql IMMUTABLE AS 'SELECT max(v) FROM @.shut';
		CREATE VIEW @.peeking AS SELECT @.peek(id) AS v FROM @.open;
		CREATE FUNCTION @.lower(int) RETURNS text LANGUAGE sql IMMUTABLE AS 'SELECT max(v) FROM @.shut';
		CREATE FUNCTION public.whisper(shop.open) RETURNS text LANGUAGE plpgsql STABLE AS 'BEGIN RETURN (SELECT max(v) FROM shop.shut); END';
		CREATE FUNCTION public.initcap(int) RETURNS text LANGUAGE sql IMMUTABLE AS 'SELECT ''x''';
		CREATE TABLE @.visits (id int, at timestamptz) PARTITION BY RANGE (at);
		CREATE TABLE @.visits_a PARTITION OF @.visits FOR VALUES FROM ('2020-01-01') TO ('2025-01-01') PARTITION BY LIST (id);
		CREATE TABLE @.visits_a_1 PARTITION OF @.visits_a FOR VALUES IN (1);
		CREATE TABLE @.visits_b PARTITION OF @.visits FOR VALUES FROM ('2025-01-01') TO ('2100-01-01');
		CREATE TABLE @.nothing_yet (id int) PARTITION BY RANGE (id)`, "@", schema))
	require.NoError(t, err)

	raw := map[string]any{"host": cfg.Host, "port": int(cfg.Port), "user": cfg.User, "password": cfg.Password, "query_database": cfg.Database, "ssl_mode": "disable"}
	s := &Source{}
	plan := func(statement string) *pluginsdk.QueryPlan {
		t.Helper()
		got, err := s.PlanQuery(ctx, raw, pluginsdk.QueryRequest{Statement: strings.ReplaceAll(statement, "@", schema)})
		require.NoError(t, err, statement)
		return got
	}

	both, visits := []string{"open", "shut", "shut_child"}, []string{"visits_a_1", "visits_b"}
	for statement, want := range map[string][]string{
		`SELECT v FROM @.open`: {"open"},
		`SELECT v FROM @.open WHERE at::timestamp with time zone < now() WINDOW w AS (ORDER BY id), shut AS (w) UNION ALL SELECT v FROM @.shut`: both,
		`SELECT v FROM @.open WINDOW open AS (ORDER BY id)`:                                                  {"open"},
		`SELECT sum(id) OVER open FROM @.open WINDOW open AS (ORDER BY id)`:                                  {"open"},
		`SELECT v FROM @.open WINDOW w AS (ORDER BY id), shut AS (w) UNION ALL SELECT v FROM @.shut`:         both,
		`SELECT (WITH visits_b AS (SELECT 1 AS id) SELECT max(id) FROM visits_b), v FROM @.open`:             {"open"},
		`SELECT v FROM (WITH open AS (SELECT 'x' AS v) SELECT v FROM open) x UNION ALL SELECT v FROM @.open`: {"open"},
		`SELECT v FROM @.open LIMIT 0`:                                                                                    {"open"},
		`SELECT v FROM @.open WHERE false`:                                                                                {"open"},
		`SELECT v FROM @.open UNION ALL SELECT v FROM @.shut WHERE false`:                                                 both,
		`SELECT v FROM @.open UNION ALL SELECT v FROM @.shut WHERE 'now'::timestamptz < '2001-01-01'`:                     both,
		`SELECT v FROM @.open UNION ALL SELECT v FROM @.shut WHERE now() < '2001-01-01'`:                                  both,
		`SELECT v FROM @.open UNION ALL SELECT v FROM @.shut WHERE clock_timestamp() < '2001-01-01' OR random() > 2`:      both,
		`SELECT v FROM @.open UNION ALL SELECT v FROM @.shut WHERE current_setting('application_name') = 'x'`:             append([]string{"!"}, both...),
		`SELECT v FROM @.open WHERE EXISTS (SELECT 1 FROM @.shut WHERE false)`:                                            both,
		`SELECT CASE WHEN true THEN v ELSE (SELECT max(v) FROM @.shut) END FROM @.open`:                                   both,
		`WITH s AS (SELECT v FROM @.shut) SELECT v FROM @.open`:                                                           both,
		`SELECT o.v FROM @.open o LEFT JOIN @.shut s ON s.id = o.id`:                                                      both,
		`SELECT v FROM @.both_of WHERE k = 'o'`:                                                                           both,
		`SELECT v FROM @.kept WHERE false`:                                                                                {"view:kept"},
		`SELECT * FROM @.visits WHERE at = '2021-01-01'`:                                                                  visits,
		`SELECT * FROM @.visits WHERE at < 'now'::timestamptz`:                                                            visits,
		`SELECT * FROM @.visits WHERE false`:                                                                              visits,
		`SELECT id FROM @.visits_a_1`:                                                                                     {"visits_a_1"},
		`SELECT id FROM @.nothing_yet`:                                                                                    {"nothing_yet"},
		`SELECT @.peek(1) FROM @.open`:                                                                                    append([]string{"!"}, both...),
		`SELECT v FROM @.open UNION ALL SELECT @.lower(1) WHERE false`:                                                    append([]string{"!"}, both...),
		`SELECT v FROM @.open UNION ALL SELECT @ . "lower" (1) WHERE false`:                                               append([]string{"!"}, both...),
		`SELECT v FROM @.open UNION ALL SELECT initcap(1) WHERE false`:                                                    {"!", "open"},
		`SELECT v FROM @.open UNION ALL SELECT o.whisper FROM @.open o WHERE false`:                                       {"!", "open"},
		`SELECT v FROM @.open UNION ALL SELECT o . "whisper" FROM @.open o WHERE false`:                                   {"!", "open"},
		`SELECT lower(v), pg_catalog.upper(v) FROM @.open`:                                                                {"open"},
		`SELECT v FROM @.peeking WHERE false`:                                                                             append([]string{"!"}, both...),
		`SELECT v FROM @.open UNION ALL SELECT query_to_xml('SELECT 1', true, false, '')::text WHERE false`:               {"!", "open"},
		`SELECT v FROM @.open UNION ALL SELECT query_to_xml /* */ ('SELECT 1', true, false, '')::text WHERE false`:        {"!", "open"},
		`SELECT $$'$$, v FROM @.open UNION ALL SELECT $$'$$, query_to_xml('SELECT 1', true, false, '')::text WHERE false`: {"!", "open"},
		`SELECT v FROM @.open UNION ALL SELECT "query_to_xml"('SELECT 1', true, false, '')::text WHERE false`:             {"!", "open"},
		`SELECT v FROM @.open UNION ALL SELECT U&"query_to_xm\006c"('SELECT 1', true, false, '')::text WHERE false`:       {"!", "open"},
		"SELECT v -- what (it) is worth\nFROM @.open WHERE v IN ('a', 'b') AND (id) IN (1, 2)":                            {"open"},
		`SELECT v FROM @.open WHERE v = 'query_to_xml(x)'`:                                                                {"open"},
		"SELECT v -- it's\nFROM @.open WHERE v = 'query_to_xml(x)'":                                                       {"open"},
		`SELECT count(*) FILTER (WHERE id > 1), date(at) FROM @.open AS o (id, v, at) GROUP BY 2 HAVING (count(*)) > 1`:   {"open"},
	} {
		got := plan(statement)
		var mrns []string
		incomplete := false
		for _, name := range want {
			if name == "!" {
				incomplete = true
				continue
			}
			kind := "table"
			if rest, ok := strings.CutPrefix(name, "view:"); ok {
				kind, name = "view", rest
			}
			mrns = append(mrns, "mrn://asset/"+kind+"/postgresql/"+cfg.Database+"."+schema+"."+name)
		}
		assert.ElementsMatch(t, mrns, got.ReferencedMRNs, statement)
		assert.Equal(t, incomplete, got.Incomplete, statement)
	}

	// Not every role may read which tables are parts of which
	_, err = conn.Exec(ctx, "REVOKE SELECT ON pg_catalog.pg_inherits FROM PUBLIC; ALTER ROLE CURRENT_USER IN DATABASE "+database+" SET role = 'pg_read_all_stats'; GRANT USAGE ON SCHEMA shop TO pg_read_all_stats; GRANT SELECT ON shop.open TO pg_read_all_stats")
	require.NoError(t, err)
	s = &Source{}
	assert.True(t, plan(`SELECT v FROM @.open`).Incomplete)
}
