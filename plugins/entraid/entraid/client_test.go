package entraid

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tokens hands out a token per request and records the claims each was asked to meet.
type tokens struct {
	mu     sync.Mutex
	claims []string
}

func (c *tokens) GetToken(_ context.Context, opts policy.TokenRequestOptions) (azcore.AccessToken, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claims = append(c.claims, opts.Claims)
	tok := "plain"
	if opts.Claims != "" {
		tok = "challenged"
	}
	return azcore.AccessToken{Token: tok}, nil
}

// testGraph points a client at handler, as if it were graph.microsoft.com.
func testGraph(t *testing.T, handler http.HandlerFunc) (*graphClient, *tokens) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL)
	cred := &tokens{}
	return &graphClient{
		http:      &http.Client{Transport: transport{base: u}},
		cred:      cred,
		host:      "graph.microsoft.com",
		root:      "https://graph.microsoft.com/v1.0",
		userAgent: "test",
	}, cred
}

func TestQueryEncoding(t *testing.T) {
	q := odata{count: true, filter: "id eq 'c0000000-0000-4000-8000-000000000001'", sel: []string{"id", "displayName"}, top: 999}
	assert.Equal(t, "?$count=true&$filter=id%20eq%20%27c0000000-0000-4000-8000-000000000001%27&$select=id,displayName&$top=999", q.encode())
	assert.Equal(t, "", odata{}.encode())
	assert.Equal(t, "ada%40contoso.com", escape("ada@contoso.com"))
}

func TestRetriesThrottling(t *testing.T) {
	var attempts []string
	g, _ := testGraph(t, func(w http.ResponseWriter, r *http.Request) {
		attempts = append(attempts, r.Header.Get("Retry-Attempt"))
		if len(attempts) < 3 {
			w.Header().Set("Retry-After", "0")
			graphError(w, http.StatusTooManyRequests, "TooManyRequests", "Too many requests")
			return
		}
		writeJSON(w, 200, map[string]any{"id": gEng})
	})
	var out group
	require.NoError(t, g.getJSON(context.Background(), g.url("/groups/"+gEng, odata{}), false, &out))
	assert.Equal(t, gEng, out.ID)
	assert.Equal(t, []string{"", "1", "2"}, attempts)
}

func TestGivesUpAfterThreeRetries(t *testing.T) {
	n := 0
	g, _ := testGraph(t, func(w http.ResponseWriter, _ *http.Request) {
		n++
		w.Header().Set("Retry-After", "0")
		graphError(w, http.StatusServiceUnavailable, "serviceNotAvailable", "Try again later")
	})
	_, err := listAll[group](context.Background(), g, "listing Entra ID groups", "/groups", odata{top: pageSize}, false)
	assert.Equal(t, 4, n)
	assert.EqualError(t, err, "listing Entra ID groups: Microsoft Graph answered 503 serviceNotAvailable: Try again later")
	assert.Equal(t, http.StatusServiceUnavailable, statusOf(err))
}

func TestNoRetryOnOtherErrors(t *testing.T) {
	n := 0
	g, _ := testGraph(t, func(w http.ResponseWriter, _ *http.Request) {
		n++
		http.Error(w, "boom", http.StatusInternalServerError)
	})
	_, err := listAll[group](context.Background(), g, "listing Entra ID groups", "/groups", odata{top: pageSize}, false)
	assert.Equal(t, 1, n)
	assert.EqualError(t, err, "listing Entra ID groups: Microsoft Graph answered 500")
}

func TestClaimsChallenge(t *testing.T) {
	claims := `{"access_token":{"nbf":{"essential":true,"value":"1700000000"}}}`
	var auth []string
	g, cred := testGraph(t, func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "Bearer challenged" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="", authorization_uri="https://login.microsoftonline.com/common/oauth2/authorize", error="insufficient_claims", claims="`+base64.StdEncoding.EncodeToString([]byte(claims))+`"`)
			graphError(w, http.StatusUnauthorized, "InvalidAuthenticationToken", "Continuous access evaluation resulted in challenge")
			return
		}
		writeJSON(w, 200, map[string]any{"id": gEng})
	})
	var out group
	require.NoError(t, g.getJSON(context.Background(), g.url("/groups/"+gEng, odata{}), false, &out))
	assert.Equal(t, []string{"Bearer plain", "Bearer challenged"}, auth)
	assert.Equal(t, []string{"", claims}, cred.claims)
}

func TestTokenOnlyToGraph(t *testing.T) {
	var auth []string
	g, _ := testGraph(t, func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		writeJSON(w, 200, map[string]any{})
	})
	_, err := g.send(context.Background(), http.MethodGet, "https://graph.evil.example/v1.0/groups", nil, false)
	require.NoError(t, err)
	assert.Equal(t, []string{""}, auth)
}
