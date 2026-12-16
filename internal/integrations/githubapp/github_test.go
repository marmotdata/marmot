package githubapp

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestGitHub(t *testing.T, h http.Handler) (*githubClient, *rsa.PrivateKey) {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	c, err := newGitHubClient(srv.URL, srv.URL, "4242", "Iv1.client", "client-secret", key)
	require.NoError(t, err)
	return c, key
}

func TestMintSendsScopedRequestAsApp(t *testing.T) {
	var gotAuth string
	var gotBody map[string]any
	c, key := newTestGitHub(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/app/installations/77/access_tokens", r.URL.Path)
		gotAuth = r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.WriteHeader(201)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_x","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	}))
	tok, err := c.mint(context.Background(), 77, []int64{3, 1}, readPermissions)
	require.NoError(t, err)
	assert.Equal(t, "ghs_x", tok.Token)
	assert.Equal(t, []any{float64(3), float64(1)}, gotBody["repository_ids"])
	assert.Equal(t, map[string]any{"metadata": "read", "contents": "read", "pull_requests": "read", "issues": "read"}, gotBody["permissions"])

	raw, ok := strings.CutPrefix(gotAuth, "Bearer ")
	require.True(t, ok)
	parsed, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256})
	require.NoError(t, err)
	var claims jwt.Claims
	require.NoError(t, parsed.Claims(key.Public(), &claims))
	assert.Equal(t, "4242", claims.Issuer)
	assert.LessOrEqual(t, claims.Expiry.Time().Sub(time.Now()), 10*time.Minute, "GitHub refuses App JWTs over ten minutes")

	_, err = c.mint(context.Background(), 77, nil, readPermissions)
	assert.Error(t, err, "a token for every repository is never asked for")
}

func TestMintErrorKeepsStatusNotBody(t *testing.T) {
	c, _ := newTestGitHub(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"message":"secret-ish detail"}`))
	}))
	_, err := c.mint(context.Background(), 1, []int64{1}, readPermissions)
	var ae *apiError
	require.ErrorAs(t, err, &ae)
	assert.Equal(t, 404, ae.Status)
	assert.NotContains(t, err.Error(), "secret-ish")
}

func TestRedirectsAreNotFollowed(t *testing.T) {
	followed := false
	mux := http.NewServeMux()
	mux.HandleFunc("/app/installations/1/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/elsewhere", func(http.ResponseWriter, *http.Request) { followed = true })
	c, _ := newTestGitHub(t, mux)
	_, err := c.mint(context.Background(), 1, []int64{1}, readPermissions)
	assert.Error(t, err)
	assert.False(t, followed, "the App JWT must not follow a redirect")
}

func TestExchangeSendsPKCE(t *testing.T) {
	c, _ := newTestGitHub(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, r.ParseForm())
		assert.Equal(t, "/login/oauth/access_token", r.URL.Path)
		assert.Equal(t, "verifier", r.PostForm.Get("code_verifier"))
		assert.Equal(t, "client-secret", r.PostForm.Get("client_secret"))
		if r.PostForm.Get("code") != "good" {
			_, _ = w.Write([]byte(`{"error":"bad_verification_code","error_description":"<b>x</b>"}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"ghu_user","token_type":"bearer"}`))
	}))
	tok, err := c.exchange(context.Background(), "good", "verifier", "https://b/callback")
	require.NoError(t, err)
	assert.Equal(t, "ghu_user", tok)

	_, err = c.exchange(context.Background(), "bad", "verifier", "https://b/callback")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bad_verification_code")
	assert.NotContains(t, err.Error(), "<b>")
}

func TestUserInstallationsKeepsOnlyReachableRepos(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/user/installations", func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "Bearer ghu_user", r.Header.Get("Authorization"))
		_, _ = w.Write([]byte(`{"total_count":3,"installations":[
			{"id":1,"app_id":4242,"account":{"login":"acme","type":"Organization"}},
			{"id":2,"app_id":9999,"account":{"login":"other-app","type":"Organization"}},
			{"id":3,"app_id":4242,"account":{"login":"huge","type":"Organization"}}]}`))
	})
	mux.HandleFunc("/user/installations/1/repositories", func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var repos []string
		for i := 0; i < perPage; i++ {
			id := (page-1)*perPage + i + 1
			if id > 150 {
				break
			}
			pull := id != 5
			repos = append(repos, fmt.Sprintf(`{"id":%d,"full_name":"acme/r%d","permissions":{"pull":%t,"push":%t}}`, id, id, pull, id%2 == 0))
		}
		_, _ = fmt.Fprintf(w, `{"total_count":150,"repositories":[%s]}`, strings.Join(repos, ","))
	})
	mux.HandleFunc("/user/installations/3/repositories", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"total_count":501,"repositories":[]}`))
	})
	mux.HandleFunc("/user/installations/2/repositories", func(w http.ResponseWriter, r *http.Request) {
		t.Error("an installation of another App must not be read")
	})
	c, _ := newTestGitHub(t, mux)
	got, err := c.userInstallations(context.Background(), "ghu_user")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, int64(1), got[0].ID)
	assert.Len(t, got[0].Repos, 149, "repository 5 cannot be pulled by the user and is dropped")
	push := 0
	for _, r := range got[0].Repos {
		if r.Push {
			push++
		}
	}
	assert.Equal(t, 75, push)
	assert.True(t, got[1].TooMany)
	assert.Empty(t, got[1].Repos)
}

func TestInstallationReadsAcceptedPermissionsAsApp(t *testing.T) {
	c, _ := newTestGitHub(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/app/installations/77", r.URL.Path)
		assert.True(t, strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "))
		_, _ = w.Write([]byte(`{"id":77,"html_url":"https://github.com/organizations/acme/settings/installations/77","account":{"login":"acme","type":"Organization"},"permissions":{"contents":"read","metadata":"read"}}`))
	}))
	inst, err := c.installation(context.Background(), 77)
	require.NoError(t, err)
	assert.Equal(t, "acme", inst.Account.Login)
	assert.Equal(t, "https://github.com/organizations/acme/settings/installations/77", inst.HTMLURL)
	assert.Equal(t, map[string]string{"contents": "read", "metadata": "read"}, inst.Permissions)
}
