package auth

import (
	"context"
	"net/http"
	"testing"

	coreauth "github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/auth/oidctest"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// ssoUsers resolves every provider subject to an existing active member.
type ssoUsers struct {
	user.Service
}

func (s *ssoUsers) GetUserByProviderID(_ context.Context, _, sub string) (*user.User, error) {
	return &user.User{ID: "user-" + sub, Active: true}, nil
}

func newAccessTokenExchangeHandler(t *testing.T, pc *config.OAuthProviderConfig) *Handler {
	t.Helper()
	cfg := &config.Config{}
	cfg.Auth.GenericOIDC = pc
	p, err := coreauth.NewGenericOIDCProvider(cfg, &ssoUsers{}, nil, nil)
	if err != nil {
		t.Fatalf("generic oidc provider: %v", err)
	}
	return newTestHandler(map[string]coreauth.OAuthProvider{"generic_oidc": p}, &mockAuthService{
		generateTokenFn: func(_ context.Context, u *user.User, _ map[string]interface{}) (string, error) {
			return "marmot-token-for-" + u.ID, nil
		},
	})
}

func TestTokenExchange_AccessTokenMustBeIssuedForMarmot(t *testing.T) {
	idp := oidctest.New(t)
	h := newAccessTokenExchangeHandler(t, &config.OAuthProviderConfig{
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
		{"opaque without the opt-in", idp.OpaqueAccessToken(t, "alice"), http.StatusUnauthorized},
		{"issued for the client id", idp.AccessToken(t, "alice", "marmot"), http.StatusOK},
		{"issued for an allowed audience", idp.AccessToken(t, "alice", "https://api.example.com"), http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := postExchange(h, makeExchangeForm(tc.token, tokenTypeAccessToken))
			if rec.Code != tc.status {
				t.Fatalf("expected %d, got %d: %s", tc.status, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestTokenExchange_OpaqueAccessTokenAcceptedWithOptIn(t *testing.T) {
	idp := oidctest.New(t)
	h := newAccessTokenExchangeHandler(t, &config.OAuthProviderConfig{
		Enabled:                  true,
		URL:                      idp.Issuer(),
		ClientID:                 "marmot",
		AcceptOpaqueAccessTokens: true,
	})

	rec := postExchange(h, makeExchangeForm(idp.OpaqueAccessToken(t, "bob"), tokenTypeAccessToken))
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = postExchange(h, makeExchangeForm(idp.AccessToken(t, "bob", "other-app"), tokenTypeAccessToken))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("a JWT for another application was accepted because opaque tokens are allowed: %d", rec.Code)
	}

	rec = postExchange(h, makeExchangeForm(idp.UnsignedJWTShapedAccessToken(t, "bob"), tokenTypeAccessToken))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("a three-part token that is not a valid JWT was accepted because opaque tokens are allowed: %d", rec.Code)
	}
}
