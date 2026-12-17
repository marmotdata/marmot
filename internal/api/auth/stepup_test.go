package auth

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	coreauth "github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	marmotOAuth2 "github.com/marmotdata/marmot/internal/oauth2"
	"github.com/marmotdata/marmot/pkg/config"
)

// fakeSignInProvider is a configured sign-in provider. With reauth set it can demand a fresh sign-in, and answers the step-up callback with result.
type fakeSignInProvider struct {
	typ, name string
	result    *coreauth.Reauthentication
	err       error
	// signIn answers an ordinary sign-in when set.
	signIn *user.User
	// sent is the binding the last authorization URL was built with, and redeemed the one the last callback was checked against.
	sent, redeemed *coreauth.LoginBinding
}

func (p *fakeSignInProvider) GetAuthURL(state string, b coreauth.LoginBinding) string {
	p.sent = &b
	return "https://idp.example/auth?state=" + state
}
func (p *fakeSignInProvider) HandleCallback(_ context.Context, _ string, b coreauth.LoginBinding) (*user.User, error) {
	p.redeemed = &b
	if p.signIn != nil {
		return p.signIn, nil
	}
	return nil, errors.New("an ordinary sign-in was not expected")
}
func (p *fakeSignInProvider) Name() string { return p.name }
func (p *fakeSignInProvider) Type() string { return p.typ }

type fakeReauthProvider struct{ fakeSignInProvider }

func (p *fakeReauthProvider) ReauthURL(state string, b coreauth.LoginBinding) string {
	p.sent = &b
	return "https://idp.example/auth?prompt=login&state=" + state
}
func (p *fakeReauthProvider) Reauthenticate(_ context.Context, _ string, b coreauth.LoginBinding) (*coreauth.Reauthentication, error) {
	p.redeemed = &b
	return p.result, p.err
}

var stepUpNow = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

type stepUpRig struct {
	h          *Handler
	users      map[string]*user.User
	pwOK       map[string]bool
	minted     []string
	lastMethod string
	idp        *fakeReauthProvider
	manager    *coreauth.OAuthManager
}

func newStepUpRig(t *testing.T) *stepUpRig {
	t.Helper()
	rig := &stepUpRig{users: map[string]*user.User{}, pwOK: map[string]bool{}, manager: coreauth.NewOAuthManager()}
	cfg := &config.Config{}
	cfg.Server.RootURL = "https://marmot.example.com"
	userSvc := &mockUserService{
		getFn: func(_ context.Context, id string) (*user.User, error) {
			if u, ok := rig.users[id]; ok {
				return u, nil
			}
			return nil, user.ErrUserNotFound
		},
		passwordSignInFn: func(_ context.Context, id string) (bool, error) { return rig.pwOK[id], nil },
		authenticateFn: func(_ context.Context, username, password string) (*user.User, error) {
			for _, u := range rig.users {
				if u.Username != username {
					continue
				}
				switch password {
				case "right":
					return u, nil
				case "off":
					return nil, user.ErrPasswordSignInDisabled
				}
			}
			return nil, user.ErrInvalidPassword
		},
	}
	authSvc := &mockAuthService{
		generateTokenFn: func(_ context.Context, u *user.User, prefs map[string]interface{}) (string, error) {
			rig.minted = append(rig.minted, u.ID)
			rig.lastMethod, _ = prefs["auth_method"].(string)
			return "fresh-token-for-" + u.ID, nil
		},
		validateTokenFn: func(_ context.Context, token string) (*coreauth.Claims, error) {
			sub, ok := strings.CutPrefix(token, "session-")
			if !ok {
				return nil, coreauth.ErrInvalidToken
			}
			return &coreauth.Claims{RegisteredClaims: jwt.RegisteredClaims{Subject: sub, IssuedAt: jwt.NewNumericDate(stepUpNow.Add(-time.Hour))}}, nil
		},
	}
	rig.h = &Handler{
		authService:   authSvc,
		userService:   userSvc,
		oauthManager:  rig.manager,
		oauthProvider: marmotOAuth2.NewProvider([]byte("test-secret-key-for-step-up-----"), marmotOAuth2.NewMemoryRepository()),
		config:        cfg,
		now:           func() time.Time { return stepUpNow },
	}
	return rig
}

func (rig *stepUpRig) addUser(id, name string, identities ...string) *user.User {
	u := &user.User{ID: id, Username: id + "@example.com", Name: name, Active: true}
	for _, p := range identities {
		u.Identities = append(u.Identities, user.UserIdentity{Provider: p, ProviderUserID: id + "-at-" + p})
	}
	rig.users[id] = u
	return u
}

// call runs a step-up API route through its middleware, as the server mounts it.
func (rig *stepUpRig) call(t *testing.T, method, path, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	for _, route := range rig.h.stepUpRoutes() {
		if route.Path != path || route.Method != method {
			continue
		}
		handler := route.Handler
		for i := len(route.Middleware) - 1; i >= 0; i-- {
			handler = route.Middleware[i](handler)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}
	t.Fatalf("no route %s %s", method, path)
	return nil
}

func (rig *stepUpRig) methods(t *testing.T, userID string) StepUpMethodsResponse {
	t.Helper()
	rec := rig.call(t, http.MethodGet, "/api/v1/auth/step-up/methods", "session-"+userID, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("methods: %d %s", rec.Code, rec.Body.String())
	}
	var out StepUpMethodsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return out
}

func describe(methods []StepUpMethod) string {
	var parts []string
	for _, m := range methods {
		if m.Type == StepUpMethodPassword {
			parts = append(parts, "password")
			continue
		}
		parts = append(parts, m.Provider+"="+m.Name)
	}
	return strings.Join(parts, ",")
}

func TestStepUpMethods(t *testing.T) {
	cases := []struct {
		name       string
		providers  []coreauth.OAuthProvider
		identities []string
		password   bool
		want       string
	}{
		{name: "local account only", password: true, want: "password"},
		{
			name:       "single sign-on only, under the operator's name for it",
			providers:  []coreauth.OAuthProvider{&fakeReauthProvider{fakeSignInProvider{typ: "oidc", name: "Acme Okta"}}},
			identities: []string{"oidc"},
			want:       "oidc=Acme Okta",
		},
		{
			name: "both, the identity provider first and a password last",
			providers: []coreauth.OAuthProvider{
				&fakeReauthProvider{fakeSignInProvider{typ: "github", name: "GitHub"}},
				&fakeReauthProvider{fakeSignInProvider{typ: "oidc", name: "Acme Okta"}},
			},
			identities: []string{"github", "oidc"},
			password:   true,
			want:       "oidc=Acme Okta,github=GitHub,password",
		},
		{
			name:      "a provider the person has no identity at is not offered",
			providers: []coreauth.OAuthProvider{&fakeReauthProvider{fakeSignInProvider{typ: "oidc", name: "Acme Okta"}}},
			password:  true,
			want:      "password",
		},
		{
			name:       "an identity at a provider that is not configured is not offered",
			identities: []string{"google"},
			password:   true,
			want:       "password",
		},
		{
			name:       "a provider that cannot demand a fresh sign-in is not offered",
			providers:  []coreauth.OAuthProvider{&fakeSignInProvider{typ: "oidc", name: "Acme Okta"}},
			identities: []string{"oidc"},
			want:       "",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := newStepUpRig(t)
			for _, p := range tc.providers {
				rig.manager.RegisterProvider(p)
			}
			rig.addUser("u1", "Ada Lovelace", tc.identities...)
			rig.pwOK["u1"] = tc.password

			got := rig.methods(t, "u1")
			if d := describe(got.Methods); d != tc.want {
				t.Fatalf("methods = %q, want %q", d, tc.want)
			}
			if got.Name != "Ada Lovelace" {
				t.Fatalf("name = %q", got.Name)
			}
		})
	}
}

func TestStepUpMethodsNameFallsBackToUsername(t *testing.T) {
	rig := newStepUpRig(t)
	rig.addUser("u1", "")
	if got := rig.methods(t, "u1"); got.Name != "u1@example.com" {
		t.Fatalf("name = %q, want the username", got.Name)
	}
}

func TestStepUpNeedsASession(t *testing.T) {
	rig := newStepUpRig(t)
	rig.addUser("u1", "Ada")
	if rec := rig.call(t, http.MethodGet, "/api/v1/auth/step-up/methods", "", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("no sign-in: %d, want 401", rec.Code)
	}
}

func TestStepUpPassword(t *testing.T) {
	rig := newStepUpRig(t)
	rig.addUser("u1", "Ada")
	rig.addUser("u2", "Bob")

	rec := rig.call(t, http.MethodPost, "/api/v1/auth/step-up/password", "session-u1", `{"password":"right"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("right password: %d %s", rec.Code, rec.Body.String())
	}
	var tok StepUpTokenResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &tok)
	if tok.AccessToken != "fresh-token-for-u1" || len(rig.minted) != 1 {
		t.Fatalf("token %q, minted %v", tok.AccessToken, rig.minted)
	}

	for _, tc := range []struct{ password, code string }{{"wrong", CodeWrongPassword}, {"off", CodePasswordSignInOff}} {
		rec := rig.call(t, http.MethodPost, "/api/v1/auth/step-up/password", "session-u2", `{"password":"`+tc.password+`"}`)
		// A 401 would sign the person out of the session that asked.
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s: %d, want 403", tc.password, rec.Code)
		}
		var e StepUpErrorResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		if e.Code != tc.code {
			t.Fatalf("%s: code %q, want %q", tc.password, e.Code, tc.code)
		}
	}
	if len(rig.minted) != 1 {
		t.Fatalf("a refused password minted a token: %v", rig.minted)
	}

	if rec := rig.call(t, http.MethodPost, "/api/v1/auth/step-up/password", "session-u1", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty password: %d, want 400", rec.Code)
	}
}

// A sign-in window asks for the session as a handoff, so the page that opened it redeems it and no token passes between windows.
func TestStepUpPasswordHandoff(t *testing.T) {
	rig := newStepUpRig(t)
	rig.addUser("u1", "Ada")

	rec := rig.call(t, http.MethodPost, "/api/v1/auth/step-up/password", "session-u1", `{"password":"right","handoff":true}`)
	if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
		t.Fatalf("right password: %d %q, want 204 and no body", rec.Code, rec.Body.String())
	}
	if !handoffCookie(rec) {
		t.Fatal("no login handoff")
	}
	if len(rig.minted) != 0 {
		t.Fatalf("a token was minted before the handoff was redeemed: %v", rig.minted)
	}

	rec = rig.call(t, http.MethodPost, "/api/v1/auth/step-up/password", "session-u1", `{"password":"wrong","handoff":true}`)
	if rec.Code != http.StatusForbidden || handoffCookie(rec) {
		t.Fatalf("wrong password: %d, handoff %v", rec.Code, handoffCookie(rec))
	}
}

func TestStepUpPasswordIsRateLimitedLikeSignIn(t *testing.T) {
	rig := newStepUpRig(t)
	rig.h.config.RateLimit.Enabled = true
	rig.addUser("u-ratelimit", "Ada")

	for i := 0; i < 10; i++ {
		if rec := rig.call(t, http.MethodPost, "/api/v1/auth/step-up/password", "session-u-ratelimit", `{"password":"wrong"}`); rec.Code != http.StatusForbidden {
			t.Fatalf("attempt %d: %d, want 403", i+1, rec.Code)
		}
	}
	if rec := rig.call(t, http.MethodPost, "/api/v1/auth/step-up/password", "session-u-ratelimit", `{"password":"right"}`); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("eleventh attempt: %d, want 429", rec.Code)
	}
}

// ssoRig is a person linked to an OIDC provider whose step-up callback answers with result.
func ssoRig(t *testing.T, result *coreauth.Reauthentication) *stepUpRig {
	t.Helper()
	rig := newStepUpRig(t)
	rig.idp = &fakeReauthProvider{fakeSignInProvider{typ: "oidc", name: "Acme Okta", result: result}}
	rig.manager.RegisterProvider(rig.idp)
	rig.addUser("u1", "Ada", "oidc")
	rig.addUser("u2", "Bob", "oidc")
	return rig
}

// stepUpAtProvider starts a step-up as u1 and follows it to the provider's callback, returning that response.
func (rig *stepUpRig) stepUpAtProvider(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	return rig.stepUpAtProviderWith(t, `{"provider":"oidc"}`)
}

// stepUpAtProviderWith is stepUpAtProvider started with body.
func (rig *stepUpRig) stepUpAtProviderWith(t *testing.T, body string) *httptest.ResponseRecorder {
	t.Helper()
	rec := rig.call(t, http.MethodPost, "/api/v1/auth/step-up/sso", "session-u1", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("start: %d %s", rec.Code, rec.Body.String())
	}
	var start StepUpSSOResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &start)
	if !strings.HasPrefix(start.URL, "/auth/oidc/login?step_up=") {
		t.Fatalf("url = %q", start.URL)
	}

	login := httptest.NewRequest(http.MethodGet, start.URL, nil)
	login.SetPathValue("provider", "oidc")
	loginRec := httptest.NewRecorder()
	rig.h.handleOAuthLogin(loginRec, login)
	if loginRec.Code != http.StatusTemporaryRedirect || !strings.Contains(loginRec.Header().Get("Location"), "prompt=login") {
		t.Fatalf("login: %d to %q, want a redirect asking for a fresh sign-in", loginRec.Code, loginRec.Header().Get("Location"))
	}
	redirect, _ := url.Parse(loginRec.Header().Get("Location"))

	callback := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?"+url.Values{"state": {redirect.Query().Get("state")}, "code": {"c"}}.Encode(), nil)
	callback.SetPathValue("provider", "oidc")
	for _, c := range loginRec.Result().Cookies() {
		callback.AddCookie(c)
	}
	callbackRec := httptest.NewRecorder()
	rig.h.handleOAuthCallback(callbackRec, callback)
	return callbackRec
}

func handoffCookie(rec *httptest.ResponseRecorder) bool {
	for _, c := range rec.Result().Cookies() {
		if c.Name == loginHandoffCookieName && c.Value != "" {
			return true
		}
	}
	return false
}

func TestStepUpSSOFreshSignInHandsOff(t *testing.T) {
	rig := ssoRig(t, nil)
	rig.idp.result = &coreauth.Reauthentication{User: rig.users["u1"], AuthTime: stepUpNow.Add(-20 * time.Second)}

	rec := rig.stepUpAtProvider(t)
	if rec.Code != http.StatusTemporaryRedirect || rec.Header().Get("Location") != stepUpDonePath {
		t.Fatalf("callback: %d to %q, want %s", rec.Code, rec.Header().Get("Location"), stepUpDonePath)
	}
	if !handoffCookie(rec) {
		t.Fatal("a fresh sign-in got no login handoff")
	}
}

func TestStepUpSSORefusals(t *testing.T) {
	cases := []struct {
		name   string
		result func(rig *stepUpRig) *coreauth.Reauthentication
		reason string
	}{
		{"someone else signed in", func(rig *stepUpRig) *coreauth.Reauthentication {
			return &coreauth.Reauthentication{User: rig.users["u2"], AuthTime: stepUpNow}
		}, stepUpOtherUser},
		{"the provider reused an old sign-in", func(rig *stepUpRig) *coreauth.Reauthentication {
			return &coreauth.Reauthentication{User: rig.users["u1"], AuthTime: stepUpNow.Add(-10 * time.Minute)}
		}, stepUpStale},
		{"a sign-in dated in the future", func(rig *stepUpRig) *coreauth.Reauthentication {
			return &coreauth.Reauthentication{User: rig.users["u1"], AuthTime: stepUpNow.Add(10 * time.Minute)}
		}, stepUpStale},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rig := ssoRig(t, nil)
			rig.idp.result = tc.result(rig)
			rec := rig.stepUpAtProvider(t)
			want := stepUpDonePath + "?error=" + tc.reason
			if rec.Header().Get("Location") != want {
				t.Fatalf("callback to %q, want %q", rec.Header().Get("Location"), want)
			}
			if handoffCookie(rec) {
				t.Fatal("a refused step-up got a login handoff")
			}
		})
	}
}

// A provider that does not report when the person authenticated is relied on to have honoured prompt=login.
func TestStepUpSSOWithoutAuthTime(t *testing.T) {
	rig := ssoRig(t, nil)
	rig.idp.result = &coreauth.Reauthentication{User: rig.users["u1"]}
	if rec := rig.stepUpAtProvider(t); rec.Header().Get("Location") != stepUpDonePath || !handoffCookie(rec) {
		t.Fatalf("callback to %q", rec.Header().Get("Location"))
	}
}

func TestStepUpSSOProviderMustBeTheirs(t *testing.T) {
	rig := ssoRig(t, nil)
	rig.addUser("u3", "Cy")
	if rec := rig.call(t, http.MethodPost, "/api/v1/auth/step-up/sso", "session-u3", `{"provider":"oidc"}`); rec.Code != http.StatusForbidden {
		t.Fatalf("unlinked provider: %d, want 403", rec.Code)
	}
}

func TestStepUpTicketIsSingleUse(t *testing.T) {
	rig := ssoRig(t, nil)
	rig.idp.result = &coreauth.Reauthentication{User: rig.users["u1"], AuthTime: stepUpNow}
	rec := rig.call(t, http.MethodPost, "/api/v1/auth/step-up/sso", "session-u1", `{"provider":"oidc"}`)
	var start StepUpSSOResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &start)
	u, _ := url.Parse(start.URL)
	ticket := u.Query().Get("step_up")
	// The browser that started the step-up holds its sign-in binding too.
	binding := coreauth.NewLoginBinding()

	callback := func() string {
		req := httptest.NewRequest(http.MethodGet, "/auth/oidc/callback?state=s&code=c", nil)
		req.SetPathValue("provider", "oidc")
		req.AddCookie(&http.Cookie{Name: oauthStateCookie, Value: "s"})
		req.AddCookie(&http.Cookie{Name: stepUpCookie, Value: ticket})
		req.AddCookie(&http.Cookie{Name: oauthBindingCookie, Value: binding.Verifier + "." + binding.Nonce})
		rec := httptest.NewRecorder()
		rig.h.handleOAuthCallback(rec, req)
		return rec.Header().Get("Location")
	}
	if got := callback(); got != stepUpDonePath {
		t.Fatalf("first use to %q", got)
	}
	if got := callback(); got != stepUpDonePath+"?error="+stepUpFailed {
		t.Fatalf("replayed ticket to %q, want a refusal", got)
	}
}

// A sign-in started after an abandoned step-up must not be taken for one.
func TestOrdinarySignInClearsStepUp(t *testing.T) {
	rig := ssoRig(t, nil)
	req := httptest.NewRequest(http.MethodGet, "/auth/oidc/login", nil)
	req.SetPathValue("provider", "oidc")
	rec := httptest.NewRecorder()
	rig.h.handleOAuthLogin(rec, req)
	for _, c := range rec.Result().Cookies() {
		if c.Name == stepUpCookie && c.MaxAge < 0 {
			return
		}
	}
	t.Fatal("an ordinary sign-in left the step-up cookie in place")
}

func TestStepUpDonePageIsLockedDown(t *testing.T) {
	rig := newStepUpRig(t)
	rec := httptest.NewRecorder()
	rig.h.handleStepUpDone(rec, httptest.NewRequest(http.MethodGet, stepUpDonePath, nil))
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "script-src 'sha256-") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("CSP = %q", csp)
	}
	if !strings.Contains(rec.Body.String(), stepUpDoneScript) {
		t.Fatal("the page does not carry the script its CSP allows")
	}
}

func TestSafeReturnPath(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"/confirm", true},
		{"/confirm?for=approve&name=Roll+back+checkout-api", true},
		{"/tasks/t1/proposals/p1?tab=preview#evidence", true},
		{"/", true},
		{"", false},
		{"confirm", false},
		{"https://evil.example/confirm", false},
		{"//evil.example/confirm", false},
		{"/\\evil.example", false},
		{"/confirm\\..\\x", false},
		{"/%2F/evil.example", false},
		{"/%2f%2fevil.example", false},
		{"javascript:alert(1)", false},
		{"/confirm\nLocation: https://evil.example", false},
		{"/confirm\t", false},
		{"/api/v1/users/sign-out", false},
		{"/auth/oidc/login", false},
		{"/AUTH/exchange", false},
		{"/oauth/authorize", false},
		{"/mcp", false},
		{"/" + strings.Repeat("a", 2048), false},
	} {
		if got := SafeReturnPath(tc.path); got != tc.want {
			t.Errorf("SafeReturnPath(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestWithStepUpOutcome(t *testing.T) {
	for in, want := range map[string]string{
		"/confirm":                  "/confirm?step_up=done",
		"/confirm?for=password":     "/confirm?for=password&step_up=done",
		"/confirm?for=password#top": "/confirm?for=password&step_up=done#top",
		"/confirm#top":              "/confirm?step_up=done#top",
	} {
		if got := withStepUpOutcome(in, stepUpDone); got != want {
			t.Errorf("withStepUpOutcome(%q) = %q, want %q", in, got, want)
		}
	}
}

// A step-up that names where to come back to ends there, with the outcome, rather than on the page that tells an opener.
func TestStepUpSSOComesBackToReturnTo(t *testing.T) {
	rig := ssoRig(t, nil)
	rig.idp.result = &coreauth.Reauthentication{User: rig.users["u1"], AuthTime: stepUpNow}
	rec := rig.stepUpAtProviderWith(t, `{"provider":"oidc","return_to":"/confirm?for=password"}`)
	if got := rec.Header().Get("Location"); got != "/confirm?for=password&step_up=done" {
		t.Fatalf("callback to %q", got)
	}
	if !handoffCookie(rec) {
		t.Fatal("a fresh sign-in got no login handoff")
	}

	rig = ssoRig(t, nil)
	rig.idp.result = &coreauth.Reauthentication{User: rig.users["u2"], AuthTime: stepUpNow}
	rec = rig.stepUpAtProviderWith(t, `{"provider":"oidc","return_to":"/confirm?for=password"}`)
	if got := rec.Header().Get("Location"); got != "/confirm?for=password&step_up="+stepUpOtherUser {
		t.Fatalf("someone else signed in, callback to %q", got)
	}
	if handoffCookie(rec) {
		t.Fatal("a refused step-up got a login handoff")
	}
}

func TestStepUpSSORefusesAReturnToOffThisOrigin(t *testing.T) {
	rig := ssoRig(t, nil)
	for _, to := range []string{"https://evil.example/", "//evil.example/", "/\\\\evil.example", "/auth/exchange"} {
		body, _ := json.Marshal(StepUpSSORequest{Provider: "oidc", ReturnTo: to})
		if rec := rig.call(t, http.MethodPost, "/api/v1/auth/step-up/sso", "session-u1", string(body)); rec.Code != http.StatusBadRequest {
			t.Errorf("return_to %q: %d, want 400", to, rec.Code)
		}
	}
}
