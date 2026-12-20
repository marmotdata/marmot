package pulsar

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOAuth2ClientCredentials signs in the way StreamNative Cloud expects: the token endpoint comes from the issuer's OpenID configuration and the audience goes in the token request.
func TestOAuth2ClientCredentials(t *testing.T) {
	var tokenRequests int
	var issuer *httptest.Server
	issuer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer.URL + "/", "token_endpoint": issuer.URL + "/oauth/token"})
		case "/oauth/token":
			tokenRequests++
			require.NoError(t, r.ParseForm())
			assert.Equal(t, "client_credentials", r.PostForm.Get("grant_type"))
			assert.Equal(t, "svc-marmot", r.PostForm.Get("client_id"))
			assert.Equal(t, "s3cret", r.PostForm.Get("client_secret"))
			assert.Equal(t, "urn:sn:pulsar:org:instance", r.PostForm.Get("audience"))
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "issued-token", "token_type": "Bearer", "expires_in": 3600})
		default:
			http.NotFound(w, r)
		}
	}))
	defer issuer.Close()

	f := newFake(t)
	f.seed()
	f.token = "issued-token"
	srv := f.serve()
	_, err := f.source().Discover(context.Background(), f.config(srv, map[string]any{
		"oauth2_issuer_url":    issuer.URL + "/",
		"oauth2_client_id":     "svc-marmot",
		"oauth2_client_secret": "s3cret",
		"oauth2_audience":      "urn:sn:pulsar:org:instance",
	}))
	require.NoError(t, err)
	assert.Equal(t, 1, tokenRequests, "the token is reused for the whole run")
}

func TestOAuth2IssuerWithoutTokenEndpoint(t *testing.T) {
	issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	}))
	defer issuer.Close()
	f := newFake(t)
	f.seed()
	srv := f.serve()
	_, err := f.source().Discover(context.Background(), f.config(srv, map[string]any{
		"oauth2_issuer_url": issuer.URL, "oauth2_client_id": "a", "oauth2_client_secret": "b",
	}))
	require.ErrorContains(t, err, "token_endpoint")
}

func TestUserAgentCarriesOrigin(t *testing.T) {
	var agent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		agent = r.Header.Get("User-Agent")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()
	c := newClient(context.Background(), http.DefaultClient, &Config{AdminURL: srv.URL}, "task_run:42")
	_, err := c.listTenants(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "marmot-plugin-pulsar (origin task_run:42)", agent)
}
