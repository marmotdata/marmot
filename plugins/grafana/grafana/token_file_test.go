package grafana

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeTokenFile(t *testing.T, path, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// A token file stands in for api_key, as a projected Kubernetes service
// account token does with Grafana's JWT authentication.
func TestDiscover_WithATokenFile(t *testing.T) {
	server := seeded().start(t)
	path := filepath.Join(t.TempDir(), "token")
	writeTokenFile(t, path, fakeToken+"\n")

	result, err := (&Source{}).Discover(t.Context(), pluginsdk.RawConfig{"host": server.URL, "token_file": path})
	require.NoError(t, err)
	assert.NotEmpty(t, result.Assets)
}

// The file is read on every request, so a rotated token is used at once.
func TestTokenFile_IsReadOnEveryRequest(t *testing.T) {
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "token")
	writeTokenFile(t, path, "eyJ.first.sig\n")

	config, err := loadConfig(pluginsdk.RawConfig{"host": server.URL, "token_file": path})
	require.NoError(t, err)
	c, err := newConfigClient(t.Context(), config)
	require.NoError(t, err)

	var out map[string]any
	require.NoError(t, c.get(t.Context(), "/api/health", nil, &out))
	writeTokenFile(t, path, "eyJ.second.sig")
	_, err = c.getLimited(t.Context(), "/api/health", nil, 1024, &out)
	require.NoError(t, err)
	assert.Equal(t, []string{"Bearer eyJ.first.sig", "Bearer eyJ.second.sig"}, seen)
}

func TestTokenFile_Errors(t *testing.T) {
	dir := t.TempDir()
	for name, tc := range map[string]struct {
		content *string
		want    string
	}{
		"missing":   {nil, "reading token_file"},
		"empty":     {ptr("  \n"), "token_file is empty"},
		"two lines": {ptr("secret-one\nsecret-two"), "more than one line"},
	} {
		path := filepath.Join(dir, name)
		if tc.content != nil {
			writeTokenFile(t, path, *tc.content)
		}
		c, err := newConfigClient(t.Context(), &Config{Host: "https://g.example.com", TokenFile: path, VerifySSL: true})
		require.NoError(t, err)
		req, _ := http.NewRequest(http.MethodGet, "https://g.example.com/api/health", nil)
		err = c.setHeaders(req)
		require.ErrorContains(t, err, tc.want, name)
		assert.NotContains(t, err.Error(), "secret-", "%s: errors never quote the file", name)
		assert.Empty(t, req.Header.Get("Authorization"), name)
	}
}

func ptr(s string) *string { return &s }

func TestValidate_APIKeyAndTokenFileAreMutuallyExclusive(t *testing.T) {
	_, err := (&Source{}).Validate(pluginsdk.RawConfig{
		"host": "https://grafana.example.com", "api_key": "glsa_x", "token_file": "/var/run/secrets/grafana/token",
	})
	require.ErrorContains(t, err, "mutually exclusive")

	_, err = (&Source{}).Validate(pluginsdk.RawConfig{
		"host": "https://grafana.example.com", "api_key": "glsa_x", "audience": "marmot",
	})
	require.ErrorContains(t, err, "mutually exclusive")

	_, err = (&Source{}).Validate(pluginsdk.RawConfig{"host": "https://grafana.example.com"})
	require.ErrorContains(t, err, "api_key, token_file or audience is required")

	_, err = (&Source{}).Validate(pluginsdk.RawConfig{"host": "https://grafana.example.com", "token_file": "/var/run/secrets/grafana/token"})
	require.NoError(t, err, "the file is read when a request is made, not at validation")
}

func TestMeta_OffersMarmotsIdentityAServiceAccountTokenOrATokenFile(t *testing.T) {
	methods := Meta().SignIn
	require.Len(t, methods, 3)
	assert.Equal(t, pluginsdk.SignInIdentityMarmot, methods[0].Identity, "Marmot's own identity comes first: it works wherever Marmot runs")
	require.NotNil(t, methods[0].Federation)
	assert.Equal(t, pluginsdk.FederationBearer, methods[0].Federation.Kind)
	assert.Equal(t, "host", methods[0].Federation.AudienceFrom, "the token is bound to the Grafana it is sent to")
	assert.Equal(t, []string{"api_key"}, methods[1].Required)
	assert.Equal(t, []string{"token_file"}, methods[2].Required)
	require.NoError(t, pluginsdk.ValidateSignIn(methods, Meta().ConfigSpec))
}
