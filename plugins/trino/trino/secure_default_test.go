package trino

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestParseConfigSecureDefault checks secure is on when its key is absent, as documented, so plain HTTP is an explicit opt-out, and an explicit false is kept; parseConfig is the path Validate, Discover and data queries take.
func TestParseConfigSecureDefault(t *testing.T) {
	cfg, err := parseConfig(pluginsdk.RawConfig{"host": "localhost", "user": "marmot"})
	require.NoError(t, err)
	assert.True(t, cfg.Secure, "secure should default to true")

	cfg, err = parseConfig(pluginsdk.RawConfig{"host": "localhost", "user": "marmot", "secure": false})
	require.NoError(t, err)
	assert.False(t, cfg.Secure, "an explicit false should be kept")
}

// TestParseConfigPortFollowsSecure checks an absent port defaults to the HTTPS port 8443 while secure is on and to 8080 when secure is false, and an explicit port is never changed.
func TestParseConfigPortFollowsSecure(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  pluginsdk.RawConfig
		want int
	}{
		{"secure absent, port absent", pluginsdk.RawConfig{}, 8443},
		{"secure false, port absent", pluginsdk.RawConfig{"secure": false}, 8080},
		{"secure absent, port set", pluginsdk.RawConfig{"port": 9090}, 9090},
		{"secure false, port set", pluginsdk.RawConfig{"secure": false, "port": 9090}, 9090},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.raw["host"], tc.raw["user"] = "localhost", "marmot"
			cfg, err := parseConfig(tc.raw)
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.Port)
		})
	}
}

// TestConfigSpecPortHasNoFixedDefault checks the port field carries no fixed default, because the pipeline form prefills a field's default and 8080 beside secure on would stop a form-made pipeline getting 8443.
func TestConfigSpecPortHasNoFixedDefault(t *testing.T) {
	for _, f := range Meta().ConfigSpec {
		if f.Name == "port" {
			assert.Nil(t, f.Default, "port default")
			assert.Contains(t, f.Description, "8443")
			return
		}
	}
	t.Fatal("no port field in the config spec")
}
