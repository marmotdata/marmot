package auth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	jwt "github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	coreauth "github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	marmotOAuth2 "github.com/marmotdata/marmot/internal/oauth2"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// grantAwareAuthService issues tokens that say what they are, the way the real service does: a person's sign-in token carries no client, a token issued to an OAuth client carries the client and grant, and a client token stops validating once its grant is gone.
type grantAwareAuthService struct {
	grants marmotOAuth2.GrantRepository
}

func (s *grantAwareAuthService) GenerateToken(_ context.Context, u *user.User, _ map[string]interface{}) (string, error) {
	return "session|" + u.ID, nil
}

func (s *grantAwareAuthService) GenerateTokenForPrincipal(ctx context.Context, p coreauth.Principal, prefs map[string]interface{}) (string, error) {
	if u := p.AsUser(); u != nil {
		return s.GenerateToken(ctx, u, prefs)
	}
	return "principal|" + string(p.Type()) + "|" + p.ID(), nil
}

func (s *grantAwareAuthService) GenerateTokenForClient(_ context.Context, u *user.User, clientID, grantID string, _ map[string]interface{}) (string, error) {
	return "client|" + u.ID + "|" + clientID + "|" + grantID, nil
}

func (s *grantAwareAuthService) GenerateChatToken(context.Context, *user.User, string, time.Duration) (string, error) {
	return "", coreauth.ErrChatToken
}

func (s *grantAwareAuthService) ValidateToken(ctx context.Context, token string) (*coreauth.Claims, error) {
	parts := strings.Split(token, "|")
	issued := jwt.RegisteredClaims{IssuedAt: jwt.NewNumericDate(time.Now())}
	switch {
	case len(parts) == 2 && parts[0] == "session":
		issued.Subject = parts[1]
		return &coreauth.Claims{RegisteredClaims: issued}, nil
	case len(parts) == 3 && parts[0] == "principal":
		issued.Subject = parts[2]
		return &coreauth.Claims{PrincipalType: parts[1], RegisteredClaims: issued}, nil
	case len(parts) == 4 && parts[0] == "client":
		if parts[3] != "" {
			ok, err := s.grants.GrantValid(ctx, parts[1], parts[3])
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, coreauth.ErrGrantRevoked
			}
		}
		issued.Subject = parts[1]
		return &coreauth.Claims{ClientID: parts[2], GrantID: parts[3], RegisteredClaims: issued}, nil
	}
	return nil, coreauth.ErrInvalidToken
}

func (s *grantAwareAuthService) RevokeToken(context.Context, string) error { return nil }

func (s *grantAwareAuthService) GetSigningKey(context.Context) ([]byte, error) { return nil, nil }

// consentFixture is one Marmot with one person, through which apps register, ask for access and redeem codes.
type consentFixture struct {
	t       *testing.T
	h       *Handler
	user    *user.User
	grants  marmotOAuth2.GrantRepository
	session string
	// warm opens database connections ahead of a concurrent step, so the requests in it overlap rather than queue behind new connections; nil for the in-memory store.
	warm func(n int)
}

func newConsentFixture(t *testing.T) *consentFixture {
	t.Helper()
	return newConsentFixtureOn(t, marmotOAuth2.NewMemoryRepository(), marmotOAuth2.NewMemoryGrantRepository(), "user-consent-1")
}

// newPostgresConsentFixture keeps the flow state and grants in a database of its own, the way a running Marmot does.
func newPostgresConsentFixture(t *testing.T) *consentFixture {
	t.Helper()
	db := pgtest.TempDB(t)
	var userID string
	if err := db.QueryRow(context.Background(), `INSERT INTO users (username, name) VALUES ('alice', 'Alice') RETURNING id`).Scan(&userID); err != nil {
		t.Fatalf("insert user: %v", err)
	}
	f := newConsentFixtureOn(t, marmotOAuth2.NewPostgresRepository(db), marmotOAuth2.NewPostgresGrantRepository(db, coreauth.TokenTTL), userID)
	f.warm = func(n int) {
		// Holding more connections than the pool allows would wait forever, and the default pool is as small as four on a CI runner.
		n = min(n, int(db.Config().MaxConns))
		conns := make([]*pgxpool.Conn, 0, n)
		for i := 0; i < n; i++ {
			c, err := db.Acquire(context.Background())
			if err != nil {
				t.Fatalf("acquire: %v", err)
			}
			conns = append(conns, c)
		}
		for _, c := range conns {
			c.Release()
		}
	}
	return f
}

func newConsentFixtureOn(t *testing.T, repo marmotOAuth2.Repository, grants marmotOAuth2.GrantRepository, userID string) *consentFixture {
	t.Helper()
	provider := marmotOAuth2.NewProvider([]byte("test-secret-key-for-consent----!"), repo)
	provider.Grants = grants
	u := &user.User{ID: userID, Username: "alice", Active: true}

	cfg := &config.Config{}
	cfg.Server.RootURL = "http://localhost:8080"

	return &consentFixture{
		t: t,
		h: &Handler{
			authService: &grantAwareAuthService{grants: grants},
			userService: &mockUserService{getFn: func(_ context.Context, id string) (*user.User, error) {
				if id == u.ID {
					return u, nil
				}
				return nil, user.ErrUserNotFound
			}},
			oauthManager:  coreauth.NewOAuthManager(),
			oauthProvider: provider,
			config:        cfg,
		},
		user:    u,
		grants:  grants,
		session: "session|" + u.ID,
	}
}

func (f *consentFixture) register(name, redirectURI string) string {
	f.t.Helper()
	body := fmt.Sprintf(`{"redirect_uris":[%q],"client_name":%q}`, redirectURI, name)
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.h.handleDCR(rec, req)
	if rec.Code != http.StatusCreated {
		f.t.Fatalf("register %s: expected 201, got %d: %s", name, rec.Code, rec.Body.String())
	}
	var resp dcrResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		f.t.Fatalf("register %s: decode: %v", name, err)
	}
	return resp.ClientID
}

// authorize starts a flow for the client and returns the oauth_session cookie the browser would now hold.
func (f *consentFixture) authorize(clientID, redirectURI, state string) *http.Cookie {
	f.t.Helper()
	hash := sha256.Sum256([]byte(testCodeVerifier))
	params := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"state":                 {state},
		"code_challenge":        {base64.RawURLEncoding.EncodeToString(hash[:])},
		"code_challenge_method": {"S256"},
		"scope":                 {"openid"},
	}
	rec := httptest.NewRecorder()
	f.h.handleAuthorize(rec, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+params.Encode(), nil))
	if rec.Code != http.StatusFound {
		f.t.Fatalf("authorize: expected 302, got %d: %s", rec.Code, rec.Body.String())
	}
	for _, c := range rec.Result().Cookies() {
		if c.Name == "oauth_session" {
			return c
		}
	}
	f.t.Fatal("authorize: no oauth_session cookie")
	return nil
}

// pending is what the consent screen loads.
func (f *consentFixture) pending(cookie *http.Cookie) map[string]interface{} {
	f.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/oauth/authorize/pending", nil)
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	f.h.handleAuthorizePending(rec, req)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("pending: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		f.t.Fatalf("pending: decode: %v", err)
	}
	return resp
}

// complete is the Allow button: the bearer token in the header, the cookie the browser holds and the request the screen showed in the body.
func (f *consentFixture) complete(token string, cookie *http.Cookie, requestID string) *httptest.ResponseRecorder {
	f.t.Helper()
	var body *strings.Reader
	if requestID == "" {
		body = strings.NewReader("")
	} else {
		body = strings.NewReader(fmt.Sprintf(`{"request_id":%q}`, requestID))
	}
	req := httptest.NewRequest(http.MethodPost, "/oauth/authorize/complete", body)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	f.h.handleAuthorizeComplete(rec, req)
	return rec
}

// approve runs a whole consent as the person and returns the authorization code.
func (f *consentFixture) approve(clientID, redirectURI string) string {
	f.t.Helper()
	cookie := f.authorize(clientID, redirectURI, "state-for-"+clientID)
	rec := f.complete(f.session, cookie, pendingID(f.pending(cookie)))
	if rec.Code != http.StatusOK {
		f.t.Fatalf("approve %s: expected 200, got %d: %s", clientID, rec.Code, rec.Body.String())
	}
	return codeFrom(f.t, rec)
}

func codeFrom(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var resp map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("complete: decode: %v", err)
	}
	u, err := url.Parse(resp["oauth_redirect"])
	if err != nil {
		t.Fatalf("complete: parse redirect: %v", err)
	}
	code := u.Query().Get("code")
	if code == "" {
		t.Fatalf("complete: no code in %q", resp["oauth_redirect"])
	}
	return code
}

func (f *consentFixture) redeem(clientID, redirectURI, code string) *httptest.ResponseRecorder {
	f.t.Helper()
	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {testCodeVerifier},
	}
	req := httptest.NewRequest(http.MethodPost, "/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	f.h.handleToken(rec, req)
	return rec
}

func (f *consentFixture) accessToken(clientID, redirectURI, code string) string {
	f.t.Helper()
	rec := f.redeem(clientID, redirectURI, code)
	if rec.Code != http.StatusOK {
		f.t.Fatalf("redeem %s: expected 200, got %d: %s", clientID, rec.Code, rec.Body.String())
	}
	var resp map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		f.t.Fatalf("redeem: decode: %v", err)
	}
	token, _ := resp["access_token"].(string)
	if token == "" {
		f.t.Fatalf("redeem %s: no access_token", clientID)
	}
	return token
}

// revoke is the Revoke button under Account, Connected apps.
func (f *consentFixture) revoke(clientID string) {
	f.t.Helper()
	if rec := f.revokeRequest(clientID); rec.Code != http.StatusNoContent {
		f.t.Fatalf("revoke %s: expected 204, got %d: %s", clientID, rec.Code, rec.Body.String())
	}
}

// revokeRequest sends the revoke and returns the response without judging it, so it can run off the test goroutine.
func (f *consentFixture) revokeRequest(clientID string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/users/me/connected-apps/"+clientID, nil)
	req.SetPathValue("client_id", clientID)
	req = req.WithContext(context.WithValue(req.Context(), common.UserContextKey, f.user))
	rec := httptest.NewRecorder()
	f.h.revokeConnectedApp(rec, req)
	return rec
}

// connected reports whether the client is listed under Connected apps.
func (f *consentFixture) connected(clientID string) bool {
	f.t.Helper()
	grants, err := f.grants.ListGrants(context.Background(), f.user.ID)
	if err != nil {
		f.t.Fatalf("ListGrants: %v", err)
	}
	for _, g := range grants {
		if g.ClientID == clientID {
			return true
		}
	}
	return false
}

// tokenFrom returns the access token in a successful token response.
func tokenFrom(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var resp map[string]interface{}
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("token: decode: %v", err)
	}
	token, _ := resp["access_token"].(string)
	if token == "" {
		t.Fatal("token: no access_token")
	}
	return token
}

const (
	appARedirect = "http://127.0.0.1:9991/callback"
	appBRedirect = "http://127.0.0.1:9992/callback"
)

// Allowing an app is the person's decision, so a token the person gave an app cannot be used to allow another one.
func TestAuthorizeComplete_RefusesTokenIssuedToAnApp(t *testing.T) {
	f := newConsentFixture(t)
	appA := f.register("App A", appARedirect)
	tokenA := f.accessToken(appA, appARedirect, f.approve(appA, appARedirect))

	appB := f.register("App B", appBRedirect)
	cookie := f.authorize(appB, appBRedirect, "state-for-app-b")
	rec := f.complete(tokenA, cookie, pendingID(f.pending(cookie)))

	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when an app's token allows another app, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "code=") {
		t.Fatalf("a code was issued: %s", rec.Body.String())
	}
	grants, err := f.grants.ListGrants(context.Background(), f.user.ID)
	if err != nil {
		t.Fatalf("ListGrants: %v", err)
	}
	if len(grants) != 1 || grants[0].ClientID != appA {
		t.Fatalf("expected only app A to be connected, got %+v", grants)
	}
}

// Tokens for anything other than the person themselves cannot allow an app either.
func TestAuthorizeComplete_RefusesTokensThatAreNotAPersonsSignIn(t *testing.T) {
	cases := map[string]*coreauth.Claims{
		"grant without client": {GrantID: "grant-1", RegisteredClaims: jwt.RegisteredClaims{Subject: "user-consent-1", IssuedAt: jwt.NewNumericDate(time.Now())}},
		"client without grant": {ClientID: "client-1", RegisteredClaims: jwt.RegisteredClaims{Subject: "user-consent-1", IssuedAt: jwt.NewNumericDate(time.Now())}},
		"service account":      {PrincipalType: string(coreauth.PrincipalTypeServiceAccount), RegisteredClaims: jwt.RegisteredClaims{Subject: "user-consent-1", IssuedAt: jwt.NewNumericDate(time.Now())}},
	}
	for name, claims := range cases {
		t.Run(name, func(t *testing.T) {
			f := newConsentFixture(t)
			f.h.authService = &mockAuthService{validateTokenFn: func(context.Context, string) (*coreauth.Claims, error) { return claims, nil }}
			app := f.register("App", appARedirect)
			cookie := f.authorize(app, appARedirect, "state-for-app-a")
			rec := f.complete("some-token", cookie, pendingID(f.pending(cookie)))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("expected 403, got %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// Revoking an app ends every way in it had: its own tokens and anything it was able to set up with them.
func TestRevokingAnAppLeavesNothingConnectedThroughIt(t *testing.T) {
	f := newConsentFixture(t)
	appA := f.register("App A", appARedirect)
	tokenA := f.accessToken(appA, appARedirect, f.approve(appA, appARedirect))

	// App A tries to connect app B using its own token, with nobody at the consent screen.
	appB := f.register("App B", appBRedirect)
	cookie := f.authorize(appB, appBRedirect, "state-for-app-b")
	tokens := []string{tokenA}
	if rec := f.complete(tokenA, cookie, pendingID(f.pending(cookie))); rec.Code == http.StatusOK {
		tokens = append(tokens, f.accessToken(appB, appBRedirect, codeFrom(t, rec)))
	}

	f.revoke(appA)

	grants, err := f.grants.ListGrants(context.Background(), f.user.ID)
	if err != nil {
		t.Fatalf("ListGrants: %v", err)
	}
	if len(grants) != 0 {
		t.Fatalf("expected no connected apps after revoking app A, got %+v", grants)
	}
	for _, tok := range tokens {
		if _, err := f.h.authService.ValidateToken(context.Background(), tok); err == nil {
			t.Fatalf("token %q still works after app A was revoked", tok)
		}
	}
}

// A code the app was given before the person revoked it must not bring the app back once the person has revoked it.
func TestRevokingAnAppRefusesACodeIssuedBeforeTheRevoke(t *testing.T) {
	f := newConsentFixture(t)
	appA := f.register("App A", appARedirect)
	f.accessToken(appA, appARedirect, f.approve(appA, appARedirect))

	unredeemed := f.approve(appA, appARedirect)
	f.revoke(appA)

	rec := f.redeem(appA, appARedirect, unredeemed)
	if rec.Code == http.StatusOK {
		t.Fatalf("a code issued before the revoke minted a token: %s", rec.Body.String())
	}
	var resp oauthErrorResponse
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Error != "invalid_grant" {
		t.Fatalf("expected invalid_grant, got %q (%d)", resp.Error, rec.Code)
	}
	grants, err := f.grants.ListGrants(context.Background(), f.user.ID)
	if err != nil {
		t.Fatalf("ListGrants: %v", err)
	}
	if len(grants) != 0 {
		t.Fatalf("expected app A to stay revoked, got %+v", grants)
	}

	// Asking again afterwards works as usual.
	f.accessToken(appA, appARedirect, f.approve(appA, appARedirect))
}

// Allow approves the request the screen showed. When the browser has since started another request, the approval is refused and nothing is issued.
func TestAuthorizeComplete_ApprovesOnlyTheRequestTheScreenShowed(t *testing.T) {
	f := newConsentFixture(t)
	appA := f.register("App A", appARedirect)
	appB := f.register("App B", appBRedirect)

	cookieA := f.authorize(appA, appARedirect, "state-for-app-a")
	shown := f.pending(cookieA)
	shownID, _ := shown["request_id"].(string)
	if shownID == "" {
		t.Fatal("pending: no request_id for the consent screen to send back")
	}
	if shownID == cookieA.Value {
		t.Fatal("pending: request_id must not be the session cookie value")
	}

	// Another authorize in the same browser replaces the cookie before the person clicks Allow.
	cookieB := f.authorize(appB, appBRedirect, "state-for-app-b")
	rec := f.complete(f.session, cookieB, shownID)
	if rec.Code != http.StatusConflict {
		t.Fatalf("expected 409 when the pending request changed, got %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "code=") {
		t.Fatalf("a code was issued for a request the screen did not show: %s", rec.Body.String())
	}

	// The request now waiting is still there to be shown and decided on.
	now := f.pending(cookieB)
	if now["client_id"] != appB {
		t.Fatalf("expected app B to be waiting, got %v", now["client_id"])
	}
	nowID, _ := now["request_id"].(string)
	if nowID == "" || nowID == shownID {
		t.Fatalf("expected a different request_id for app B, got %q", nowID)
	}
	rec = f.complete(f.session, cookieB, nowID)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 once the screen showed app B, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if !strings.HasPrefix(resp["oauth_redirect"], appBRedirect+"?") {
		t.Fatalf("expected a redirect to app B, got %q", resp["oauth_redirect"])
	}
}

// Allow without saying which request it approves is refused.
func TestAuthorizeComplete_RequiresTheRequestID(t *testing.T) {
	f := newConsentFixture(t)
	app := f.register("App", appARedirect)
	cookie := f.authorize(app, appARedirect, "state-for-app-a")

	rec := f.complete(f.session, cookie, "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without a request_id, got %d: %s", rec.Code, rec.Body.String())
	}
	if !pendingExists(f.h, cookie) {
		t.Fatal("a refused approval must leave the request pending")
	}
}

// pendingID is the request_id the consent screen was given, or empty when there was none.
func pendingID(p map[string]interface{}) string {
	id, _ := p["request_id"].(string)
	return id
}

// The whole revoke path against Postgres: the app's tokens stop working, a code it was given earlier cannot be redeemed and it is no longer listed.
func TestRevokingAnAppOnPostgresEndsItsTokensAndCodes(t *testing.T) {
	f := newPostgresConsentFixture(t)
	app := f.register("App A", appARedirect)
	token := f.accessToken(app, appARedirect, f.approve(app, appARedirect))
	unredeemed := f.approve(app, appARedirect)

	f.revoke(app)

	if _, err := f.h.authService.ValidateToken(context.Background(), token); err == nil {
		t.Fatal("the app's token still works after the revoke")
	}
	if rec := f.redeem(app, appARedirect, unredeemed); rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for a code issued before the revoke, got %d: %s", rec.Code, rec.Body.String())
	}
	if f.connected(app) {
		t.Fatal("the app is still listed after the revoke")
	}

	f.accessToken(app, appARedirect, f.approve(app, appARedirect))
	if !f.connected(app) {
		t.Fatal("allowing the app again after the revoke did not connect it")
	}
}

// pausingGrants runs a step just before a grant is written, to put a revoke between the token endpoint's check and its write.
type pausingGrants struct {
	marmotOAuth2.GrantRepository
	beforeRecord func()
}

func (p *pausingGrants) RecordGrant(ctx context.Context, userID string, g marmotOAuth2.Grant) (string, error) {
	if p.beforeRecord != nil {
		p.beforeRecord()
	}
	return p.GrantRepository.RecordGrant(ctx, userID, g)
}

// A revoke that has returned leaves the app disconnected, even when it lands while the app is redeeming a code it already held.
func TestRevokeDuringRedeemLeavesTheAppDisconnected(t *testing.T) {
	f := newPostgresConsentFixture(t)
	app := f.register("App A", appARedirect)
	f.accessToken(app, appARedirect, f.approve(app, appARedirect))
	code := f.approve(app, appARedirect)

	var revoked *httptest.ResponseRecorder
	f.h.oauthProvider.Grants = &pausingGrants{GrantRepository: f.grants, beforeRecord: func() { revoked = f.revokeRequest(app) }}
	redeemed := f.redeem(app, appARedirect, code)

	if revoked == nil || revoked.Code != http.StatusNoContent {
		t.Fatalf("revoke: expected 204, got %+v", revoked)
	}
	if f.connected(app) {
		t.Fatal("the app is still connected after a revoke that returned 204")
	}
	if redeemed.Code == http.StatusOK {
		if _, err := f.h.authService.ValidateToken(context.Background(), tokenFrom(t, redeemed)); err == nil {
			t.Fatal("a token redeemed alongside the revoke still works")
		}
	}
}

// Allow pressed several times at once on one request issues one code.
func TestConcurrentAllowsOnOneRequestIssueOneCode(t *testing.T) {
	for name, newFixture := range map[string]func(*testing.T) *consentFixture{"memory": newConsentFixture, "postgres": newPostgresConsentFixture} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			for run := 0; run < 10; run++ {
				app := f.register(fmt.Sprintf("App %d", run), appARedirect)
				cookie := f.authorize(app, appARedirect, "state-for-app-a")
				id := pendingID(f.pending(cookie))

				results := make([]int, 8)
				if f.warm != nil {
					f.warm(len(results) * 2)
				}
				var wg sync.WaitGroup
				start := make(chan struct{})
				for i := range results {
					wg.Add(1)
					go func(i int) {
						defer wg.Done()
						<-start
						results[i] = f.complete(f.session, cookie, id).Code
					}(i)
				}
				close(start)
				wg.Wait()

				issued := 0
				for _, code := range results {
					if code == http.StatusOK {
						issued++
					}
				}
				if issued != 1 {
					t.Fatalf("run %d: expected exactly one code, got %d (%v)", run, issued, results)
				}
			}
		})
	}
}

// A Marmot token obtained by exchanging an identity provider token is not the person at the console, so it cannot allow an app.
func TestAuthorizeComplete_RefusesTokenFromTokenExchange(t *testing.T) {
	f := newConsentFixture(t)
	f.h.oauthManager.RegisterProvider(&mockTokenExchangerProvider{
		mockOAuthProvider: mockOAuthProvider{name: "idp", typ: "oidc"},
		exchangeFn:        func(context.Context, string) (*user.User, error) { return f.user, nil },
	})
	rec := postExchange(f.h, makeExchangeForm(makeJWT("https://idp.example.com"), tokenTypeIDToken))
	if rec.Code != http.StatusOK {
		t.Fatalf("exchange: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	exchanged := tokenFrom(t, rec)

	app := f.register("App A", appARedirect)
	cookie := f.authorize(app, appARedirect, "state-for-app-a")
	if rec := f.complete(exchanged, cookie, pendingID(f.pending(cookie))); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for an exchanged token, got %d: %s", rec.Code, rec.Body.String())
	}
}
