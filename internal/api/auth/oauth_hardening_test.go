package auth

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	coreauth "github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	marmotOAuth2 "github.com/marmotdata/marmot/internal/oauth2"
)

func registerStatus(h *Handler, redirectURI string) int {
	body := fmt.Sprintf(`{"redirect_uris":[%q],"client_name":"App"}`, redirectURI)
	req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.handleDCR(rec, req)
	return rec.Code
}

// A loopback redirect URI is shown on the consent screen, so it must say plainly where the code goes: no userinfo before the host, no fragment and a host that is literally a loopback address or localhost.
func TestDCR_LoopbackRedirectURIsMustBePlain(t *testing.T) {
	f := newConsentFixture(t)
	for _, uri := range []string{
		"http://claude.ai@127.0.0.1:9999/cb",
		"http://user:pass@localhost/cb",
		"http://127.0.0.1:1234@evil.example/cb",
		"http://127.0.0.1:9999/cb#frag",
		"http://127.0.0.1:9999/cb#",
		"http://%31%32%37.0.0.1:9999/cb",
		"http://127.0.0.1:9999/c%23b#x",
	} {
		if code := registerStatus(f.h, uri); code != http.StatusBadRequest {
			t.Errorf("%s: expected 400, got %d", uri, code)
		}
	}
	for _, uri := range []string{
		"http://127.0.0.1:9999/callback",
		"http://localhost:33418/cb?x=1",
		"http://[::1]:8080/cb",
	} {
		if code := registerStatus(f.h, uri); code != http.StatusCreated {
			t.Errorf("%s: expected 201, got %d", uri, code)
		}
	}
}

// A client registered before the rule existed still cannot have a redirect URI with userinfo shown on the consent screen.
func TestAuthorize_RefusesRedirectURIWithUserinfo(t *testing.T) {
	f := newConsentFixture(t)
	redirect := "http://claude.ai@127.0.0.1:9999/cb"
	if err := f.h.oauthProvider.Store.RegisterClient(context.Background(), &marmotOAuth2.ClientRecord{
		ID: "old-client", RedirectURIs: []string{redirect}, GrantTypes: []string{"authorization_code"}, ResponseTypes: []string{"code"}, Scopes: []string{"openid"},
	}); err != nil {
		t.Fatal(err)
	}
	params := url.Values{
		"response_type": {"code"}, "client_id": {"old-client"}, "redirect_uri": {redirect}, "state": {"state-for-old-client"},
		"code_challenge": {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}, "code_challenge_method": {"S256"}, "scope": {"openid"},
	}
	rec := httptest.NewRecorder()
	f.h.handleAuthorize(rec, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+params.Encode(), nil))
	if loc := rec.Header().Get("Location"); rec.Code == http.StatusFound && strings.Contains(loc, "oauth_pending") {
		t.Fatalf("a redirect URI with userinfo reached the consent screen: %d %s", rec.Code, loc)
	}
}

// Registration is unauthenticated, so it is rate limited per address when rate limiting is on.
func TestDCR_IsRateLimited(t *testing.T) {
	f := newConsentFixture(t)
	f.h.config.RateLimit.Enabled = true
	var register http.HandlerFunc
	for _, r := range f.h.Routes() {
		if r.Path == "/oauth/register" && r.Method == http.MethodPost {
			register = r.Handler
			for i := len(r.Middleware) - 1; i >= 0; i-- {
				register = r.Middleware[i](register)
			}
		}
	}
	codes := map[int]int{}
	for i := 0; i < 25; i++ {
		req := httptest.NewRequest(http.MethodPost, "/oauth/register", strings.NewReader(`{"redirect_uris":["http://127.0.0.1:9999/cb"]}`))
		req.RemoteAddr = "198.51.100.7:4444"
		rec := httptest.NewRecorder()
		register(rec, req)
		codes[rec.Code]++
	}
	if codes[http.StatusTooManyRequests] == 0 {
		t.Fatalf("25 registrations from one address were all accepted: %v", codes)
	}
}

// Rate limiting is off by default, so the clients registered and never signed in with are capped as well. A flood of registrations cannot block new clients: each new one is accepted and the oldest unclaimed client makes room, while one someone signed in with stays.
func TestDCR_CapsClientsNobodySignedInWith(t *testing.T) {
	f := newConsentFixture(t)
	claimed := f.register("Claimed", appARedirect)
	f.approve(claimed, appARedirect)
	first := f.register("First unclaimed", appARedirect)
	for i := 0; i < 1000; i++ {
		if code := registerStatus(f.h, appARedirect); code != http.StatusCreated {
			t.Fatalf("registration %d: expected 201, got %d", i, code)
		}
	}
	latest := f.register("Latest", appARedirect)

	if _, err := f.h.oauthProvider.Store.GetClient(context.Background(), first); err == nil {
		t.Fatal("the oldest unclaimed client was kept beyond the cap")
	}
	for _, id := range []string{claimed, latest} {
		if _, err := f.h.oauthProvider.Store.GetClient(context.Background(), id); err != nil {
			t.Fatalf("client %s was removed: %v", id, err)
		}
	}
}

// A client whose sign-in is waiting on the consent screen is not removed to make room, however many registrations arrive meanwhile.
func TestDCR_KeepsAClientWhoseSignInIsInProgress(t *testing.T) {
	f := newConsentFixture(t)
	waiting := f.register("Waiting", appARedirect)
	cookie := f.authorize(waiting, appARedirect, "state-for-waiting")
	for i := 0; i < 1001; i++ {
		if code := registerStatus(f.h, appARedirect); code != http.StatusCreated {
			t.Fatalf("registration %d: expected 201, got %d", i, code)
		}
	}
	if rec := f.complete(f.session, cookie, pendingID(f.pending(cookie))); rec.Code != http.StatusOK {
		t.Fatalf("Allow after the flood: %d %s", rec.Code, rec.Body.String())
	}
}

// RFC 9207: the authorization response names the issuer, so a client talking to several servers can tell which one answered.
func TestAuthorizationResponsesCarryTheIssuer(t *testing.T) {
	f := newConsentFixture(t)
	app := f.register("App A", appARedirect)
	cookie := f.authorize(app, appARedirect, "state-for-app-a")
	rec := f.complete(f.session, cookie, pendingID(f.pending(cookie)))
	var resp map[string]string
	if err := json.NewDecoder(rec.Body).Decode(&resp); err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(resp["oauth_redirect"])
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Query().Get("iss"); got != "http://localhost:8080" {
		t.Fatalf("success response: iss = %q, want http://localhost:8080 (%s)", got, resp["oauth_redirect"])
	}

	params := url.Values{
		"response_type": {"code"}, "client_id": {app}, "redirect_uri": {appARedirect}, "state": {"state-for-error"},
		"code_challenge": {"E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"}, "code_challenge_method": {"S256"}, "scope": {"not-a-scope"},
	}
	errRec := httptest.NewRecorder()
	f.h.handleAuthorize(errRec, httptest.NewRequest(http.MethodGet, "/oauth/authorize?"+params.Encode(), nil))
	loc, err := url.Parse(errRec.Header().Get("Location"))
	if err != nil || !strings.HasPrefix(loc.String(), appARedirect) || loc.Query().Get("error") == "" {
		t.Fatalf("expected an error redirect to the client, got %d %q", errRec.Code, errRec.Header().Get("Location"))
	}
	if got := loc.Query().Get("iss"); got != "http://localhost:8080" {
		t.Fatalf("error response: iss = %q, want http://localhost:8080 (%s)", got, loc)
	}

	metaRec := httptest.NewRecorder()
	f.h.handleASMetadata(metaRec, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	var meta map[string]interface{}
	if err := json.NewDecoder(metaRec.Body).Decode(&meta); err != nil {
		t.Fatal(err)
	}
	if meta["authorization_response_iss_parameter_supported"] != true {
		t.Fatalf("metadata does not advertise the iss parameter: %v", meta)
	}
}

// signInAt starts an ordinary sign-in at the rig's provider and returns the redirect and the cookies the browser now holds.
func signInAt(t *testing.T, rig *stepUpRig) (*url.URL, []*http.Cookie) {
	t.Helper()
	login := httptest.NewRequest(http.MethodGet, "/auth/oidc/login", nil)
	login.SetPathValue("provider", "oidc")
	rec := httptest.NewRecorder()
	rig.h.handleOAuthLogin(rec, login)
	if rec.Code != http.StatusTemporaryRedirect {
		t.Fatalf("login: %d", rec.Code)
	}
	u, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return u, rec.Result().Cookies()
}

func callbackWith(rig *stepUpRig, state string, cookies []*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?"+url.Values{"state": {state}, "code": {"c"}}.Encode(), nil)
	req.SetPathValue("provider", "oidc")
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	rig.h.handleOAuthCallback(rec, req)
	return rec
}

// Each sign-in at a provider gets its own PKCE verifier and nonce, kept by the browser that started it, and the callback is checked against that browser's.
func TestSSOSignInIsBoundToTheBrowserThatStartedIt(t *testing.T) {
	rig := ssoRig(t, nil)
	rig.idp.signIn = rig.users["u1"]

	redirect, cookies := signInAt(t, rig)
	if rig.idp.sent == nil || rig.idp.sent.Verifier == "" || rig.idp.sent.Nonce == "" {
		t.Fatalf("the authorization URL was built without a binding: %+v", rig.idp.sent)
	}
	sent := *rig.idp.sent
	for _, c := range cookies {
		if strings.Contains(c.Value, sent.Verifier) && !c.HttpOnly {
			t.Fatalf("the verifier is in a cookie scripts can read: %s", c.Name)
		}
	}

	rec := callbackWith(rig, redirect.Query().Get("state"), cookies)
	if rec.Code != http.StatusTemporaryRedirect || rig.idp.redeemed == nil || *rig.idp.redeemed != sent {
		t.Fatalf("callback: %d, checked against %+v, want %+v", rec.Code, rig.idp.redeemed, sent)
	}

	// Another sign-in gets different values.
	signInAt(t, rig)
	if *rig.idp.sent == sent {
		t.Fatal("two sign-ins share a verifier and nonce")
	}

	// A callback whose browser kept the state but not the binding is refused before the provider is asked.
	rig.idp.redeemed = nil
	redirect, cookies = signInAt(t, rig)
	var stateOnly []*http.Cookie
	for _, c := range cookies {
		if c.Name == oauthStateCookie {
			stateOnly = append(stateOnly, c)
		}
	}
	if rec := callbackWith(rig, redirect.Query().Get("state"), stateOnly); rec.Code != http.StatusBadRequest || rig.idp.redeemed != nil {
		t.Fatalf("callback without the binding: %d, provider asked: %v", rec.Code, rig.idp.redeemed != nil)
	}
}

// A step-up at a provider is bound the same way.
func TestSSOStepUpIsBoundToTheBrowserThatStartedIt(t *testing.T) {
	rig := ssoRig(t, nil)
	rig.idp.result = &coreauth.Reauthentication{User: rig.users["u1"], AuthTime: stepUpNow.Add(-20 * time.Second)}
	rig.stepUpAtProvider(t)
	if rig.idp.sent == nil || rig.idp.sent.Verifier == "" || rig.idp.sent.Nonce == "" {
		t.Fatalf("the step-up URL was built without a binding: %+v", rig.idp.sent)
	}
	if rig.idp.redeemed == nil || *rig.idp.redeemed != *rig.idp.sent {
		t.Fatalf("step-up callback checked against %+v, want %+v", rig.idp.redeemed, rig.idp.sent)
	}
}

// The token exchange does not mint a Marmot token for a deactivated member.
func TestTokenExchangeRefusesAnInactiveMember(t *testing.T) {
	f := newConsentFixture(t)
	f.user.Active = false
	f.h.oauthManager.RegisterProvider(&mockTokenExchangerProvider{
		mockOAuthProvider: mockOAuthProvider{name: "idp", typ: "oidc"},
		exchangeFn:        func(context.Context, string) (*user.User, error) { return f.user, nil },
	})
	rec := postExchange(f.h, makeExchangeForm(makeJWT("https://idp.example.com"), tokenTypeIDToken))
	if rec.Code == http.StatusOK {
		t.Fatalf("a token was minted for a deactivated member: %s", rec.Body.String())
	}
}
