package unitycatalog

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSignInMethodsAreValid(t *testing.T) {
	meta := Meta()
	require.NoError(t, pluginsdk.ValidateSignIn(meta.SignIn, meta.ConfigSpec))
}

// A workspace swaps the pipeline's identity token for its own token at
// /oidc/v1/token, and discovery sends that token on every request.
func TestDiscoverSignsInWithMarmotsIdentity(t *testing.T) {
	issuer := plugintest.NewIssuer(t)
	world := sampleWorld()
	catalog, err := url.Parse(world.start(t).URL)
	require.NoError(t, err)

	var exchanges []url.Values
	proxy := httputil.NewSingleHostReverseProxy(catalog)
	workspace := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != databricksTokenPath {
			proxy.ServeHTTP(w, r)
			return
		}
		_ = r.ParseForm()
		exchanges = append(exchanges, r.PostForm)
		if _, err := issuer.Verify(r.PostForm.Get("subject_token"), "http://"+r.Host); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "databricks-token", "token_type": "Bearer", "expires_in": 3600})
	}))
	defer workspace.Close()

	raw := pluginsdk.RawConfig{"host": workspace.URL + "/", "audience": "marmot", "client_id": "sp-application-id"}
	source := &Source{}
	out, err := source.Validate(raw)
	require.NoError(t, err)
	require.Equal(t, workspace.URL, pluginsdk.Audience(out), "the token is bound to the workspace")

	ctx := issuer.Context(t, context.Background(), "pipeline:lakehouse", workspace.URL)
	result, err := source.Discover(ctx, out)
	require.NoError(t, err)
	assert.NotEmpty(t, result.Assets)

	require.Len(t, exchanges, 1, "one exchange serves the whole run")
	assert.Equal(t, "sp-application-id", exchanges[0].Get("client_id"))
	assert.Equal(t, "all-apis", exchanges[0].Get("scope"))
	require.NotEmpty(t, world.requests)
	for _, r := range world.requests {
		assert.Equal(t, "Bearer databricks-token", r.Header.Get("Authorization"))
	}
}

func TestValidateRefusesATokenWithMarmotsIdentity(t *testing.T) {
	_, err := (&Source{}).Validate(pluginsdk.RawConfig{"host": "https://adb-1.azuredatabricks.net", "audience": "marmot", "token": "dapi"})
	require.Error(t, err)
	assert.True(t, strings.Contains(err.Error(), "needs no token"), err.Error())
}
