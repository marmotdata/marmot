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

// TestParseConfigSecureDefault checks secure is on when its key is absent, as documented, so plaintext is an explicit opt-out, and an explicit false is kept.
func TestParseConfigSecureDefault(t *testing.T) {
	cfg, err := parseConfig(pluginsdk.RawConfig{"host": "localhost", "user": "marmot"})
	require.NoError(t, err)
	assert.True(t, cfg.Secure, "secure should default to true")

	cfg, err = parseConfig(pluginsdk.RawConfig{"host": "localhost", "user": "marmot", "secure": false})
	require.NoError(t, err)
	assert.False(t, cfg.Secure, "an explicit false should be kept")
}

// TestParseConfigPortFollowsSecure checks an absent port defaults to the TLS port of the protocol while secure is on (native 9440, http 8443) and to the plaintext one when secure is false (9000, 8123), and an explicit port is never changed.
func TestParseConfigPortFollowsSecure(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  pluginsdk.RawConfig
		want int
	}{
		{"native, secure absent, port absent", pluginsdk.RawConfig{}, 9440},
		{"native, secure false, port absent", pluginsdk.RawConfig{"secure": false}, 9000},
		{"native, secure absent, port set", pluginsdk.RawConfig{"port": 19000}, 19000},
		{"native, secure false, port set", pluginsdk.RawConfig{"secure": false, "port": 19000}, 19000},
		{"http, secure absent, port absent", pluginsdk.RawConfig{"protocol": "http"}, 8443},
		{"http, secure false, port absent", pluginsdk.RawConfig{"protocol": "http", "secure": false}, 8123},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.raw["host"], tc.raw["user"] = "localhost", "marmot"
			cfg, err := parseConfig(tc.raw)
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.Port)
		})
	}
}
