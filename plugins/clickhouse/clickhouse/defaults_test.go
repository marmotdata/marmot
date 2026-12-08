package clickhouse

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseConfigDiscoveryDefaults checks the discovery switches documented as true are on when their keys are absent and an explicit false is kept; parseConfig is the one path Validate, Discover and data queries take.
func TestParseConfigDiscoveryDefaults(t *testing.T) {
	cfg, err := parseConfig(pluginsdk.RawConfig{"host": "localhost", "user": "marmot", "secure": false})
	require.NoError(t, err)
	assert.True(t, cfg.IncludeDatabases, "include_databases should default to true")
	assert.True(t, cfg.IncludeColumns, "include_columns should default to true")
	assert.True(t, cfg.EnableMetrics, "enable_metrics should default to true")
	assert.True(t, cfg.ExcludeSystemTables, "exclude_system_tables should default to true")

	cfg, err = parseConfig(pluginsdk.RawConfig{
		"host": "localhost", "user": "marmot", "secure": false,
		"include_databases": false, "include_columns": false, "enable_metrics": false, "exclude_system_tables": false,
	})
	require.NoError(t, err)
	assert.False(t, cfg.IncludeDatabases)
	assert.False(t, cfg.IncludeColumns)
	assert.False(t, cfg.EnableMetrics)
	assert.False(t, cfg.ExcludeSystemTables)
}
