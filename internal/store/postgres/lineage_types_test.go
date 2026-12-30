package postgres_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// While somebody saves one of the links, everybody else reads and saves the rest, and that one gets its capitals in the end.
func TestTypesGetCapitalsBesideAServerThatRuns(t *testing.T) {
	pool := pgtest.TempDB(t)
	for _, m := range migrateTo(t, pool, 0) {
		if strings.HasSuffix(m.Name, "lineage_types_in_capitals.sql") {
			migrateTo(t, pool, m.Sequence-1)
		}
	}
	exec(t, pool, `INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT gen_random_uuid(), 't' || n, 'mrn://asset/table/postgresql/t' || n, 'Table', '{PostgreSQL}', 'test' FROM generate_series(0, 2500) n`)
	exec(t, pool, `WITH n AS (SELECT n, gen_random_uuid() AS event FROM generate_series(1, 2500) n),
		events AS (INSERT INTO lineage_events (event_id, event_time, event_type, event_data) SELECT event, now(), 'DIRECT', '{}' FROM n)
		INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type, origin)
		SELECT gen_random_uuid(), 'mrn://asset/table/postgresql/t0', 'mrn://asset/table/postgresql/t' || n, event,
			CASE n % 5 WHEN 0 THEN 'contains' WHEN 1 THEN ' Feeds ' WHEN 2 THEN ' ' WHEN 3 THEN repeat('a', 38) || 'b' ELSE 'FEEDS' END, CASE WHEN n = 5 THEN 'observed' ELSE 'declared' END FROM n`)

	saving, err := pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = saving.Rollback(t.Context()) }()
	_, err = saving.Exec(t.Context(), `UPDATE lineage_edges SET column_lineage = '[]' WHERE target_mrn = 'mrn://asset/table/postgresql/t10'`)
	require.NoError(t, err)
	done := make(chan struct{})
	go func() { defer close(done); migrateTo(t, pool, 0) }()
	left := func() (n int) {
		require.NoError(t, pool.QueryRow(t.Context(), `SELECT count(*) FROM lineage_edges WHERE origin = 'declared' AND type <> UPPER(BTRIM(type))`).Scan(&n))
		return n
	}
	require.Eventually(t, func() bool { return left() == 1 }, 30*time.Second, 20*time.Millisecond)
	_, err = pool.Exec(t.Context(), `SET lock_timeout = '2s'; UPDATE lineage_edges SET declared_by = 'x' WHERE target_mrn = 'mrn://asset/table/postgresql/t20'; RESET lock_timeout`)
	require.NoError(t, err)
	require.NoError(t, saving.Commit(t.Context()))
	<-done

	rows, err := pool.Query(t.Context(), `SELECT origin || ' ' || type || ' ' || count(*) FROM lineage_edges GROUP BY origin, type ORDER BY 1`)
	require.NoError(t, err)
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"declared " + strings.Repeat("A", 38) + "B 500", "declared CONTAINS 499", "declared DIRECT 500", "declared FEEDS 1000", "observed contains 1"}, stored)
}
