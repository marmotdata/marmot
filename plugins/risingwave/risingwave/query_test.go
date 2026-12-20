package risingwave

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRefuseWrite(t *testing.T) {
	for _, stmt := range []string{
		"SELECT 1", "  -- note\n select * from t", "/* c */ (SELECT 1)", "WITH a AS (SELECT 1) SELECT * FROM a", "VALUES (1)", "TABLE t",
		"SELECT 'set_config(1)' FROM t", "SELECT 1 -- set_config(\n",
	} {
		assert.NoError(t, refuseWrite(stmt), stmt)
	}
	for _, stmt := range []string{
		"DELETE FROM t", "INSERT INTO t VALUES (1)", "CREATE TABLE x (a int)", "ALTER SOURCE s SET SOURCE_RATE_LIMIT TO 0",
		"CANCEL JOBS 1", "FLUSH", "-- only a comment", "/* unterminated", "EXPLAIN SELECT 1",
		"SELECT set_config('a', 'b', false)", "SELECT pg_catalog.SET_CONFIG ('a', 'b', false)", "SELECT 'unterminated",
	} {
		assert.ErrorIs(t, refuseWrite(stmt), errReadOnly, stmt)
	}
}

// The plan shapes are RisingWave 3.1's EXPLAIN (FORMAT JSON) output.
func TestParsePlanCollectsRelations(t *testing.T) {
	s, err := parsePlan([]byte(`{"name": "BatchExchange", "fields": {"dist": "Single"}, "children": [
		{"name": "BatchLookupJoin", "fields": {"lookup table": "order_totals", "type": "Inner"}, "children": [
			{"name": "BatchExchange", "fields": {}, "children": [
				{"name": "BatchScan", "fields": {"columns": ["id", "name"], "table": "customers"}, "children": []}]}]},
		{"name": "BatchKafkaScan", "fields": {"source": "events"}, "children": []},
		{"name": "BatchScan", "fields": {"table": "customers"}, "children": []}]}`))
	require.NoError(t, err)
	assert.Equal(t, []string{"order_totals", "customers", "events"}, s.names)
	assert.False(t, s.opaque)
}

func TestParsePlanMarksUnnamedReadsOpaque(t *testing.T) {
	for _, plan := range []string{
		`{"name": "BatchSysScan", "fields": {"table": "rw_sinks"}, "children": []}`,
		`{"name": "BatchPostgresQuery", "fields": {}, "children": []}`,
		`{"name": "BatchFileScan", "fields": {}, "children": []}`,
	} {
		s, err := parsePlan([]byte(plan))
		require.NoError(t, err)
		assert.True(t, s.opaque, plan)
	}
	s, err := parsePlan([]byte(`{"name": "BatchProjectSet", "fields": {}, "children": [{"name": "BatchValues", "fields": {}, "children": []}]}`))
	require.NoError(t, err)
	assert.False(t, s.opaque, "generate_series reads no data")
	assert.Empty(t, s.names)
}

func TestParsePlanRefusesWrites(t *testing.T) {
	_, err := parsePlan([]byte(`{"name": "BatchExchange", "fields": {}, "children": [{"name": "BatchDelete", "fields": {"table": "t"}, "children": []}]}`))
	assert.ErrorIs(t, err, errReadOnly)
}

func TestParseConfigDefaults(t *testing.T) {
	c, err := parseConfig(pluginsdk.RawConfig{"host": "rw", "user": "root"})
	require.NoError(t, err)
	assert.Equal(t, 4566, c.Port)
	assert.Equal(t, "dev", c.Database)
	assert.Equal(t, "dev", c.QueryDatabase)
	assert.Equal(t, "disable", c.SSLMode)
	assert.True(t, c.IncludeColumns)
	assert.True(t, c.IncludeFunctions)

	c, err = parseConfig(pluginsdk.RawConfig{"host": "rw", "user": "root", "include_columns": false, "include_functions": false})
	require.NoError(t, err)
	assert.False(t, c.IncludeColumns, "an explicit false is kept")
	assert.False(t, c.IncludeFunctions)

	_, err = parseConfig(pluginsdk.RawConfig{"user": "root"})
	assert.Error(t, err, "host is required")
}

func TestParseConfigChecksToolEntries(t *testing.T) {
	_, err := parseConfig(pluginsdk.RawConfig{"host": "rw", "user": "root", "tools": map[string]any{"sources": []any{"shop.clicks"}}})
	assert.ErrorContains(t, err, "database.schema.source")
	_, err = parseConfig(pluginsdk.RawConfig{"host": "rw", "user": "root", "tools": map[string]any{"job_schemas": []any{"dev"}}})
	assert.ErrorContains(t, err, "database.schema")
	_, err = parseConfig(pluginsdk.RawConfig{"host": "rw", "user": "root", "tools": map[string]any{"sources": []any{"dev.shop.clicks"}, "job_schemas": []any{"dev.shop"}}})
	assert.NoError(t, err)
}
