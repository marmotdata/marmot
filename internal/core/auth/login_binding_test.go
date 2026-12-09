package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"testing"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// assertBoundURL checks that an authorization URL carries the attempt's PKCE challenge and, for OIDC, its nonce.
func assertBoundURL(t *testing.T, raw string, b LoginBinding, wantNonce bool) {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	q := u.Query()
	if q.Get("code_challenge") != s256(b.Verifier) || q.Get("code_challenge_method") != "S256" {
		t.Fatalf("no S256 challenge for the attempt's verifier: %s", raw)
	}
	if q.Get("code_verifier") != "" {
		t.Fatalf("the verifier itself is in the URL: %s", raw)
	}
	if wantNonce && q.Get("nonce") != b.Nonce {
		t.Fatalf("nonce = %q, want %q", q.Get("nonce"), b.Nonce)
	}
}

func TestNewLoginBindingIsRandom(t *testing.T) {
	a, b := NewLoginBinding(), NewLoginBinding()
	if len(a.Verifier) < 43 || a.Nonce == "" || a.Verifier == b.Verifier || a.Nonce == b.Nonce {
		t.Fatalf("bindings are not fresh random values: %+v %+v", a, b)
	}
}

// A sign-in at an OIDC provider is bound to the attempt that started it: the code is redeemed with the attempt's PKCE verifier and the ID token must carry its nonce.
func TestOIDCSignInIsBoundToTheAttempt(t *testing.T) {
	idp := newReauthIdP(t)
	cfg := &config.Config{}
	cfg.Server.RootURL = "https://marmot.example.com"
	cfg.Auth.GenericOIDC = &config.OAuthProviderConfig{ClientID: idp.clientID, ClientSecret: "secret", URL: idp.server.URL, Scopes: []string{"openid"}}
	users := &mockUserService{getUserByProviderIDFn: func(context.Context, string, string) (*user.User, error) {
		return nil, errors.New("not reached in this test")
	}}
	p, err := NewGenericOIDCProvider(cfg, users, nil, nil)
	if err != nil {
		t.Fatalf("NewGenericOIDCProvider: %v", err)
	}

	assertBoundURL(t, p.GetAuthURL("state-abc", idp.binding), idp.binding, true)

	idp.nonce = "a-nonce-from-another-sign-in"
	if _, err := p.HandleCallback(context.Background(), "code", idp.binding); !errors.Is(err, ErrNonceMismatch) {
		t.Fatalf("err = %v, want ErrNonceMismatch", err)
	}
	if idp.gotVerifier != idp.binding.Verifier {
		t.Fatalf("code_verifier sent = %q, want the attempt's verifier", idp.gotVerifier)
	}
	idp.nonce = ""
	if _, err := p.HandleCallback(context.Background(), "code", idp.binding); !errors.Is(err, ErrNonceMismatch) {
		t.Fatalf("an ID token without a nonce: err = %v, want ErrNonceMismatch", err)
	}
	if _, err := p.HandleCallback(context.Background(), "code", LoginBinding{}); err == nil {
		t.Fatal("a callback with no attempt to check against was accepted")
	}
}

// A step-up at an OIDC provider is bound the same way.
func TestOIDCReauthIsBoundToTheAttempt(t *testing.T) {
	idp := newReauthIdP(t)
	users := &mockUserService{getUserByProviderIDFn: func(context.Context, string, string) (*user.User, error) {
		return &user.User{ID: "u1", Active: true}, nil
	}}
	re := idp.reauth(t, users)
	assertBoundURL(t, re.url("state-abc", idp.binding), idp.binding, true)

	if _, err := re.complete(context.Background(), "code", idp.binding); err != nil {
		t.Fatalf("complete: %v", err)
	}
	if idp.gotVerifier != idp.binding.Verifier {
		t.Fatalf("code_verifier sent = %q, want the attempt's verifier", idp.gotVerifier)
	}
	idp.nonce = "a-nonce-from-another-sign-in"
	if _, err := re.complete(context.Background(), "code", idp.binding); !errors.Is(err, ErrNonceMismatch) {
		t.Fatalf("err = %v, want ErrNonceMismatch", err)
	}
	if _, err := re.complete(context.Background(), "code", LoginBinding{}); err == nil {
		t.Fatal("a callback with no attempt to check against was accepted")
	}
}

// GitHub is not an OIDC provider, so it gets PKCE but no nonce.
func TestGitHubSignInSendsPKCE(t *testing.T) {
	cfg := &config.Config{}
	cfg.Server.RootURL = "https://marmot.example.com"
	cfg.Auth.GitHub = &config.OAuthProviderConfig{ClientID: "gh", ClientSecret: "secret"}
	p, err := NewGitHubProvider(cfg, nil)
	if err != nil {
		t.Fatal(err)
	}
	b := NewLoginBinding()
	assertBoundURL(t, p.GetAuthURL("state-abc", b), b, false)
	assertBoundURL(t, p.ReauthURL("state-abc", b), b, false)
	if _, err := p.HandleCallback(context.Background(), "code", LoginBinding{}); err == nil {
		t.Fatal("a callback with no attempt to check against was accepted")
	}
}

// An ID token Marmot signs someone in with must have been issued to Marmot: when it names an authorised party that is another client, or names several audiences without saying which is the authorised party, it is refused.
func TestSignInRefusesAnIDTokenIssuedToAnotherClient(t *testing.T) {
	users := &mockUserService{getUserByProviderIDFn: func(context.Context, string, string) (*user.User, error) {
		return &user.User{ID: "u1", Active: true}, nil
	}}
	for name, tc := range map[string]struct {
		azp      string
		extraAud []string
		ok       bool
	}{
		"azp is Marmot":                    {"client-1", nil, true},
		"azp is another client":            {"other-app", nil, false},
		"several audiences and no azp":     {"", []string{"other-app"}, false},
		"several audiences and azp Marmot": {"client-1", []string{"other-app"}, true},
		"one audience and no azp":          {"", nil, true},
	} {
		t.Run(name, func(t *testing.T) {
			idp := newReauthIdP(t)
			idp.azp, idp.extraAudiences = tc.azp, tc.extraAud
			re := idp.reauth(t, users)
			_, err := re.complete(context.Background(), "code", idp.binding)
			if tc.ok != (err == nil) {
				t.Fatalf("err = %v, want accepted %v", err, tc.ok)
			}
		})
	}
}
