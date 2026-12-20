package weaviate

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWatchFiresOnTransitions(t *testing.T) {
	f := newFake(t)
	f.seed()
	c := newClient(&http.Client{}, f.srv.URL, auth{})
	w := newWatch(c, map[string]any{})
	var got []pluginsdk.TriggerEvent
	emit := func(ev pluginsdk.TriggerEvent) error { got = append(got, ev); return nil }
	ctx, now := context.Background(), time.Unix(0, 0)

	require.NoError(t, w.poll(ctx, now, emit))
	// A cold tenant's shard is UNAVAILABLE, which is not a problem.
	assert.Empty(t, got)

	f.shards["Author"][0].Status = "READONLY"
	f.nodes[0].Status = "UNHEALTHY"
	require.NoError(t, w.poll(ctx, now, emit))
	require.Len(t, got, 2)
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindNode, Name: "node1"}, got[0].Target)
	assert.Equal(t, conditionNodeUnhealthy, got[0].Facts["condition"])
	assert.Equal(t, pluginsdk.TriggerTarget{Kind: kindShard, Namespace: "Author", Name: "s1"}, got[1].Target)

	// Still read-only: no second event.
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, got, 2)

	// Cleared, then read-only again: fires again.
	f.shards["Author"][0].Status = "READY"
	f.nodes[0].Status = "HEALTHY"
	require.NoError(t, w.poll(ctx, now, emit))
	f.shards["Author"][0].Status = "READONLY"
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, got, 3)

	// A poll that fails part way clears nothing.
	f.fail["/schema/Author/shards"] = http.StatusForbidden
	require.Error(t, w.poll(ctx, now, emit))
	delete(f.fail, "/schema/Author/shards")
	require.NoError(t, w.poll(ctx, now, emit))
	assert.Len(t, got, 3)
}

func TestWatchParams(t *testing.T) {
	f := newFake(t)
	f.seed()
	f.shards["Author"][0].Status = "READONLY"
	f.shards["Article"][0].Status = "READONLY"
	f.nodes[0].Status = "UNHEALTHY"
	c := newClient(&http.Client{}, f.srv.URL, auth{})
	w := newWatch(c, map[string]any{"collections": []string{"article"}, "conditions": []string{conditionShardReadOnly}})
	var got []pluginsdk.TriggerEvent
	require.NoError(t, w.poll(context.Background(), time.Unix(0, 0), func(ev pluginsdk.TriggerEvent) error { got = append(got, ev); return nil }))
	require.Len(t, got, 1)
	assert.Equal(t, "Article", got[0].Target.Namespace)
}

// TestOIDCClientCredentials signs in through Weaviate's OIDC discovery document, the issuer's, and its token endpoint.
func TestOIDCClientCredentials(t *testing.T) {
	var issuer *httptest.Server
	issuer = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			writeJSON(w, 200, map[string]any{"token_endpoint": issuer.URL + "/token"})
		case "/token":
			require.NoError(t, r.ParseForm())
			id, secret, _ := r.BasicAuth()
			if id == "" {
				id, secret = r.Form.Get("client_id"), r.Form.Get("client_secret")
			}
			assert.Equal(t, "client_credentials", r.Form.Get("grant_type"))
			assert.Equal(t, "openid offline_access", r.Form.Get("scope"))
			if id != "marmot" || secret != "s3cret" {
				w.WriteHeader(401)
				return
			}
			writeJSON(w, 200, map[string]any{"access_token": "tok-1", "token_type": "Bearer", "expires_in": 3600})
		}
	}))
	t.Cleanup(issuer.Close)

	f := newFake(t)
	f.seed()
	f.apiKey = "tok-1"
	inner := f.srv.Config.Handler
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/.well-known/openid-configuration" {
			_ = json.NewEncoder(w).Encode(map[string]any{"href": issuer.URL + "/.well-known/openid-configuration", "clientId": "marmot", "scopes": []string{"openid", "offline_access"}})
			return
		}
		inner.ServeHTTP(w, r)
	})

	res, err := (&Source{}).Discover(context.Background(), f.config(map[string]any{"oidc_client_id": "marmot", "oidc_client_secret": "s3cret"}))
	require.NoError(t, err)
	assert.Len(t, res.Assets, 4)

	_, err = (&Source{}).Discover(context.Background(), f.config(map[string]any{"oidc_client_id": "marmot", "oidc_client_secret": "wrong"}))
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "wrong")
}
