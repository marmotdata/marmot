package googleworkspace

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// Keyless delegation has the IAM Credentials API sign the assertion a key would sign, naming the admin as subject, then trades it at the token endpoint.
func TestDelegatedTokensSignAsServiceAccountForAdmin(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	var claims map[string]any
	var signPath, signAuth string
	var form map[string]string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/projects/-/serviceAccounts/sa@p.iam.gserviceaccount.com:signJwt":
			signPath, signAuth = r.URL.Path, r.Header.Get("Authorization")
			var body struct {
				Payload string `json:"payload"`
			}
			require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			require.NoError(t, json.Unmarshal([]byte(body.Payload), &claims))
			_ = json.NewEncoder(w).Encode(map[string]any{"keyId": "k1", "signedJwt": "signed.jwt.value"})
		case "/token":
			require.NoError(t, r.ParseForm())
			form = map[string]string{"grant_type": r.PostForm.Get("grant_type"), "assertion": r.PostForm.Get("assertion")}
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "ya29.admin", "token_type": "Bearer", "expires_in": 3599})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	base := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "federated", TokenType: "Bearer"})
	ts, err := newDelegatedTokens(context.Background(), base, srv.URL+"/", srv.URL+"/token", "sa@p.iam.gserviceaccount.com", "it-admin@example.com",
		[]string{scopeGroupRead, scopeDriveRead}, func() time.Time { return now })
	require.NoError(t, err)
	tok, err := ts.Token()
	require.NoError(t, err)
	assert.Equal(t, "ya29.admin", tok.AccessToken)
	assert.NotEmpty(t, signPath)
	assert.Equal(t, "Bearer federated", signAuth)
	assert.Equal(t, map[string]any{
		"iss": "sa@p.iam.gserviceaccount.com", "sub": "it-admin@example.com", "aud": srv.URL + "/token",
		"scope": scopeGroupRead + " " + scopeDriveRead, "iat": float64(now.Unix()), "exp": float64(now.Add(time.Hour).Unix()),
	}, claims)
	assert.Equal(t, map[string]string{"grant_type": jwtBearerGrant, "assertion": "signed.jwt.value"}, form)
}

func TestDelegatedTokensReportRefusal(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/token" {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": "unauthorized_client", "error_description": "Client is unauthorized to retrieve access tokens using this method"})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"signedJwt": "signed"})
	}))
	defer srv.Close()
	ts, err := newDelegatedTokens(context.Background(), oauth2.StaticTokenSource(&oauth2.Token{AccessToken: "f"}), srv.URL+"/", srv.URL+"/token", "sa@p.iam.gserviceaccount.com", "it-admin@example.com", []string{scopeGroupRead}, time.Now)
	require.NoError(t, err)
	_, err = ts.Token()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unauthorized_client")
	assert.NotContains(t, err.Error(), "signed")
}
