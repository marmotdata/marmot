package auth

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/marmotdata/marmot/internal/core/user"
	"golang.org/x/oauth2"
)

func TestCheckReauthTime(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		authTime time.Time
		wantErr  bool
	}{
		{"provider reports none", time.Time{}, false},
		{"just now", now.Add(-10 * time.Second), false},
		{"at the limit", now.Add(-ReauthFreshness), false},
		{"a reused session", now.Add(-ReauthFreshness - time.Second), true},
		{"an hour old", now.Add(-time.Hour), true},
		{"a clock slightly ahead", now.Add(30 * time.Second), false},
		{"dated in the future", now.Add(2 * time.Minute), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := CheckReauthTime(tc.authTime, now)
			if tc.wantErr != errors.Is(err, ErrStaleAuthentication) {
				t.Fatalf("CheckReauthTime = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}

// reauthIdP is an OIDC provider just complete enough to redeem an authorisation code: discovery, keys and a token endpoint.
type reauthIdP struct {
	server   *httptest.Server
	key      *rsa.PrivateKey
	clientID string
	authTime time.Time
	// binding is the sign-in attempt the tests redeem codes for, and nonce is what the ID token says, which matches it unless a test changes it.
	binding LoginBinding
	nonce   string
	// gotVerifier is the code_verifier the last token request sent.
	gotVerifier string
	// azp and extraAudiences go into the ID token when set.
	azp            string
	extraAudiences []string
}

func newReauthIdP(t *testing.T) *reauthIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	idp := &reauthIdP{key: key, clientID: "client-1", binding: NewLoginBinding()}
	idp.nonce = idp.binding.Nonce
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                 idp.server.URL,
			"jwks_uri":               idp.server.URL + "/jwks",
			"authorization_endpoint": idp.server.URL + "/auth",
			"token_endpoint":         idp.server.URL + "/token",
		})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
			Key: &key.PublicKey, KeyID: "k1", Algorithm: string(jose.RS256), Use: "sig",
		}}})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		idp.gotVerifier = r.FormValue("code_verifier")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "at-1", "token_type": "Bearer", "id_token": idp.idToken(t)})
	})
	idp.server = httptest.NewServer(mux)
	t.Cleanup(idp.server.Close)
	return idp
}

func (idp *reauthIdP) idToken(t *testing.T) string {
	t.Helper()
	sig, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: idp.key},
		(&jose.SignerOptions{}).WithHeader(jose.HeaderKey("kid"), "k1"),
	)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	extra := map[string]any{}
	if !idp.authTime.IsZero() {
		extra["auth_time"] = idp.authTime.Unix()
	}
	if idp.nonce != "" {
		extra["nonce"] = idp.nonce
	}
	if idp.azp != "" {
		extra["azp"] = idp.azp
	}
	now := time.Now()
	raw, err := jwt.Signed(sig).Claims(jwt.Claims{
		Issuer:   idp.server.URL,
		Subject:  "user-1",
		Audience: append(jwt.Audience{idp.clientID}, idp.extraAudiences...),
		IssuedAt: jwt.NewNumericDate(now),
		Expiry:   jwt.NewNumericDate(now.Add(time.Hour)),
	}).Claims(extra).Serialize()
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	return raw
}

func (idp *reauthIdP) reauth(t *testing.T, users user.Service) oidcReauth {
	t.Helper()
	provider, err := oidc.NewProvider(context.Background(), idp.server.URL)
	if err != nil {
		t.Fatalf("discovery: %v", err)
	}
	return oidcReauth{
		providerType: "oidc",
		oauthConfig: &oauth2.Config{
			ClientID:     idp.clientID,
			ClientSecret: "secret",
			RedirectURL:  "https://marmot.example.com/auth/oidc/callback",
			Endpoint:     provider.Endpoint(),
			Scopes:       []string{"openid"},
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: idp.clientID}),
		users:    users,
	}
}

// A step-up must make the provider authenticate the person now, not answer from a session it already holds.
func TestOIDCReauthURLDemandsAFreshSignIn(t *testing.T) {
	raw := newReauthIdP(t).reauth(t, nil).url("state-abc", LoginBinding{})
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	q := u.Query()
	if q.Get("prompt") != "login" || q.Get("max_age") != "0" {
		t.Fatalf("prompt=%q max_age=%q, want login and 0", q.Get("prompt"), q.Get("max_age"))
	}
	if q.Get("state") != "state-abc" {
		t.Fatalf("auth URL lost its state: %s", raw)
	}
	if q.Get("redirect_uri") != "https://marmot.example.com/auth/oidc/callback" {
		t.Fatalf("redirect_uri = %q, want the registered sign-in callback", q.Get("redirect_uri"))
	}
}

func TestOIDCReauthReadsAuthTime(t *testing.T) {
	idp := newReauthIdP(t)
	idp.authTime = time.Unix(1_796_400_000, 0).UTC()
	var asked string
	users := &mockUserService{
		getUserByProviderIDFn: func(_ context.Context, provider, sub string) (*user.User, error) {
			asked = provider + ":" + sub
			return &user.User{ID: "u1", Active: true}, nil
		},
	}
	got, err := idp.reauth(t, users).complete(context.Background(), "code", idp.binding)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if got.User.ID != "u1" || asked != "oidc:user-1" {
		t.Fatalf("user %q looked up as %q, want u1 by oidc:user-1", got.User.ID, asked)
	}
	if !got.AuthTime.Equal(idp.authTime) {
		t.Fatalf("AuthTime = %v, want %v", got.AuthTime, idp.authTime)
	}
}

func TestOIDCReauthWithoutAuthTime(t *testing.T) {
	users := &mockUserService{
		getUserByProviderIDFn: func(context.Context, string, string) (*user.User, error) {
			return &user.User{ID: "u1", Active: true}, nil
		},
	}
	idp := newReauthIdP(t)
	got, err := idp.reauth(t, users).complete(context.Background(), "code", idp.binding)
	if err != nil {
		t.Fatalf("complete: %v", err)
	}
	if !got.AuthTime.IsZero() {
		t.Fatalf("AuthTime = %v, want zero when the provider sends none", got.AuthTime)
	}
}

// Confirming is not signing up: an account linked to nobody is refused, and no user is created for it.
func TestOIDCReauthNeverCreatesAUser(t *testing.T) {
	users := &mockUserService{
		getUserByProviderIDFn: func(context.Context, string, string) (*user.User, error) {
			return nil, user.ErrUserNotFound
		},
		createFn: func(context.Context, user.CreateUserInput) (*user.User, error) {
			t.Fatal("a step-up created a user")
			return nil, nil
		},
	}
	idp := newReauthIdP(t)
	if _, err := idp.reauth(t, users).complete(context.Background(), "code", idp.binding); !errors.Is(err, ErrNotLinked) {
		t.Fatalf("err = %v, want ErrNotLinked", err)
	}
}

func TestParseAuthTime(t *testing.T) {
	want := time.Unix(1_796_400_000, 0).UTC()
	for _, v := range []any{float64(1_796_400_000), "1796400000"} {
		got, err := parseAuthTime(v)
		if err != nil || !got.Equal(want) {
			t.Fatalf("parseAuthTime(%v) = %v, %v", v, got, err)
		}
	}
	if got, err := parseAuthTime(nil); err != nil || !got.IsZero() {
		t.Fatalf("parseAuthTime(nil) = %v, %v; want zero", got, err)
	}
	for _, v := range []any{"soon", true, float64(-1)} {
		if _, err := parseAuthTime(v); err == nil {
			t.Fatalf("parseAuthTime(%v) accepted a value that is not a time", v)
		}
	}
}
