// Package oidctest runs a small OpenID provider over httptest, with discovery, a key set and a userinfo endpoint, for tests of token handling.
package oidctest

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	jose "github.com/go-jose/go-jose/v4"
	jwt "github.com/go-jose/go-jose/v4/jwt"
)

// IdP is an OpenID provider whose userinfo endpoint answers for every token it has handed out, the way a real provider answers for tokens issued to any of its clients.
type IdP struct {
	Server *httptest.Server

	key      *rsa.PrivateKey
	otherKey *rsa.PrivateKey
	keyID    string

	mu     sync.Mutex
	tokens map[string]map[string]interface{}

	userinfoCalls atomic.Int64
}

// New starts an IdP that stops when the test ends.
func New(t *testing.T) *IdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	otherKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	idp := &IdP{key: key, otherKey: otherKey, keyID: "idp-key-1", tokens: map[string]map[string]interface{}{}}
	idp.Server = httptest.NewServer(http.HandlerFunc(idp.serve))
	t.Cleanup(idp.Server.Close)
	return idp
}

// Issuer is the IdP's issuer URL.
func (i *IdP) Issuer() string { return i.Server.URL }

// UserinfoCalls counts the requests the userinfo endpoint has had.
func (i *IdP) UserinfoCalls() int64 { return i.userinfoCalls.Load() }

func (i *IdP) serve(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"issuer":                                i.Server.URL,
			"jwks_uri":                              i.Server.URL + "/jwks",
			"authorization_endpoint":                i.Server.URL + "/authorize",
			"token_endpoint":                        i.Server.URL + "/token",
			"userinfo_endpoint":                     i.Server.URL + "/userinfo",
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	case "/jwks":
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{
			Key: &i.key.PublicKey, KeyID: i.keyID, Algorithm: string(jose.RS256), Use: "sig",
		}}})
	case "/userinfo":
		i.userinfoCalls.Add(1)
		token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		i.mu.Lock()
		claims, ok := i.tokens[token]
		i.mu.Unlock()
		if !ok {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"invalid_token"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(claims)
	default:
		http.NotFound(w, r)
	}
}

func (i *IdP) remember(token, sub string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.tokens[token] = map[string]interface{}{"sub": sub, "email": sub + "@example.com", "name": sub}
}

// AccessToken returns a JWT access token for sub, signed with the IdP's published key and issued for the given audiences, that userinfo answers for.
func (i *IdP) AccessToken(t *testing.T, sub string, audiences ...string) string {
	t.Helper()
	return i.sign(t, i.key, sub, audiences)
}

// UnpublishedKeyAccessToken returns a JWT access token like AccessToken but signed with a key the IdP does not publish, which userinfo still answers for.
func (i *IdP) UnpublishedKeyAccessToken(t *testing.T, sub string, audiences ...string) string {
	t.Helper()
	return i.sign(t, i.otherKey, sub, audiences)
}

// OpaqueAccessToken returns a random access token that is not a JWT, which userinfo answers for.
func (i *IdP) OpaqueAccessToken(t *testing.T, sub string) string {
	t.Helper()
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		t.Fatalf("random token: %v", err)
	}
	token := "opaque-" + hex.EncodeToString(b)
	i.remember(token, sub)
	return token
}

// UnsignedJWTShapedAccessToken returns three dot-separated parts whose header is not JSON and whose payload names the IdP as issuer, which userinfo answers for.
func (i *IdP) UnsignedJWTShapedAccessToken(t *testing.T, sub string) string {
	t.Helper()
	payload, err := json.Marshal(map[string]interface{}{"iss": i.Server.URL, "sub": sub})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	token := "notjson." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
	i.remember(token, sub)
	return token
}

func (i *IdP) sign(t *testing.T, key *rsa.PrivateKey, sub string, audiences []string) string {
	t.Helper()
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.RS256, Key: key},
		(&jose.SignerOptions{}).WithType("at+jwt").WithHeader(jose.HeaderKey("kid"), i.keyID),
	)
	if err != nil {
		t.Fatalf("create signer: %v", err)
	}
	now := time.Now()
	token, err := jwt.Signed(signer).Claims(jwt.Claims{
		Issuer:    i.Server.URL,
		Subject:   sub,
		Audience:  jwt.Audience(audiences),
		IssuedAt:  jwt.NewNumericDate(now),
		NotBefore: jwt.NewNumericDate(now.Add(-time.Minute)),
		Expiry:    jwt.NewNumericDate(now.Add(time.Hour)),
	}).Serialize()
	if err != nil {
		t.Fatalf("sign token: %v", err)
	}
	i.remember(token, sub)
	return token
}
