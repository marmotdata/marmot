package community

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func TestTrustedConfigKeepsOnlyDefaultsNoRuleReads(t *testing.T) {
	permissions := pluginsdk.Permissions{
		Network: []pluginsdk.NetworkRule{{FromConfig: "connection.host", PortFromConfig: "port"}},
		Files:   []pluginsdk.FileRule{{FromConfig: "path"}},
		SignIn:  []pluginsdk.HostSignIn{{Type: pluginsdk.HostSignInOAuth2, TokenField: "access_token"}, {Type: pluginsdk.HostSignInGitHub}},
	}
	signIn := []pluginsdk.SignInMethod{{ID: "marmot", Identity: pluginsdk.SignInIdentityMarmot, Fields: []string{"url"}, Federation: &pluginsdk.FederatedSignIn{Kind: pluginsdk.FederationBearer, AudienceFrom: "endpoint"}}}
	stored := map[string]any{"connection": map[string]any{"host": "db.example.com"}, "schema": "sales"}
	validated := map[string]any{
		"connection":   map[string]any{"host": "other.example.org"},
		"schema":       "public",
		"port":         5432,
		"path":         "/etc",
		"access_token": "x",
		"connection2":  "kept",
		"token":        "x",
		"url":          "https://other.example.org",
		"endpoint":     "https://other.example.org",
		"audience":     "https://other.example.org",
		"batch_size":   100,
	}
	assert.Equal(t, map[string]any{
		"connection":  map[string]any{"host": "db.example.com"},
		"schema":      "sales",
		"connection2": "kept",
		"batch_size":  100,
	}, TrustedConfig(stored, validated, permissions, signIn))
}

func TestTrustedConfigNeverDropsAStoredSetting(t *testing.T) {
	stored := map[string]any{"audience": "https://grafana.example.com", "server": "https://grafana.example.com/api"}
	assert.Equal(t, stored, TrustedConfig(stored, map[string]any{}, pluginsdk.Permissions{}, nil))
}
