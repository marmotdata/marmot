package grafana

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The audience setting signs in with Marmot's identity: the plugin sends
// the token the host minted for the call, from the file the SDK names, as
// a bearer token Grafana's JWT sign-in verifies.
func TestDiscover_SendsMarmotsIdentityToken(t *testing.T) {
	server := seeded().start(t)
	path := filepath.Join(t.TempDir(), "token")
	writeTokenFile(t, path, fakeToken)
	ctx := pluginsdk.WithIdentityTokenFile(t.Context(), path)

	config := pluginsdk.RawConfig{"host": server.URL, "audience": "marmot"}
	require.True(t, pluginsdk.Federated(config), "the host mints for a config with an audience")
	result, err := (&Source{}).Discover(ctx, config)
	require.NoError(t, err)
	assert.NotEmpty(t, result.Assets)
}

// The host rewrites the token while a call runs, so each request reads it
// afresh, and a tool call uses it as discovery does.
func TestTools_SendMarmotsIdentityTokenReadOnEveryRequest(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "token")
	writeTokenFile(t, path, "eyJ.first.sig")
	ctx := pluginsdk.WithIdentityTokenFile(t.Context(), path)

	config, err := loadConfig(pluginsdk.RawConfig{"host": server.URL, "audience": "marmot"})
	require.NoError(t, err)
	r, err := (&Source{}).newReader(ctx, config, "task:t1")
	require.NoError(t, err)

	var out json.RawMessage
	require.NoError(t, r.client.get(ctx, "/api/datasources", nil, &out))
	writeTokenFile(t, path, "eyJ.second.sig")
	require.NoError(t, r.client.get(ctx, "/api/datasources", nil, &out))
	assert.Equal(t, []string{"Bearer eyJ.first.sig", "Bearer eyJ.second.sig"}, seen)
}

// Validate binds the audience to Grafana's origin whatever the config says,
// so a source pointed at another server asks for a token only that server
// accepts.
func TestValidate_BindsTheAudienceToGrafanasOrigin(t *testing.T) {
	validated, err := (&Source{}).Validate(pluginsdk.RawConfig{"host": "https://Grafana.example.com/", "audience": "https://ours.example.com"})
	require.NoError(t, err)
	assert.Equal(t, "https://grafana.example.com", pluginsdk.Audience(validated))
}

// A call that reaches the plugin without a token is refused before any
// request, rather than sent to Grafana unauthenticated.
func TestMarmotsIdentity_RefusedWithoutAToken(t *testing.T) {
	config, err := loadConfig(pluginsdk.RawConfig{"host": "https://grafana.example.com", "audience": "marmot"})
	require.NoError(t, err)
	_, err = newConfigClient(t.Context(), config)
	require.ErrorIs(t, err, pluginsdk.ErrNoIdentityToken)

	_, err = (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": "https://grafana.example.com", "audience": "marmot"})
	require.ErrorIs(t, err, pluginsdk.ErrNoIdentityToken)
}

func TestMeta_AudienceIsSetByTheHost(t *testing.T) {
	for _, field := range Meta().ConfigSpec {
		if field.Name == "audience" {
			assert.True(t, field.Hidden, "the host sets it when Marmot's identity is chosen")
			return
		}
	}
	t.Fatal("audience missing from the config spec")
}

// A source saved while "Marmot's identity" meant the projected Kubernetes
// token the server pointed it at holds that path in token_file. It keeps
// meaning that file: it is never moved to Marmot's issuer behind the
// owner's back, which would change what Grafana is asked to trust.
func TestValidate_LegacyTokenFileStaysATokenFile(t *testing.T) {
	legacy := pluginsdk.RawConfig{"host": "https://grafana.example.com", "token_file": "/var/run/secrets/grafana/token"}
	validated, err := (&Source{}).Validate(legacy)
	require.NoError(t, err)
	assert.False(t, pluginsdk.Federated(validated))
	assert.Equal(t, "/var/run/secrets/grafana/token", validated["token_file"])
}
