package auth

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/core/auth/oidctest"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

func signedOutAt(at time.Time) *mockUserService {
	return &mockUserService{
		getUserByProviderIDFn: func(_ context.Context, _, sub string) (*user.User, error) {
			return &user.User{ID: "user-" + sub, Active: true, SessionsInvalidatedAt: &at}, nil
		},
	}
}

// Signing a person out everywhere also stops identity provider tokens issued before it, on every exchange path, while tokens issued afterwards still work.
func TestExchangeRefusesProviderTokensIssuedBeforeSignOutAll(t *testing.T) {
	idp := oidctest.New(t)
	pc := &config.OAuthProviderConfig{Enabled: true, URL: idp.Issuer(), ClientID: accessTokenClientID}

	later := time.Now().Add(time.Minute)
	earlier := time.Now().Add(-time.Hour)
	for name, tc := range map[string]struct {
		signedOut time.Time
		refused   bool
	}{
		"signed out after the token was issued":  {later, true},
		"signed out before the token was issued": {earlier, false},
	} {
		for providerType, p := range accessTokenProviders(t, idp, pc, signedOutAt(tc.signedOut)) {
			t.Run(name+"/access token/"+providerType, func(t *testing.T) {
				_, err := p.ExchangeAccessToken(context.Background(), idp.AccessToken(t, "alice", accessTokenClientID))
				if tc.refused != errors.Is(err, ErrSessionRevoked) {
					t.Fatalf("err = %v, refused want %v", err, tc.refused)
				}
				if !tc.refused && err != nil {
					t.Fatalf("err = %v", err)
				}
			})
			te, ok := p.(TokenExchanger)
			if !ok {
				continue
			}
			t.Run(name+"/ID token/"+providerType, func(t *testing.T) {
				_, err := te.ExchangeToken(context.Background(), idp.AccessToken(t, "alice", accessTokenClientID))
				if tc.refused != errors.Is(err, ErrSessionRevoked) {
					t.Fatalf("err = %v, refused want %v", err, tc.refused)
				}
			})
		}
	}
}

// An opaque token says nothing about when it was issued, so after a sign-out-all it is refused until any token from before could have expired.
func TestExchangeRefusesOpaqueTokensSoonAfterSignOutAll(t *testing.T) {
	idp := oidctest.New(t)
	pc := &config.OAuthProviderConfig{Enabled: true, URL: idp.Issuer(), ClientID: accessTokenClientID, AcceptOpaqueAccessTokens: true}

	recent := accessTokenProviders(t, idp, pc, signedOutAt(time.Now().Add(-time.Hour)))["generic_oidc"]
	if _, err := recent.ExchangeAccessToken(context.Background(), idp.OpaqueAccessToken(t, "alice")); !errors.Is(err, ErrSessionRevoked) {
		t.Fatalf("an hour after sign-out-all: err = %v, want ErrSessionRevoked", err)
	}
	old := accessTokenProviders(t, idp, pc, signedOutAt(time.Now().Add(-OpaqueTokenAssumedLifetime-time.Hour)))["generic_oidc"]
	if _, err := old.ExchangeAccessToken(context.Background(), idp.OpaqueAccessToken(t, "alice")); err != nil {
		t.Fatalf("long after sign-out-all: %v", err)
	}
}
