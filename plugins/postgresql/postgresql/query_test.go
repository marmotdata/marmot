package postgresql

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePlanCollectsRelations(t *testing.T) {
	relations, err := parsePlan([]byte(`[{"Plan": {
		"Node Type": "Hash Join",
		"Plans": [
			{"Node Type": "Seq Scan", "Relation Name": "orders", "Schema": "public"},
			{"Node Type": "Hash", "Plans": [
				{"Node Type": "Index Scan", "Relation Name": "customers", "Schema": "public"},
				{"Node Type": "Seq Scan", "Relation Name": "orders", "Schema": "public"}
			]}
		]
	}}]`))
	require.NoError(t, err)
	assert.Equal(t, []relation{{schema: "public", name: "orders"}, {schema: "public", name: "customers"}}, relations.relations)
	assert.Empty(t, relations.opaqueCalls)
}

func TestParsePlanRefusesWrites(t *testing.T) {
	// A data-modifying CTE inside a SELECT still plans a ModifyTable node.
	_, err := parsePlan([]byte(`[{"Plan": {
		"Node Type": "CTE Scan",
		"Plans": [{"Node Type": "ModifyTable", "Operation": "Delete", "Relation Name": "orders", "Schema": "public"}]
	}}]`))
	require.ErrorIs(t, err, errReadOnly)

	_, err = parsePlan([]byte(`[{"Plan": {"Node Type": "LockRows", "Plans": [{"Node Type": "Seq Scan", "Relation Name": "orders", "Schema": "public"}]}}]`))
	require.ErrorIs(t, err, errReadOnly)
}

func TestParsePlanWithNoRelations(t *testing.T) {
	relations, err := parsePlan([]byte(`[{"Plan": {"Node Type": "Result"}}]`))
	require.NoError(t, err)
	assert.Empty(t, relations.relations, "the host then falls back to a whole-source grant")
}

func TestParseConfigDefaultsQueryDatabase(t *testing.T) {
	config, err := parseConfig(map[string]any{"host": "db", "user": "marmot"})
	require.NoError(t, err)
	assert.Equal(t, "postgres", config.QueryDatabase)
	assert.Equal(t, 5432, config.Port)
}

func TestParseConfigDefaultsTrueOptions(t *testing.T) {
	config, err := parseConfig(map[string]any{"host": "db", "user": "marmot"})
	require.NoError(t, err)
	assert.True(t, config.ExcludeSystemSchemas, "system schemas are left out unless asked for")
	assert.True(t, config.IncludeColumns)

	config, err = parseConfig(map[string]any{"host": "db", "user": "marmot", "exclude_system_schemas": false})
	require.NoError(t, err)
	assert.False(t, config.ExcludeSystemSchemas, "an explicit false is kept")
}

// Two sources served by one process must each keep their own pool; asking for one never closes the other.
func TestQueryPoolsKeepOnePoolPerConfig(t *testing.T) {
	// pgxpool connects lazily, so these pools never touch the network.
	open := func() *pgxpool.Pool {
		pool, err := pgxpool.New(context.Background(), "postgres://u:p@127.0.0.1:1/db")
		require.NoError(t, err)
		return pool
	}
	var q queryPools
	a, b := q.put("a", open()), q.put("b", open())

	assert.Same(t, a, q.get("a"))
	assert.Same(t, b, q.get("b"))
	assert.NotSame(t, a, b)

	duplicate := open()
	assert.Same(t, a, q.put("a", duplicate), "a pool opened concurrently for the same config is discarded")

	q.pools["a"].lastUsed = time.Now().Add(-poolIdleTTL - time.Second)
	assert.Nil(t, q.get("a"), "an idle pool is closed and forgotten")
	assert.Same(t, b, q.get("b"))
}

// The statement's result never ends, so a call that reads on after it has its rows runs into the deadline.
func TestExecuteQueryStopsTheStatement(t *testing.T) {
	conn, raw, db := testDB(t, "marmot_test_limit")
	raw["query_database"] = db
	const endless = `SELECT generate_series(1, 1000000000000) AS marmot_test_limit, repeat('x', 100) AS padding`
	s := &Source{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// More calls than the pool has connections, so one that is never given back would block the last ones.
	for range 8 {
		var rows int
		err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: endless, MaxRows: 1001}, func(chunk pluginsdk.QueryResultChunk) error {
			rows += len(chunk.Rows)
			return nil
		})
		require.NoError(t, err)
		require.Equal(t, 1001, rows)
	}

	gone := errors.New("the reader went away")
	err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: endless}, func(pluginsdk.QueryResultChunk) error { return gone })
	require.ErrorIs(t, err, gone)

	callCtx, stop := context.WithCancel(ctx)
	defer stop()
	err = s.ExecuteQuery(callCtx, raw, pluginsdk.QueryRequest{Statement: endless}, func(pluginsdk.QueryResultChunk) error {
		stop()
		return nil
	})
	require.ErrorIs(t, err, context.Canceled, "a caller's own cancel is still an error")

	require.Eventually(t, func() bool {
		var running int
		err := conn.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE application_name = 'marmot-query' AND state <> 'idle' AND query LIKE '%marmot_test_limit%'`).Scan(&running)
		return err == nil && running == 0
	}, 5*time.Second, 50*time.Millisecond, "nothing is left running or in a transaction at the source")
}

// Whoever watches their database sees which statements Marmot started by itself.
func TestCountingSaysWhoItIs(t *testing.T) {
	_, raw, db := testDB(t, "marmot_test_counting")
	raw["query_database"] = db
	s := &Source{}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	// On the same connection, one after the other
	for _, c := range [][2]string{{"marmot", "marmot-counting"}, {"user:ada", "marmot-query"}, {"marmot", "marmot-counting"}} {
		var name any
		err := s.ExecuteQuery(ctx, raw, pluginsdk.QueryRequest{Statement: "SELECT current_setting('application_name')", MaxRows: 1, Identity: c[0]}, func(chunk pluginsdk.QueryResultChunk) error {
			for _, row := range chunk.Rows {
				name = row[0]
			}
			return nil
		})
		require.NoError(t, err)
		assert.Equal(t, c[1], name)
	}
}
