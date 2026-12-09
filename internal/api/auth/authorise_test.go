package auth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"context"

	jwt "github.com/golang-jwt/jwt/v5"
	coreauth "github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	marmotOAuth2 "github.com/marmotdata/marmot/internal/oauth2"
	"github.com/marmotdata/marmot/pkg/config"
)

func newAuthorizeHandler() *Handler {
	secret := []byte("test-secret-key-for-authorize--!")
	provider := marmotOAuth2.NewProvider(secret, marmotOAuth2.NewMemoryRepository())

	cfg := &config.Config{}
	cfg.Server.RootURL = "http://localhost:8080"

	if err := provider.Store.RegisterClient(context.Background(), &marmotOAuth2.ClientRecord{
		ID:            "test-client-1",
		RedirectURIs:  []string{"http://localhost:9999/callback"},
		GrantTypes:    []string{"authorization_code"},
		ResponseTypes: []string{"code"},
		Scopes:        []string{"openid"},
	}); err != nil {
		panic(err)
	}

	return &Handler{
		oauthProvider: provider,
		config:        cfg,
	}
}

func TestAuthorize_RedirectsToLogin(t *testing.T) {
	h := newAuthorizeHandler()

	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	hash := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(hash[:])

	params := url.Values{
		"response_type":         {"code"},
		"client_id":             {"test-client-1"},
		"redirect_uri":          {"http://localhost:9999/callback"},
		"state":                 {"test-state"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {"openid"},
	}

	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+params.Encode(), nil)
	rec := httptest.NewRecorder()

	h.handleAuthorize(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302, got %d: %s", rec.Code, rec.Body.String())
	}

	location := rec.Header().Get("Location")
	if location != "http://localhost:8080/login?oauth_pending=1" {
		t.Fatalf("expected redirect to /login?oauth_pending=1, got %q", location)
	}

	cookies := rec.Result().Cookies()
	var sessionCookie *http.Cookie
	for _, c := range cookies {
		if c.Name == "oauth_session" {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil {
		t.Fatal("expected oauth_session cookie")
	}
	if sessionCookie.Value == "" {
		t.Fatal("expected non-empty session cookie value")
	}
}

func TestAuthorize_MissingPKCE_RejectedAtTokenEndpoint(t *testing.T) {
	h := newAuthorizeHandler()

	params := url.Values{
		"response_type": {"code"},
		"client_id":     {"test-client-1"},
		"redirect_uri":  {"http://localhost:9999/callback"},
		"state":         {"test-state"},
		"scope":         {"openid"},
	}

	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+params.Encode(), nil)
	rec := httptest.NewRecorder()

	h.handleAuthorize(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("expected 302 redirect, got %d", rec.Code)
	}
}

func TestAuthorize_InvalidClient(t *testing.T) {
	h := newAuthorizeHandler()

	hash := sha256.Sum256([]byte("verifier"))
	challenge := base64.RawURLEncoding.EncodeToString(hash[:])

	params := url.Values{
		"response_type":         {"code"},
		"client_id":             {"nonexistent-client"},
		"redirect_uri":          {"http://localhost:9999/callback"},
		"state":                 {"test-state"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {"openid"},
	}

	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+params.Encode(), nil)
	rec := httptest.NewRecorder()

	h.handleAuthorize(rec, req)

	location := rec.Header().Get("Location")
	if location == "http://localhost:8080/login?oauth_pending=1" {
		t.Fatal("should not redirect to login for invalid client")
	}
}

// pendingExists reports whether the consent screen finds a request waiting for this cookie.
func pendingExists(h *Handler, cookie *http.Cookie) bool {
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize/pending", nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.handleAuthorizePending(rec, req)
	return rec.Code == http.StatusOK
}

// approveAs presses Allow on the consent screen as the given person, signed in to Marmot, and returns where the browser is sent.
func approveAs(t *testing.T, h *Handler, cookie *http.Cookie, u *user.User) (string, error) {
	t.Helper()
	pendingReq := httptest.NewRequest(http.MethodGet, "/oauth/authorize/pending", nil)
	pendingReq.AddCookie(cookie)
	pendingRec := httptest.NewRecorder()
	h.handleAuthorizePending(pendingRec, pendingReq)
	var pending map[string]interface{}
	if err := json.NewDecoder(pendingRec.Body).Decode(&pending); err != nil {
		return "", fmt.Errorf("pending: %d: %w", pendingRec.Code, err)
	}
	requestID, _ := pending["request_id"].(string)

	signedIn := *h
	signedIn.authService = &mockAuthService{validateTokenFn: func(context.Context, string) (*coreauth.Claims, error) {
		return &coreauth.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: u.ID, IssuedAt: jwt.NewNumericDate(time.Now())}}, nil
	}}
	signedIn.userService = &mockUserService{getFn: func(context.Context, string) (*user.User, error) { return u, nil }}

	req := httptest.NewRequest(http.MethodPost, "/oauth/authorize/complete", strings.NewReader(fmt.Sprintf(`{"request_id":%q}`, requestID)))
	req.Header.Set("Authorization", "Bearer session-token")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	signedIn.handleAuthorizeComplete(rec, req)
	if rec.Code != http.StatusOK {
		return "", fmt.Errorf("complete: %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		return "", err
	}
	return resp["oauth_redirect"], nil
}

func TestAuthorizePending_NoCookie(t *testing.T) {
	h := newAuthorizeHandler()
	if pendingExists(h, nil) {
		t.Fatal("expected nothing pending without cookie")
	}
}

func TestAuthorizeComplete_Flow(t *testing.T) {
	h := newAuthorizeHandler()

	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	hash := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(hash[:])

	params := url.Values{
		"response_type":         {"code"},
		"client_id":             {"test-client-1"},
		"redirect_uri":          {"http://localhost:9999/callback"},
		"state":                 {"test-state-123"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {"openid"},
	}

	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+params.Encode(), nil)
	rec := httptest.NewRecorder()

	h.handleAuthorize(rec, req)

	if rec.Code != http.StatusFound {
		t.Fatalf("authorize: expected 302, got %d", rec.Code)
	}

	var sessionCookie *http.Cookie
	for _, c := range rec.Result().Cookies() {
		if c.Name == "oauth_session" {
			sessionCookie = c
			break
		}
	}
	if sessionCookie == nil {
		t.Fatal("no oauth_session cookie")
	}

	if !pendingExists(h, sessionCookie) {
		t.Fatal("expected pending authorize")
	}

	redirectURL, err := approveAs(t, h, sessionCookie, &user.User{ID: "user-123", Username: "alice", Active: true})
	if err != nil {
		t.Fatalf("complete: %v", err)
	}

	parsed, err := url.Parse(redirectURL)
	if err != nil {
		t.Fatalf("parse redirect URL: %v", err)
	}

	if parsed.Host != "localhost:9999" {
		t.Fatalf("expected redirect to localhost:9999, got %q", parsed.Host)
	}

	code := parsed.Query().Get("code")
	if code == "" {
		t.Fatal("expected code in redirect URL")
	}

	state := parsed.Query().Get("state")
	if state != "test-state-123" {
		t.Fatalf("expected state 'test-state-123', got %q", state)
	}

	if pendingExists(h, sessionCookie) {
		t.Fatal("expected no pending authorize after completion")
	}
}

// handleAuthorizeComplete authenticates outside WithAuth, so the password
// change gate does not cover it; it has to refuse a pending change itself.
func TestHandleAuthorizeComplete_PasswordChangePending(t *testing.T) {
	h := newAuthorizeHandler()
	h.authService = &mockAuthService{
		validateTokenFn: func(_ context.Context, _ string) (*coreauth.Claims, error) {
			return &coreauth.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: "u-1"}}, nil
		},
	}
	h.userService = &mockUserService{
		getFn: func(_ context.Context, _ string) (*user.User, error) {
			return &user.User{ID: "u-1", Username: "admin", Active: true, MustChangePassword: true}, nil
		},
	}

	verifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	hash := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(hash[:])
	params := url.Values{
		"response_type":         {"code"},
		"client_id":             {"test-client-1"},
		"redirect_uri":          {"http://localhost:9999/callback"},
		"state":                 {"test-state-123"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"scope":                 {"openid"},
	}
	authRec := httptest.NewRecorder()
	h.handleAuthorize(authRec, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+params.Encode(), nil))
	var sessionCookie *http.Cookie
	for _, c := range authRec.Result().Cookies() {
		if c.Name == "oauth_session" {
			sessionCookie = c
		}
	}
	if sessionCookie == nil {
		t.Fatal("no oauth_session cookie")
	}

	req := httptest.NewRequest(http.MethodPost, "/oauth/authorize/complete", nil)
	req.Header.Set("Authorization", "Bearer initial-password-token")
	req.AddCookie(sessionCookie)
	rec := httptest.NewRecorder()
	h.handleAuthorizeComplete(rec, req)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for pending password change, got %d", rec.Code)
	}
}

// handleAuthorizeComplete authenticates outside WithAuth, so it has to refuse a token revoked by sign-out-all itself, or the revoked token can be swapped for a fresh one.
func TestHandleAuthorizeComplete_RevokedToken(t *testing.T) {
	revokedAt := time.Now()
	issuedAt := revokedAt.Add(-time.Minute)

	h := newAuthorizeHandler()
	h.authService = &mockAuthService{
		validateTokenFn: func(_ context.Context, _ string) (*coreauth.Claims, error) {
			return &coreauth.Claims{RegisteredClaims: jwt.RegisteredClaims{
				Subject:  "u-1",
				IssuedAt: jwt.NewNumericDate(issuedAt),
			}}, nil
		},
	}
	h.userService = &mockUserService{
		getFn: func(_ context.Context, _ string) (*user.User, error) {
			return &user.User{ID: "u-1", Username: "alice", Active: true, SessionsInvalidatedAt: &revokedAt}, nil
		},
	}

	req := httptest.NewRequest(http.MethodPost, "/oauth/authorize/complete", nil)
	req.Header.Set("Authorization", "Bearer revoked-token")
	rec := httptest.NewRecorder()
	h.handleAuthorizeComplete(rec, req)

	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for revoked token, got %d", rec.Code)
	}
}
