package neo4j

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadConfig(t *testing.T) {
	cfg, err := loadConfig(baseConfig())
	require.NoError(t, err)
	assert.Equal(t, defaultQueryTimeout, cfg.QueryTimeout, "the timeout defaults in Validate")

	ok := []pluginsdk.RawConfig{
		{"uri": "neo4j+s://abc.databases.neo4j.io", "token": "sso-token"},
		{"uri": "bolt+ssc://10.0.0.1", "username": "u", "password": "p"},
	}
	for _, raw := range ok {
		_, err := loadConfig(raw)
		assert.NoError(t, err, raw)
	}
	bad := map[string]pluginsdk.RawConfig{
		"no uri":             {"username": "u", "password": "p"},
		"http scheme":        {"uri": "http://host:7474", "username": "u", "password": "p"},
		"credentials in uri": {"uri": "bolt://u:p@host", "username": "u", "password": "p"},
		"no host":            {"uri": "bolt://", "username": "u", "password": "p"},
		"no credentials":     {"uri": "bolt://host"},
		"both":               {"uri": "bolt://host", "username": "u", "password": "p", "token": "t"},
		"timeout too large":  {"uri": "bolt://host", "username": "u", "password": "p", "query_timeout_seconds": 99999},
	}
	for name, raw := range bad {
		_, err := loadConfig(raw)
		assert.Error(t, err, name)
	}
}

func TestZoneHost(t *testing.T) {
	cfg, err := loadConfig(pluginsdk.RawConfig{"uri": "neo4j+s://ABC.databases.neo4j.io", "token": "t"})
	require.NoError(t, err)
	assert.Equal(t, "abc.databases.neo4j.io:7687", cfg.zoneHost())
}

func TestMetaDeclaresAVersionBound(t *testing.T) {
	m := Meta()
	assert.Equal(t, ">=0.13.0", m.MarmotVersion)
	assert.Equal(t, "neo4j", m.ID)
}
