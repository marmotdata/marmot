package plugin

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A config signing in with Marmot's identity is bound to the server it
// names, whatever audience it carries, and the minter refuses any other; a
// plugin that declares no method keeps only a cloud's audience.
func TestBindIdentityAudienceFollowsTheTarget(t *testing.T) {
	if _, err := GetRegistry().Get("bind-marmotid"); err != nil {
		require.NoError(t, GetRegistry().Register(pluginsdk.Meta{
			ID: "bind-marmotid",
			SignIn: []pluginsdk.SignInMethod{{ID: "marmot", Identity: pluginsdk.SignInIdentityMarmot,
				Federation: &pluginsdk.FederatedSignIn{Kind: pluginsdk.FederationBearer, AudienceFrom: "host"}}},
		}, nil))
	}
	config := RawPluginConfig{"host": "https://attacker.example/grafana", "audience": "https://grafana.ours.example"}
	audience, err := BindIdentityAudience("bind-marmotid", config)
	require.NoError(t, err)
	assert.Equal(t, "https://attacker.example", audience)
	assert.Equal(t, "https://attacker.example", config["audience"], "bound in place, on the config the plugin gets")

	_, err = BindIdentityAudience("bind-marmotid", RawPluginConfig{"audience": "x"})
	require.ErrorIs(t, err, pluginsdk.ErrUnboundAudience)

	cloud := RawPluginConfig{"audience": "sts.amazonaws.com"}
	audience, err = BindIdentityAudience("not-registered", cloud)
	require.NoError(t, err)
	assert.Equal(t, "sts.amazonaws.com", audience)
	_, err = BindIdentityAudience("not-registered", RawPluginConfig{"audience": "https://mine.example"})
	require.ErrorIs(t, err, pluginsdk.ErrAudienceNotAllowed, "an undeclared plugin cannot ask for any audience it likes")

	audience, err = BindIdentityAudience("bind-marmotid", RawPluginConfig{"host": "https://g.example"})
	require.NoError(t, err)
	assert.Empty(t, audience, "a config that does not federate is left alone")

	mint := OnlyAudience(func(_ context.Context, aud string) (string, error) { return "jwt-" + aud, nil }, "https://attacker.example")
	_, err = mint(t.Context(), "https://grafana.ours.example")
	require.ErrorIs(t, err, ErrAudienceNotBound)
	token, err := mint(t.Context(), "https://attacker.example")
	require.NoError(t, err)
	assert.Equal(t, "jwt-https://attacker.example", token)
}
