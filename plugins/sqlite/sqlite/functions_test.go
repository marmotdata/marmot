package sqlite

import (
	"database/sql"
	"maps"
	"slices"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The functions of the engine that need the whole source. Read about one that this test names before it goes here or on the list.
func TestEveryFunctionOfTheEngineIsKnown(t *testing.T) {
	known := toSet("load_extension", "rtreecheck", "rtreedepth", "rtreenode", "sqlite_log", "sqlite_offset", "match", "geopoly_debug",
		"bm25", "highlight", "snippet", "fts5", "fts5_get_locale", "fts5_insttoken", "fts5_locale", "fts5_source_id")
	db, err := sql.Open("sqlite", ":memory:")
	require.NoError(t, err)
	defer db.Close()
	rows, err := db.QueryContext(t.Context(), "SELECT DISTINCT name FROM pragma_function_list")
	require.NoError(t, err)
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		seen[name] = true
		assert.True(t, known[name] != safeFunctions[name], name)
	}
	require.NoError(t, rows.Err())
	assert.Subset(t, slices.Collect(maps.Keys(seen)), []string{"lower", "json_extract", "row_number"})
}

func TestPlanQuery_WhatNeedsTheWholeSource(t *testing.T) {
	path := newQueryTestDB(t)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	for _, stmt := range []string{"CREATE VIRTUAL TABLE places USING rtree(id, x1, x2)", "CREATE TABLE kept (a TEXT PRIMARY KEY, b TEXT) WITHOUT ROWID", "CREATE TABLE counted (id INTEGER PRIMARY KEY AUTOINCREMENT)", "CREATE INDEX idx_name ON users(name)", "ANALYZE"} {
		_, err := db.ExecContext(t.Context(), stmt)
		require.NoError(t, err, stmt)
	}
	require.NoError(t, db.Close())
	s := &Source{}
	plan := func(statement string) *pluginsdk.QueryPlan {
		p, err := s.PlanQuery(t.Context(), pluginsdk.RawConfig{"path": path}, pluginsdk.QueryRequest{Statement: statement})
		require.NoError(t, err, statement)
		return p
	}
	for _, statement := range []string{
		"SELECT sql FROM sqlite_master", "SELECT sql FROM sqlite_schema", `SELECT count(*) FROM "main" . [sqlite_master]`, "SELECT name FROM users WHERE id = (SELECT count(*) FROM sqlite_master)", "SELECT * FROM sqlite_temp_master", "SELECT * FROM sqlite_temp_schema",
		"SELECT * FROM sqlite_sequence", "SELECT * FROM sqlite_stat1", "SELECT rtreecheck('main', 'places')", "SELECT name FROM users WHERE rtreecheck('places') = 'ok'", "SELECT * FROM places", "SELECT * FROM json_each('[1]')", "SELECT * FROM dbstat", "SELECT * FROM sqlite_dbpage",
	} {
		assert.True(t, plan(statement).Incomplete, statement)
	}
	for statement, tables := range map[string]int{
		"SELECT upper(name), count(*), group_concat(id, ',') FROM users GROUP BY 1 HAVING count(*) > 0 ORDER BY 2":              1,
		"SELECT u.name, sum(o.amount) OVER (PARTITION BY u.id ORDER BY o.id) FROM users u JOIN orders o ON o.user_id = u.id":    2,
		"SELECT date('now'), strftime('%Y', 'now'), round(1.5), coalesce(NULL, 'a'), CURRENT_TIMESTAMP":                         0,
		"SELECT * FROM users WHERE id = 1 OR name = 'bob' OR name LIKE 'a%'":                                                    1,
		"SELECT json_extract('{\"a\":1}', '$.a'), '{\"a\":1}' ->> 'a'":                                                          0,
		"SELECT DISTINCT name FROM active_users UNION SELECT 'x' ORDER BY 1 LIMIT 5":                                            1,
		"WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 5) SELECT i, lag(i) OVER (ORDER BY i) FROM n": 0,
		"SELECT b FROM kept WHERE a = 'x'": 1,
		"SELECT max(id) FROM counted":      1,
		"SELECT name FROM users WHERE id IN (SELECT user_id FROM orders WHERE amount > (SELECT avg(amount) FROM orders)) ORDER BY name": 2,
	} {
		p := plan(statement)
		assert.False(t, p.Incomplete, statement)
		assert.Len(t, p.ReferencedMRNs, tables, statement)
	}
}
