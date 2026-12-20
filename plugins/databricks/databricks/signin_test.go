package databricks

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/plugintest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// With Marmot's identity the workspace swaps the pipeline's identity token for its own at /oidc/v1/token, and every request carries that token.
func TestDiscoverSignsInWithMarmotsIdentity(t *testing.T) {
	issuer := plugintest.NewIssuer(t)
	f := newFake(t)
	f.remove("oauth token")
	var exchanges []url.Values
	f.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != tokenPath {
			f.serve(w, r)
			return
		}
		_ = r.ParseForm()
		exchanges = append(exchanges, r.PostForm)
		if _, err := issuer.Verify(r.PostForm.Get("subject_token"), "https://"+r.Host); err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "e2e-oauth-token", "token_type": "Bearer", "expires_in": 3600})
	})

	raw := pluginsdk.RawConfig{"host": f.server.URL + "/", "audience": "marmot", "client_id": "sp-application-id", "lineage_source": "none", "zone": "e2e"}
	s := f.source()
	out, err := s.Validate(raw)
	require.NoError(t, err)
	require.Equal(t, f.server.URL, pluginsdk.Audience(out), "the token is bound to the workspace")

	ctx := issuer.Context(t, context.Background(), "pipeline:lakehouse", f.server.URL)
	result, err := s.Discover(ctx, out)
	require.NoError(t, err)
	assert.Len(t, result.Assets, 13)
	f.checkMatched(t)
	require.Len(t, exchanges, 1, "one exchange serves the whole run")
	assert.Equal(t, "sp-application-id", exchanges[0].Get("client_id"))
	assert.Equal(t, "all-apis", exchanges[0].Get("scope"))
}

func TestValidateRefusesATokenWithMarmotsIdentity(t *testing.T) {
	_, err := (&Source{}).Validate(pluginsdk.RawConfig{"host": "https://adb-1.azuredatabricks.net", "audience": "marmot", "token": "dapi"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "needs no token")
}
