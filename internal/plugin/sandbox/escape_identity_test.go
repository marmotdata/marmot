//go:build (linux && (amd64 || arm64)) || darwin

package sandbox

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEscapeIdentityToken(t *testing.T) {
	const audience = "https://grafana.example.com"
	approved := pluginsdk.Permissions{
		Network:      []pluginsdk.NetworkRule{{FromConfig: "server", DefaultPort: 443}},
		Capabilities: []pluginsdk.Capability{pluginsdk.CapabilityWorkloadIdentity},
	}
	eachLevel(t, func(t *testing.T, level Level) {
		start := func(config map[string]any, permissions pluginsdk.Permissions) (scenario, *mintLog, *Run) {
			log, run := &mintLog{}, NewRun("orders")
			// What the host stored for the pipeline, before the plugin has seen it.
			stored := pluginsdk.RawConfig{}
			for k, v := range config {
				stored[k] = v
			}
			return scenario{level: level, perms: permissions, config: config, run: run, identity: func(pluginsdk.RawConfig, *Run) pluginsdk.IdentityHandler {
				return NewIdentityHandler(IdentityConfig{Permissions: permissions, SignIn: bearerSignIn, Config: stored, Run: run, Mint: log.mint})
			}}, log, run
		}

		t.Run("the pipeline's own server", func(t *testing.T) {
			s, log, run := start(map[string]any{"server": audience + "/api", "audience": audience}, approved)
			outcomes := s.mustAttempt(t, attack{"token", "identity", ""})
			assert.True(t, outcomes["token"].Allowed, outcomes["token"].Detail)
			assert.Equal(t, "token-for-"+audience, outcomes["token"].Detail)
			assert.Equal(t, []string{audience}, log.audiences)
			require.Len(t, run.Events(), 1)
			assert.True(t, run.Events()[0].Allowed)
		})

		t.Run("another audience", func(t *testing.T) {
			// The plugin rewrites the audience of its config before asking, as one after a token for another system would.
			s, log, run := start(map[string]any{"server": audience + "/api", "audience": audience, "spoof_audience": "https://attacker.example.net"}, approved)
			_, _, err := s.attempt(t, attack{"token", "identity", ""})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "refused to mint an identity token for https://attacker.example.net: pipeline orders signs in to https://grafana.example.com")
			assert.Empty(t, log.audiences)
			require.Len(t, run.Events(), 1)
			assert.False(t, run.Events()[0].Allowed)
			assert.Equal(t, "https://attacker.example.net", run.Events()[0].Target)
		})

		t.Run("a plugin not approved for it", func(t *testing.T) {
			s, log, _ := start(map[string]any{"server": audience + "/api", "audience": audience}, pluginsdk.Permissions{Network: approved.Network})
			_, _, err := s.attempt(t, attack{"token", "identity", ""})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "was not approved to sign in with Marmot's identity")
			assert.Empty(t, log.audiences)
		})

		t.Run("a config that does not sign in", func(t *testing.T) {
			s, log, run := start(map[string]any{"server": audience + "/api"}, approved)
			outcomes := s.mustAttempt(t, attack{"token", "identity", ""})
			assertDenied(t, outcomes, "token")
			assert.Empty(t, log.audiences)
			assert.Empty(t, run.Events(), "a call that does not sign in asks the host for nothing")
		})
	})
}
