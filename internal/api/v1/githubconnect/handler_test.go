package githubconnect

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/user"
	gh "github.com/marmotdata/marmot/internal/integrations/githubconnect"
	"github.com/marmotdata/marmot/pkg/config"
)

const testGrant = "mgg1.cGF5bG9hZA.bWFj"

type fakeBroker struct {
	returnURL string
	state     string
	write     bool
	redeemed  []string
	redeemErr error
}

func (f *fakeBroker) Session(_ context.Context, returnURL, clientState string, write bool) (string, error) {
	f.returnURL, f.state, f.write = returnURL, clientState, write
	return "https://github.broker.example/connect?s=sealed", nil
}

func (f *fakeBroker) Token(context.Context, string, bool) (*gh.Token, error) {
	return nil, errors.New("not used")
}

func (f *fakeBroker) GrantPrefix() string { return "mgg1." }

func (f *fakeBroker) Redeem(_ context.Context, code string) (*gh.Redemption, error) {
	f.redeemed = append(f.redeemed, code)
	if f.redeemErr != nil {
		return nil, f.redeemErr
	}
	return &gh.Redemption{
		Grant:             testGrant,
		Installation:      gh.Installation{ID: 123, Account: "acme", AccountType: "Organization"},
		Repositories:      2,
		WriteRepositories: 1,
	}, nil
}

func newTestHandler(t *testing.T) (*Handler, *fakeBroker) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Server.RootURL = "https://acme.example/"
	fb := &fakeBroker{}
	h := NewHandler(cfg, nil, nil, &gh.Providers{Fallback: fb}, nil, bytes.Repeat([]byte{7}, 32))
	return h, fb
}

func asUser(r *http.Request, id string) *http.Request {
	u := &user.User{ID: id, Username: "user-" + id}
	return r.WithContext(context.WithValue(r.Context(), common.UserContextKey, u))
}

// startConnect runs connect as userID and returns the cookie it set.
func startConnect(t *testing.T, h *Handler, userID string) *http.Cookie {
	t.Helper()
	w := httptest.NewRecorder()
	h.connect(w, asUser(httptest.NewRequest(http.MethodPost, basePath+"/connect", nil), userID))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			return c
		}
	}
	t.Fatal("connect set no cookie")
	return nil
}

func redeemAs(h *Handler, userID string, ck *http.Cookie, code, state string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(RedeemRequest{Code: code, State: state})
	r := httptest.NewRequest(http.MethodPost, basePath+"/redeem", bytes.NewReader(body))
	if ck != nil {
		r.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	h.redeem(w, asUser(r, userID))
	return w
}

func TestStatus(t *testing.T) {
	h, _ := newTestHandler(t)
	w := httptest.NewRecorder()
	h.status(w, httptest.NewRequest(http.MethodGet, basePath, nil))
	assert.JSONEq(t, `{"available":true,"kind":"marmot","can_set_up":false}`, w.Body.String())

	off := NewHandler(&config.Config{}, nil, nil, nil, nil, nil)
	w = httptest.NewRecorder()
	off.status(w, httptest.NewRequest(http.MethodGet, basePath, nil))
	assert.JSONEq(t, `{"available":false,"kind":"","can_set_up":false}`, w.Body.String())
}

func TestConnect(t *testing.T) {
	h, fb := newTestHandler(t)
	w := httptest.NewRecorder()
	h.connect(w, asUser(httptest.NewRequest(http.MethodPost, basePath+"/connect", nil), "u1"))
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"url":"https://github.broker.example/connect?s=sealed"}`, w.Body.String())

	assert.Equal(t, "https://acme.example/api/v1/integrations/github/callback", fb.returnURL)
	assert.Len(t, fb.state, 43, "32 random bytes, base64url without padding")
	assert.False(t, fb.write)

	cookies := w.Result().Cookies()
	require.Len(t, cookies, 1)
	c := cookies[0]
	assert.Equal(t, cookieName, c.Name)
	assert.Equal(t, basePath, c.Path)
	assert.Equal(t, 600, c.MaxAge)
	assert.True(t, c.Secure)
	assert.True(t, c.HttpOnly)
	assert.Equal(t, http.SameSiteLaxMode, c.SameSite)
	assert.NotContains(t, c.Value, fb.state, "the state is encoded, not readable as is")
}

func TestConnectNeedsHTTPS(t *testing.T) {
	h, _ := newTestHandler(t)
	h.cfg.Server.RootURL = "http://acme.example"
	w := httptest.NewRecorder()
	h.connect(w, asUser(httptest.NewRequest(http.MethodPost, basePath+"/connect", nil), "u1"))
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestConnectNeedsRealUser(t *testing.T) {
	h, _ := newTestHandler(t)
	r := httptest.NewRequest(http.MethodPost, basePath+"/connect", nil)
	r = r.WithContext(context.WithValue(r.Context(), common.UserContextKey, &user.User{ID: "x", Username: "anonymous"}))
	w := httptest.NewRecorder()
	h.connect(w, r)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func TestUnavailableRefuses(t *testing.T) {
	h := NewHandler(&config.Config{}, nil, nil, &gh.Providers{}, nil, bytes.Repeat([]byte{7}, 32))
	w := httptest.NewRecorder()
	h.connect(w, asUser(httptest.NewRequest(http.MethodPost, basePath+"/connect", nil), "u1"))
	assert.Equal(t, http.StatusNotFound, w.Code)
}

func TestRedeem(t *testing.T) {
	h, fb := newTestHandler(t)
	ck := startConnect(t, h, "u1")

	w := redeemAs(h, "u1", ck, "sealed-code", fb.state)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"grant":"`+testGrant+`","installation":{"id":123,"account":"acme","account_type":"Organization"},"repositories":2,"write_repositories":1}`, w.Body.String())
	assert.Equal(t, []string{"sealed-code"}, fb.redeemed)
	assertCookieCleared(t, w)

	// Single use: the browser no longer holds the cookie.
	w = redeemAs(h, "u1", nil, "sealed-code", fb.state)
	assert.Equal(t, http.StatusForbidden, w.Code)
}

func assertCookieCleared(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			assert.Equal(t, -1, c.MaxAge)
			assert.Empty(t, c.Value)
			return
		}
	}
	t.Fatal("cookie not cleared")
}

func TestRedeemRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		user   string
		cookie func(h *Handler, ck *http.Cookie) *http.Cookie
		state  func(state string) string
		later  time.Duration
	}{
		"state mismatch": {state: func(s string) string { return s[:len(s)-1] + "x" }},
		"other user":     {user: "u2"},
		"missing cookie": {cookie: func(*Handler, *http.Cookie) *http.Cookie { return nil }},
		"expired":        {later: 11 * time.Minute},
		"tampered cookie": {cookie: func(h *Handler, ck *http.Cookie) *http.Cookie {
			// Another user's claims under this cookie's signature.
			_, sig, _ := strings.Cut(ck.Value, ".")
			forged := h.sealState(stateClaims{State: "s", User: "u2", Expires: time.Now().Add(time.Hour).Unix()})
			fp, _, _ := strings.Cut(forged, ".")
			return &http.Cookie{Name: cookieName, Value: fp + "." + sig}
		}},
		"cookie from another key": {cookie: func(*Handler, *http.Cookie) *http.Cookie {
			other := NewHandler(&config.Config{}, nil, nil, nil, nil, bytes.Repeat([]byte{8}, 32))
			return &http.Cookie{Name: cookieName, Value: other.sealState(stateClaims{State: "s", User: "u1", Expires: time.Now().Add(time.Hour).Unix()})}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h, fb := newTestHandler(t)
			ck := startConnect(t, h, "u1")
			if tc.cookie != nil {
				ck = tc.cookie(h, ck)
			}
			state := fb.state
			if tc.state != nil {
				state = tc.state(state)
			}
			if tc.later > 0 {
				h.now = func() time.Time { return time.Now().Add(tc.later) }
			}
			u := "u1"
			if tc.user != "" {
				u = tc.user
			}
			w := redeemAs(h, u, ck, "sealed-code", state)
			assert.Equal(t, http.StatusForbidden, w.Code)
			assert.Empty(t, fb.redeemed, "the broker is never asked")
			assert.NotContains(t, w.Body.String(), testGrant)
			assertCookieCleared(t, w)
		})
	}
}

func TestRedeemBrokerErrorLeaksNothing(t *testing.T) {
	h, fb := newTestHandler(t)
	ck := startConnect(t, h, "u1")
	fb.redeemErr = errors.New("github broker: redeem: HTTP 400: result for " + testGrant)

	w := redeemAs(h, "u1", ck, "sealed-code", fb.state)
	assert.Equal(t, http.StatusBadGateway, w.Code)
	assert.NotContains(t, w.Body.String(), testGrant)
	assert.NotContains(t, w.Body.String(), "sealed-code")
	assertCookieCleared(t, w)
}

func callback(h *Handler, ck *http.Cookie, query string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, callbackPath+"?"+query, nil)
	if ck != nil {
		r.AddCookie(ck)
	}
	w := httptest.NewRecorder()
	h.callback(w, r)
	return w
}

func TestCallbackHandsCodeToOpener(t *testing.T) {
	h, fb := newTestHandler(t)
	ck := startConnect(t, h, "u1")

	w := callback(h, ck, "code=sealed-code&state="+fb.state)
	require.Equal(t, http.StatusOK, w.Code)
	body := w.Body.String()
	assert.Contains(t, body, messageCallback)
	assert.Contains(t, body, "sealed-code")
	assert.Empty(t, fb.redeemed, "the callback never redeems")

	hdr := w.Header()
	assert.Equal(t, "no-referrer", hdr.Get("Referrer-Policy"))
	assert.Equal(t, "no-store", hdr.Get("Cache-Control"))
	assert.Contains(t, hdr.Get("Content-Security-Policy"), "default-src 'none'")
	assert.Contains(t, hdr.Get("Content-Security-Policy"), "script-src 'sha256-")
	assert.NotContains(t, hdr.Get("Content-Security-Policy"), "unsafe-inline")
	// The cookie stays for the redemption.
	assert.Empty(t, w.Result().Cookies())
}

func TestCallbackRefusals(t *testing.T) {
	h, fb := newTestHandler(t)
	ck := startConnect(t, h, "u1")
	for name, tc := range map[string]struct {
		cookie *http.Cookie
		query  string
	}{
		"state mismatch": {ck, "code=c&state=" + fb.state + "x"},
		"missing cookie": {nil, "code=c&state=" + fb.state},
		"missing code":   {ck, "state=" + fb.state},
		"broker error":   {ck, "error=access_denied&state=" + fb.state},
	} {
		t.Run(name, func(t *testing.T) {
			w := callback(h, tc.cookie, tc.query)
			assert.Equal(t, http.StatusOK, w.Code)
			assert.Contains(t, w.Body.String(), messageError)
			assert.NotContains(t, w.Body.String(), messageCallback)
		})
	}
}

func TestCallbackEscapesValues(t *testing.T) {
	h, fb := newTestHandler(t)
	ck := startConnect(t, h, "u1")
	evil := `"><script>alert(1)</script>`
	r := httptest.NewRequest(http.MethodGet, callbackPath, nil)
	q := r.URL.Query()
	q.Set("code", evil)
	q.Set("state", fb.state)
	r.URL.RawQuery = q.Encode()
	r.AddCookie(ck)
	w := httptest.NewRecorder()
	h.callback(w, r)

	body := w.Body.String()
	assert.Contains(t, body, messageCallback)
	assert.NotContains(t, body, "<script>alert(1)")
	assert.Equal(t, 1, strings.Count(body, "<script>"), "only the page's own script")
}

// The instance's own App may come back to a Marmot on this machine over plain http, which GitHub allows for loopback addresses only; the cookie is then not Secure, or the browser would drop it.
func TestConnectAllowsLoopbackHTTPForTheInstanceApp(t *testing.T) {
	fa := &fakeApp{configured: true}
	cfg := &config.Config{}
	cfg.Server.RootURL = "http://localhost:8080"
	h := NewHandler(cfg, nil, nil, &gh.Providers{App: fa}, nil, bytes.Repeat([]byte{7}, 32))
	w := httptest.NewRecorder()
	h.connect(w, asUser(httptest.NewRequest(http.MethodPost, basePath+"/connect", nil), "u1"))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "http://localhost:8080/api/v1/integrations/github/callback", fa.returnURL)
	assert.False(t, w.Result().Cookies()[0].Secure)

	// Marmot's own App, through Marmot Cloud, never comes back over http.
	h = NewHandler(cfg, nil, nil, &gh.Providers{Fallback: &fakeBroker{}}, nil, bytes.Repeat([]byte{7}, 32))
	w = httptest.NewRecorder()
	h.connect(w, asUser(httptest.NewRequest(http.MethodPost, basePath+"/connect", nil), "u1"))
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Nor does any other host.
	cfg.Server.RootURL = "http://marmot.internal"
	h = NewHandler(cfg, nil, nil, &gh.Providers{App: fa}, nil, bytes.Repeat([]byte{7}, 32))
	w = httptest.NewRecorder()
	h.connect(w, asUser(httptest.NewRequest(http.MethodPost, basePath+"/connect", nil), "u1"))
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestStatusPrefersTheInstanceApp(t *testing.T) {
	fa := &fakeApp{configured: true}
	h := NewHandler(&config.Config{}, nil, nil, &gh.Providers{App: fa, Fallback: &fakeBroker{}}, nil, bytes.Repeat([]byte{7}, 32))
	w := httptest.NewRecorder()
	h.status(w, httptest.NewRequest(http.MethodGet, basePath, nil))
	assert.JSONEq(t, `{"available":true,"kind":"app","can_set_up":false}`, w.Body.String())

	fa.configured = false
	w = httptest.NewRecorder()
	h.status(w, httptest.NewRequest(http.MethodGet, basePath, nil))
	assert.JSONEq(t, `{"available":true,"kind":"marmot","can_set_up":false}`, w.Body.String())
}

type fakeApp struct {
	fakeBroker
	configured bool
}

func (f *fakeApp) Configured(context.Context) (bool, error) { return f.configured, nil }

func (f *fakeApp) GrantPrefix() string { return "mga1." }
