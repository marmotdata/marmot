package dremio

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadConfigDefaults(t *testing.T) {
	cfg, err := loadConfig(pluginsdk.RawConfig{"url": "http://dremio:9047/", "token": "pat"})
	require.NoError(t, err)
	assert.True(t, cfg.IncludeSources)
	assert.True(t, cfg.IncludeSpaces)
	assert.False(t, cfg.IncludeHomeSpaces)
	assert.True(t, cfg.IncludeWikis)
	assert.True(t, cfg.IncludeTags)
	assert.True(t, cfg.IncludeReflections)
	assert.True(t, cfg.IncludeLineage)
	assert.Equal(t, 300, cfg.QueryTimeout)
	assert.Equal(t, 8, cfg.Concurrency)
	assert.Equal(t, "dremio:9047", cfg.zoneHost())

	off, err := loadConfig(pluginsdk.RawConfig{"url": "https://dremio", "token": "pat", "include_wikis": false, "include_lineage": false})
	require.NoError(t, err)
	assert.False(t, off.IncludeWikis)
	assert.False(t, off.IncludeLineage)
	assert.True(t, off.IncludeTags)
	assert.Equal(t, "dremio:443", off.zoneHost())
}

func TestLoadConfigRefusals(t *testing.T) {
	for name, raw := range map[string]pluginsdk.RawConfig{
		"no url":                 {"token": "pat"},
		"url with path":          {"url": "https://dremio/api/v3", "token": "pat"},
		"url with credentials":   {"url": "https://u:p@dremio", "token": "pat"},
		"other scheme":           {"url": "ftp://dremio", "token": "pat"},
		"no credentials":         {"url": "https://dremio"},
		"token and username":     {"url": "https://dremio", "token": "pat", "username": "u", "password": "p"},
		"username no password":   {"url": "https://dremio", "username": "u"},
		"cloud with password":    {"url": "https://api.dremio.cloud", "project_id": "p", "username": "u", "password": "p"},
		"bad project id":         {"url": "https://api.dremio.cloud", "project_id": "p/../x", "token": "pat"},
		"bad tools path":         {"url": "https://dremio", "token": "pat", "tools": map[string]any{"datasets": []any{`a."b`}}},
		"timeout out of range":   {"url": "https://dremio", "token": "pat", "query_timeout_seconds": 0.5e5},
		"concurrency over limit": {"url": "https://dremio", "token": "pat", "concurrency": 64},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := loadConfig(raw)
			assert.Error(t, err)
		})
	}
}

func TestWantRoot(t *testing.T) {
	cfg, err := loadConfig(pluginsdk.RawConfig{"url": "https://dremio", "token": "pat", "sources": []any{"pg"}})
	require.NoError(t, err)
	assert.True(t, cfg.wantRoot("SOURCE", "pg"))
	assert.False(t, cfg.wantRoot("SOURCE", "s3"))
	assert.True(t, cfg.wantRoot("SPACE", "anything"))
	assert.False(t, cfg.wantRoot("HOME", "@me"))
}

func TestMeta(t *testing.T) {
	m := Meta()
	assert.Equal(t, "dremio", m.ID)
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	require.NoError(t, pluginsdk.ValidateManifest(ToolSpecs()))
	require.NoError(t, pluginsdk.ValidateTriggers(TriggerSpecs()))
}

func TestToolsAllows(t *testing.T) {
	tc := ToolsConfig{Datasets: []string{"analytics.marts", `shop_pg."my.schema".orders`}}
	assert.True(t, tc.allows([]string{"analytics", "marts", "revenue"}))
	assert.False(t, tc.allows([]string{"analytics", "orders_enriched"}))
	assert.True(t, tc.allows([]string{"shop_pg", "my.schema", "orders"}))
	assert.False(t, tc.allows([]string{"shop_pg", "my", "schema", "orders"}))
	assert.False(t, (&ToolsConfig{}).allows([]string{"a", "b"}), "empty allows none")
}
