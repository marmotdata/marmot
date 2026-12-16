package common

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/auth/oidctest"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// ssoUsers resolves every provider subject to an existing active member.
type ssoUsers struct {
	mockUserService
}

func (s *ssoUsers) GetUserByProviderID(_ context.Context, _, sub string) (*user.User, error) {
	return &user.User{ID: "user-" + sub, Active: true}, nil
}

// withOIDCProvider registers a real generic OIDC provider against idp for the middleware, restoring the previous manager when the test ends.
func withOIDCProvider(t *testing.T, idp *oidctest.IdP, pc *config.OAuthProviderConfig) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Auth.GenericOIDC = pc
	p, err := auth.NewGenericOIDCProvider(cfg, &ssoUsers{}, nil, nil)
	if err != nil {
		t.Fatalf("generic oidc provider: %v", err)
	}
	mgr := auth.NewOAuthManager()
	mgr.RegisterProvider(p)
	old := globalOAuthManager
	globalOAuthManager = mgr
	t.Cleanup(func() { globalOAuthManager = old })
}

func idpBearerRequest(t *testing.T, token string) (int, *user.User) {
	t.Helper()
	var got *user.User
	handler := WithAuth(&mockUserService{}, &mockAuthService{}, &config.Config{})(func(w http.ResponseWriter, r *http.Request) {
		got, _ = r.Context().Value(UserContextKey).(*user.User)
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/api/v1/users/me", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	handler(rec, req)
	return rec.Code, got
}

func TestWithAuth_IdPAccessTokenMustBeIssuedForMarmot(t *testing.T) {
	idp := oidctest.New(t)
	withOIDCProvider(t, idp, &config.OAuthProviderConfig{
		Enabled:          true,
		URL:              idp.Issuer(),
		ClientID:         "marmot",
		AllowedAudiences: []string{"https://api.example.com"},
	})

	cases := []struct {
		name   string
		token  string
		status int
	}{
		{"issued for another application", idp.AccessToken(t, "alice", "other-app"), http.StatusUnauthorized},
		{"signed with a key the issuer does not publish", idp.UnpublishedKeyAccessToken(t, "alice", "marmot"), http.StatusUnauthorized},
		{"issued for the client id", idp.AccessToken(t, "alice", "marmot"), http.StatusOK},
		{"issued for an allowed audience", idp.AccessToken(t, "alice", "https://api.example.com"), http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, usr := idpBearerRequest(t, tc.token)
			if status != tc.status {
				t.Fatalf("expected %d, got %d", tc.status, status)
			}
			if tc.status == http.StatusOK && (usr == nil || usr.ID != "user-alice") {
				t.Fatalf("expected user-alice in the request, got %v", usr)
			}
		})
	}
}

func TestWithAuth_JWTShapedTokenThatIsNotAJWTIsRefusedWithOpaqueOptIn(t *testing.T) {
	idp := oidctest.New(t)
	withOIDCProvider(t, idp, &config.OAuthProviderConfig{
		Enabled:                  true,
		URL:                      idp.Issuer(),
		ClientID:                 "marmot",
		AcceptOpaqueAccessTokens: true,
	})

	before := idp.UserinfoCalls()
	if status, usr := idpBearerRequest(t, idp.UnsignedJWTShapedAccessToken(t, "alice")); status != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d with user %v", status, usr)
	}
	if got := idp.UserinfoCalls() - before; got != 0 {
		t.Fatalf("userinfo was called %d times for a Bearer token that is not a valid JWT", got)
	}
}
