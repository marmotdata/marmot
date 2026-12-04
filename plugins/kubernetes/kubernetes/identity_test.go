package kubernetes

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Marmot's identity comes first, as a bearer token bound to the API
// server it is sent to, and every method names settings that exist.
func TestMeta_OffersMarmotsIdentityFirst(t *testing.T) {
	methods := Meta().SignIn
	require.Len(t, methods, 4)
	assert.Equal(t, pluginsdk.SignInIdentityMarmot, methods[0].Identity)
	assert.Equal(t, pluginsdk.FederationBearer, methods[0].Federation.Kind)
	assert.Equal(t, "host", methods[0].Federation.AudienceFrom)
	assert.Equal(t, pluginsdk.SignInIdentityKubernetes, methods[1].Identity)
	// The cluster's service account is recommended where the host runs in a
	// cluster, and Marmot's identity everywhere else.
	assert.Equal(t, 1, methods[1].Recommended)
	assert.Equal(t, 2, methods[0].Recommended)
	assert.Zero(t, methods[2].Recommended+methods[3].Recommended)
	require.NoError(t, pluginsdk.ValidateSignIn(methods, Meta().ConfigSpec))
}

// The audience is the API server's origin whatever the config says, and
// Marmot's identity needs a host and no token.
func TestValidate_BindsTheAudienceToTheAPIServer(t *testing.T) {
	validated, err := (&Source{}).Validate(pluginsdk.RawConfig{"host": "https://API.prod.example.com:6443", "audience": "marmot"})
	require.NoError(t, err)
	assert.Equal(t, "https://api.prod.example.com:6443", pluginsdk.Audience(validated))

	_, err = (&Source{}).Validate(pluginsdk.RawConfig{"audience": "marmot"})
	var verrs pluginsdk.ValidationErrors
	require.ErrorAs(t, err, &verrs)
	assert.Equal(t, "host", verrs.Errors[0].Field)
	assert.Contains(t, verrs.Errors[0].Message, "host is required")
	_, err = (&Source{}).Validate(pluginsdk.RawConfig{"host": "https://api.example.com", "token": "t", "audience": "marmot"})
	require.ErrorContains(t, err, "separate authentication methods")
}

// The client reads the token from the file the host keeps fresh; a call
// that carries none is refused before any request.
func TestMarmotsIdentity_ReadsTheHostsTokenFile(t *testing.T) {
	config := &Config{Host: "https://api.example.com"}
	config.Audience = "https://api.example.com"
	require.ErrorIs(t, config.attachIdentity(t.Context()), pluginsdk.ErrNoIdentityToken)

	require.NoError(t, config.attachIdentity(pluginsdk.WithIdentityTokenFile(t.Context(), "/tmp/marmot-identity/token")))
	rc, err := buildRestConfig(config)
	require.NoError(t, err)
	assert.Equal(t, "/tmp/marmot-identity/token", rc.BearerTokenFile)
	assert.Empty(t, rc.BearerToken)

	_, err = (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": "https://api.example.com", "audience": "https://api.example.com"})
	require.ErrorIs(t, err, pluginsdk.ErrNoIdentityToken)
}

// A pipeline saved before Marmot's identity was a way in, signing in as the
// service account of the cluster Marmot runs in, has no sign-in setting at
// all. It still means that cluster's service account: it never federates
// and never waits for a token from Marmot's issuer.
func TestValidate_LegacyInClusterConfigStaysInCluster(t *testing.T) {
	legacy := pluginsdk.RawConfig{"include_namespaces": []any{"flux-system"}}
	validated, err := (&Source{}).Validate(legacy)
	require.NoError(t, err)
	assert.False(t, pluginsdk.Federated(validated))

	config, err := pluginsdk.UnmarshalConfig[Config](validated)
	require.NoError(t, err)
	require.NoError(t, config.attachIdentity(t.Context()))
	assert.Empty(t, config.identityTokenFile)
	assert.Empty(t, config.Host)
}
