package auth

import (
	"context"
	"testing"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/marmotdata/marmot/internal/core/auth/oidctest"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

const accessTokenClientID = "marmot"

// accessTokenProviders builds every provider that exchanges access tokens against the test IdP, the way each constructor wires its OIDC provider, so each one's wiring of the access token rules is covered.
func accessTokenProviders(t *testing.T, idp *oidctest.IdP, pc *config.OAuthProviderConfig, users user.Service) map[string]AccessTokenExchanger {
	t.Helper()
	op, err := oidc.NewProvider(context.Background(), idp.Issuer())
	if err != nil {
		t.Fatalf("oidc provider: %v", err)
	}
	ev := newExchangeVerifier(op)
	cfg := &config.Config{}
	cfg.Auth.GenericOIDC = pc
	cfg.Auth.Keycloak = pc
	cfg.Auth.Okta = pc
	cfg.Auth.Auth0 = pc
	cfg.Auth.Google = pc
	cfg.Auth.GitLab = pc
	cfg.Auth.Slack = pc

	generic, err := NewGenericOIDCProvider(cfg, users, nil, nil)
	if err != nil {
		t.Fatalf("generic oidc provider: %v", err)
	}
	return map[string]AccessTokenExchanger{
		"generic_oidc": generic,
		"keycloak":     &KeycloakProvider{clientID: pc.ClientID, issuerURL: idp.Issuer(), config: cfg, userService: users, oidcProvider: op, exchangeVerifier: ev},
		"okta":         &OktaProvider{clientID: pc.ClientID, config: cfg, userService: users, oidcProvider: op, exchangeVerifier: ev},
		"auth0":        &Auth0Provider{clientID: pc.ClientID, config: cfg, userService: users, oidcProvider: op, exchangeVerifier: ev},
		"google":       &GoogleProvider{clientID: pc.ClientID, config: cfg, userService: users, oidcProvider: op, exchangeVerifier: ev},
		"gitlab":       &GitLabProvider{clientID: pc.ClientID, gitlabURL: idp.Issuer(), config: cfg, userService: users, oidcProvider: op, exchangeVerifier: ev},
		"slack":        &SlackProvider{clientID: pc.ClientID, config: cfg, userService: users, oidcProvider: op, exchangeVerifier: ev},
	}
}

func existingUserService() *mockUserService {
	return &mockUserService{
		getUserByProviderIDFn: func(_ context.Context, _, sub string) (*user.User, error) {
			return &user.User{ID: "user-" + sub, Active: true}, nil
		},
	}
}

func TestExchangeAccessToken_AudienceAndSignatureRules(t *testing.T) {
	idp := oidctest.New(t)
	pc := &config.OAuthProviderConfig{
		Enabled:          true,
		URL:              idp.Issuer(),
		ClientID:         accessTokenClientID,
		AllowedAudiences: []string{"https://api.example.com"},
	}

	cases := []struct {
		name   string
		token  func() string
		accept bool
	}{
		{"issued for another application", func() string { return idp.AccessToken(t, "alice", "other-app") }, false},
		{"issued for the client id", func() string { return idp.AccessToken(t, "alice", accessTokenClientID) }, true},
		{"issued for an allowed audience", func() string { return idp.AccessToken(t, "alice", "https://api.example.com") }, true},
		{"issued for several audiences including the client id", func() string { return idp.AccessToken(t, "alice", "other-app", accessTokenClientID) }, true},
		{"issued with no audience", func() string { return idp.AccessToken(t, "alice") }, false},
		{"signed with a key the issuer does not publish", func() string { return idp.UnpublishedKeyAccessToken(t, "alice", accessTokenClientID) }, false},
		{"opaque without the opt-in", func() string { return idp.OpaqueAccessToken(t, "alice") }, false},
	}

	for providerType, p := range accessTokenProviders(t, idp, pc, existingUserService()) {
		for _, tc := range cases {
			t.Run(providerType+"/"+tc.name, func(t *testing.T) {
				usr, err := p.ExchangeAccessToken(context.Background(), tc.token())
				if tc.accept {
					if err != nil || usr == nil || usr.ID != "user-alice" {
						t.Fatalf("expected the token to resolve user-alice, got user %v and error %v", usr, err)
					}
					return
				}
				if err == nil {
					t.Fatalf("expected the token to be refused, got user %v", usr)
				}
			})
		}
	}
}

func TestExchangeAccessToken_OpaqueTokensNeedTheOptIn(t *testing.T) {
	idp := oidctest.New(t)
	pc := &config.OAuthProviderConfig{
		Enabled:                  true,
		URL:                      idp.Issuer(),
		ClientID:                 accessTokenClientID,
		AcceptOpaqueAccessTokens: true,
	}

	for providerType, p := range accessTokenProviders(t, idp, pc, existingUserService()) {
		t.Run(providerType, func(t *testing.T) {
			usr, err := p.ExchangeAccessToken(context.Background(), idp.OpaqueAccessToken(t, "bob"))
			if err != nil || usr == nil || usr.ID != "user-bob" {
				t.Fatalf("expected the opaque token to resolve user-bob with the opt-in, got user %v and error %v", usr, err)
			}

			// The opt-in covers tokens that cannot be checked, never a JWT that fails its checks.
			if _, err := p.ExchangeAccessToken(context.Background(), idp.AccessToken(t, "bob", "other-app")); err == nil {
				t.Fatal("a JWT for another application was accepted because opaque tokens are allowed")
			}
			if _, err := p.ExchangeAccessToken(context.Background(), idp.UnpublishedKeyAccessToken(t, "bob", accessTokenClientID)); err == nil {
				t.Fatal("a JWT with a bad signature was accepted because opaque tokens are allowed")
			}
			before := idp.UserinfoCalls()
			if _, err := p.ExchangeAccessToken(context.Background(), idp.UnsignedJWTShapedAccessToken(t, "bob")); err == nil {
				t.Fatal("a three-part token that is not a valid JWT was accepted because opaque tokens are allowed")
			}
			if got := idp.UserinfoCalls() - before; got != 0 {
				t.Fatalf("userinfo was called %d times for a three-part token that is not a valid JWT", got)
			}
		})
	}
}

func TestExchangeAccessToken_RefusedTokenNeverCreatesAUser(t *testing.T) {
	idp := oidctest.New(t)
	pc := &config.OAuthProviderConfig{Enabled: true, URL: idp.Issuer(), ClientID: accessTokenClientID}
	users := &mockUserService{
		getUserByProviderIDFn: func(_ context.Context, _, _ string) (*user.User, error) {
			return nil, user.ErrUserNotFound
		},
		createFn: func(_ context.Context, input user.CreateUserInput) (*user.User, error) {
			t.Fatalf("a user was created for %q from a refused token", input.Username)
			return nil, nil
		},
	}

	p := accessTokenProviders(t, idp, pc, users)["generic_oidc"]
	before := idp.UserinfoCalls()
	if _, err := p.ExchangeAccessToken(context.Background(), idp.AccessToken(t, "mallory", "other-app")); err == nil {
		t.Fatal("expected the token to be refused")
	}
	if got := idp.UserinfoCalls() - before; got != 0 {
		t.Fatalf("userinfo was called %d times for a token issued for another application", got)
	}
}

func TestExchangeAudiences_ClientIDAlwaysIncluded(t *testing.T) {
	got := exchangeAudiences(&config.OAuthProviderConfig{ClientID: "marmot", AllowedAudiences: []string{"api", "marmot", ""}})
	want := []string{"marmot", "api"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %v, want %v", got, want)
	}
	if got := exchangeAudiences(nil); len(got) != 0 {
		t.Fatalf("got %v for no config, want none", got)
	}
}
