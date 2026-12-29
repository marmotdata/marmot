package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	coreauth "github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/pkg/config"
)

type namedProvider struct {
	coreauth.OAuthProvider
	kind string
}

func (p namedProvider) Type() string { return p.kind }

// Seen in use: the button said "Continue with single sign-on" though the provider had a name.
func TestAProviderIsCalledWhatItsConfigurationSays(t *testing.T) {
	answer := func(name string, kinds ...string) map[string]any {
		cfg := &config.Config{}
		cfg.Auth.GenericOIDC = &config.OAuthProviderConfig{Name: name}
		manager := coreauth.NewOAuthManager()
		for _, kind := range kinds {
			manager.RegisterProvider(namedProvider{kind: kind})
		}
		w := httptest.NewRecorder()
		NewHandler(nil, manager, nil, cfg, nil).getAuthConfig(w, httptest.NewRequest(http.MethodGet, "/auth-providers", nil))
		var got map[string]any
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		return got
	}

	got := answer(" Pocket ID ", "generic_oidc")
	assert.Equal(t, []any{"generic_oidc"}, got["enabled_providers"], "what older clients read")
	assert.Equal(t, map[string]any{"generic_oidc": "Pocket ID"}, got["provider_names"])

	assert.NotContains(t, answer("", "generic_oidc"), "provider_names", "nobody named it")
	assert.NotContains(t, answer("Pocket ID", "github"), "provider_names", "people cannot sign in with it")
}
