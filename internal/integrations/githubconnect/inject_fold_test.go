package githubconnect

import (
	"context"
	"encoding/json"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pluginConfig carries the GitHub plugin's json tags for the keys Marmot
// reserves. It is decoded with pluginsdk.UnmarshalConfig, the loader the
// plugin itself uses, so a key reaches a field here exactly when it would
// reach the plugin's.
type pluginConfig struct {
	Token      string `json:"token,omitempty"`
	Connection string `json:"connection,omitempty"`
	BaseURL    string `json:"base_url,omitempty"`
}

func decodePlugin(t *testing.T, config map[string]any) *pluginConfig {
	t.Helper()
	c, err := pluginsdk.UnmarshalConfig[pluginConfig](pluginsdk.RawConfig(config))
	require.NoError(t, err)
	return c
}

// The plugin decodes its config through encoding/json, which matches keys
// to fields case-insensitively with Unicode simple folding, the last match
// winning. Every spelling of a reserved key must give way to Marmot's value.
func TestInjectOverridesEverySpellingOfAReservedKey(t *testing.T) {
	for name, tc := range map[string]struct {
		config map[string]any
		want   pluginConfig
	}{
		"token with a Kelvin sign": {
			config: map[string]any{"connection": testGrant, "to\u212Aen": "ghp_someone_else"},
			want:   pluginConfig{Token: testToken},
		},
		"token upper-case": {
			config: map[string]any{"connection": testGrant, "TOKEN": "ghp_someone_else"},
			want:   pluginConfig{Token: testToken},
		},
		"connection upper-case": {
			config: map[string]any{"connection": testGrant, "CONNECTION": "mgg1.other.bWFj"},
			want:   pluginConfig{Token: testToken},
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeMinter{}
			i := &Injector{minter: m}
			_, err := i.Inject(context.Background(), "github", tc.config, false)
			require.NoError(t, err)
			assert.Equal(t, []string{testGrant}, m.grants, "only the exact connection key is minted for")
			assert.Equal(t, tc.want, *decodePlugin(t, tc.config))
		})
	}
}

// H1 holds for every spelling of base_url: any one the plugin could read
// that is not GitHub's API refuses the mint.
func TestInjectRefusesForeignBaseURLInAnySpelling(t *testing.T) {
	for name, extra := range map[string]map[string]any{
		"long s":             {"baſe_url": "https://evil.example"},
		"upper-case":         {"BASE_URL": "https://evil.example"},
		"beside the allowed": {"base_url": "https://api.github.com", "baſe_url": "https://evil.example"},
		"not a string":       {"Base_Url": 42},
	} {
		t.Run(name, func(t *testing.T) {
			m := &fakeMinter{}
			config := map[string]any{"owner": "acme", "connection": testGrant}
			for k, v := range extra {
				config[k] = v
			}
			_, err := (&Injector{minter: m}).Inject(context.Background(), "github", config, false)
			require.Error(t, err)
			assert.Empty(t, m.calls, "no token is minted")
			assert.Empty(t, decodePlugin(t, config).Token)
		})
	}
}

// Every spelling holding an allowed value is let through.
func TestInjectAllowsGitHubBaseURLInAnySpelling(t *testing.T) {
	config := map[string]any{"connection": testGrant, "BASE_URL": "https://api.github.com", "baſe_url": ""}
	_, err := (&Injector{minter: &fakeMinter{}}).Inject(context.Background(), "github", config, false)
	require.NoError(t, err)
	assert.Equal(t, testToken, config["token"])
}

func TestConfigKeysMatchEncodingJSON(t *testing.T) {
	config := map[string]any{"token": 1, "TOKEN": 2, "to\u212Aen": 3, "tokens": 4, "toke": 5, "conneçtion": 6, "CONNECTION": 7}
	assert.Equal(t, []string{"TOKEN", "token", "to\u212Aen"}, configKeys(config, "token"))
	assert.Equal(t, []string{"CONNECTION"}, configKeys(config, "connection"))
	assert.Empty(t, configKeys(config, "base_url"))

	SetConfigKey(config, "token", "mine")
	assert.Equal(t, "mine", config["token"])
	assert.Equal(t, []string{"token"}, configKeys(config, "token"))
	DeleteConfigKey(config, "connection")
	assert.NotContains(t, config, "CONNECTION")
}

// configKeys must agree with the decoder the plugin uses, or a spelling
// could reach a reserved field without Marmot seeing it.
func TestConfigKeysAgreeWithEncodingJSON(t *testing.T) {
	for _, key := range []string{"token", "TOKEN", "toKen", "to\u212Aen", "tokens", "base_url", "baſe_url", "BAſE_URL", "baseurl", "connection", "CONNECTION", "conneçtion", "kéy"} {
		raw, err := json.Marshal(map[string]string{key: "v"})
		require.NoError(t, err)
		var dst pluginConfig
		require.NoError(t, json.Unmarshal(raw, &dst))
		decoded := map[string]bool{"token": dst.Token == "v", "connection": dst.Connection == "v", "base_url": dst.BaseURL == "v"}
		for name, got := range decoded {
			assert.Equal(t, got, len(configKeys(map[string]any{key: "v"}, name)) == 1, "key %q, field %q", key, name)
		}
	}
}
