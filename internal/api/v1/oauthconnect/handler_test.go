package oauthconnect

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	oc "github.com/marmotdata/marmot/internal/integrations/oauthconnect"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// permissionUser signs every request in with an API key and grants only the permissions it holds, recording each one asked for.
type permissionUser struct {
	user.Service
	granted map[string]bool
	asked   []string
}

func (f *permissionUser) ValidateAPIKey(_ context.Context, key string) (*user.User, error) {
	if key != "k" {
		return nil, user.ErrInvalidAPIKey
	}
	return &user.User{ID: "u", Username: "u", Active: true}, nil
}

func (f *permissionUser) HasPermission(_ context.Context, _, resource, action string) (bool, error) {
	f.asked = append(f.asked, resource+":"+action)
	return f.granted[resource+":"+action], nil
}

// Registering an OAuth app decides where Marmot sends a client secret, so it needs plugins:manage like approving the plugin; connecting is editing a pipeline; the callback is a navigation from the provider and checks only the flow cookie.
func TestRoutesNeedTheirPermission(t *testing.T) {
	want := map[string]string{
		"GET /api/v1/plugins/community/{namespace}/{name}/sign-ins":                "ingestion:view",
		"PUT /api/v1/plugins/community/{namespace}/{name}/sign-ins/{field}/app":    "plugins:manage",
		"DELETE /api/v1/plugins/community/{namespace}/{name}/sign-ins/{field}/app": "plugins:manage",
		"POST /api/v1/integrations/oauth/connect":                                  "ingestion:manage",
		"POST /api/v1/integrations/oauth/redeem":                                   "ingestion:manage",
	}
	seen := 0
	for _, route := range NewHandler(&config.Config{}, nil, nil, nil).Routes() {
		key := route.Method + " " + route.Path
		if route.Path == oc.CallbackPath {
			assert.Empty(t, route.Middleware, "the callback carries no credentials")
			continue
		}
		seen++
		permission, ok := want[key]
		if !assert.True(t, ok, "%s has no expected permission in this test", key) {
			continue
		}
		t.Run(key, func(t *testing.T) {
			path := strings.NewReplacer("{namespace}", "kelp-data", "{name}", "catalog", "{field}", "access_token").Replace(route.Path)
			mux := http.NewServeMux()
			svc := &permissionUser{granted: map[string]bool{}}
			for _, r := range NewHandler(&config.Config{}, svc, nil, nil).Routes() {
				handler := r.Handler
				for i := len(r.Middleware) - 1; i >= 0; i-- {
					handler = r.Middleware[i](handler)
				}
				mux.HandleFunc(r.Method+" "+r.Path, handler)
			}

			anonymous := httptest.NewRecorder()
			mux.ServeHTTP(anonymous, httptest.NewRequest(route.Method, path, strings.NewReader("{}")))
			assert.Equal(t, http.StatusUnauthorized, anonymous.Code)

			denied := httptest.NewRecorder()
			req := httptest.NewRequest(route.Method, path, strings.NewReader("{}"))
			req.Header.Set("X-API-Key", "k")
			mux.ServeHTTP(denied, req)
			require.Equal(t, http.StatusForbidden, denied.Code)
			assert.Equal(t, []string{permission}, svc.asked)

			svc.granted[permission] = true
			allowed := httptest.NewRecorder()
			req = httptest.NewRequest(route.Method, path, strings.NewReader("{}"))
			req.Header.Set("X-API-Key", "k")
			mux.ServeHTTP(allowed, req)
			assert.Equal(t, http.StatusServiceUnavailable, allowed.Code, "without an encryption key sign-in is unavailable")
		})
	}
	assert.Equal(t, len(want), seen)
}

type approved map[string]pluginsdk.Permissions

func (a approved) ApprovedPermissions(_ context.Context, id string) (pluginsdk.Permissions, error) {
	p, ok := a[id]
	if !ok {
		return pluginsdk.Permissions{}, fmt.Errorf("plugin %s is not approved", id)
	}
	return p, nil
}

const pluginID = "kelp-data/catalog"

func newTestHandler(t *testing.T, root string) *Handler {
	t.Helper()
	key := bytes.Repeat([]byte{7}, 32)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(t, err)
	svc := oc.New(oc.Config{DB: pgtest.TempDB(t), Encryptor: enc, EncryptionKey: key, Approvals: approved{pluginID: {
		Network: []pluginsdk.NetworkRule{{Host: "auth.example.com", Port: 443}},
		SignIn: []pluginsdk.HostSignIn{{
			Type: pluginsdk.HostSignInOAuth2, AuthorizeURL: "https://auth.example.com/authorize", TokenURL: "https://auth.example.com/token", TokenField: "access_token",
		}},
	}}})
	require.NotNil(t, svc)
	require.NoError(t, svc.SetApp(context.Background(), pluginID, "access_token", "client-1", "secret-1", "admin"))
	cfg := &config.Config{}
	cfg.Server.RootURL = root
	return NewHandler(cfg, nil, nil, svc)
}

func asUser(r *http.Request, id string) *http.Request {
	u := &user.User{ID: id, Username: "user-" + id}
	return r.WithContext(context.WithValue(r.Context(), common.UserContextKey, u))
}

func connectAs(h *Handler, userID string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(ConnectRequest{PluginID: pluginID, TokenField: "access_token"})
	w := httptest.NewRecorder()
	h.connect(w, asUser(httptest.NewRequest(http.MethodPost, oc.BasePath+"/connect", bytes.NewReader(body)), userID))
	return w
}

func TestSignInsAndConnect(t *testing.T) {
	h := newTestHandler(t, "https://marmot.example.com/")

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/plugins/community/kelp-data/catalog/sign-ins", nil)
	r.SetPathValue("namespace", "kelp-data")
	r.SetPathValue("name", "catalog")
	h.list(w, r)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), "secret-1")
	var list SignInsResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &list))
	assert.Equal(t, "https://marmot.example.com"+oc.CallbackPath, list.RedirectURI)
	require.Len(t, list.SignIns, 1)
	assert.True(t, list.SignIns[0].Configured)
	assert.Equal(t, "client-1", list.SignIns[0].ClientID)

	w = connectAs(h, "u1")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var resp ConnectResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	u, err := url.Parse(resp.URL)
	require.NoError(t, err)
	assert.Equal(t, "https://marmot.example.com"+oc.CallbackPath, u.Query().Get("redirect_uri"))
	var ck *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == cookieName {
			ck = c
		}
	}
	require.NotNil(t, ck)
	assert.True(t, ck.HttpOnly)
	assert.True(t, ck.Secure)
	assert.Equal(t, oc.BasePath, ck.Path)

	t.Run("the callback hands the code over only with the matching state", func(t *testing.T) {
		state := u.Query().Get("state")
		cb := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, oc.CallbackPath+"?code=c0de&state="+url.QueryEscape(state), nil)
		req.AddCookie(ck)
		h.callback(cb, req)
		assert.Contains(t, cb.Body.String(), "c0de")
		assert.Contains(t, cb.Body.String(), messageCallback)
		assert.Contains(t, cb.Header().Get("Content-Security-Policy"), "default-src 'none'")

		cb = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodGet, oc.CallbackPath+"?code=c0de&state=forged", nil)
		req.AddCookie(ck)
		h.callback(cb, req)
		assert.NotContains(t, cb.Body.String(), "c0de")
		assert.Contains(t, cb.Body.String(), messageError)
	})

	t.Run("redeeming as another user is refused and clears the cookie", func(t *testing.T) {
		body, _ := json.Marshal(RedeemRequest{Code: "c0de", State: u.Query().Get("state")})
		req := httptest.NewRequest(http.MethodPost, oc.BasePath+"/redeem", bytes.NewReader(body))
		req.AddCookie(ck)
		rw := httptest.NewRecorder()
		h.redeem(rw, asUser(req, "u2"))
		assert.Equal(t, http.StatusForbidden, rw.Code)
		cleared := false
		for _, c := range rw.Result().Cookies() {
			cleared = cleared || (c.Name == cookieName && c.MaxAge < 0)
		}
		assert.True(t, cleared)
	})
}

func TestConnectNeedsHTTPSAndARealUser(t *testing.T) {
	h := newTestHandler(t, "http://marmot.example.com")
	assert.Equal(t, http.StatusBadRequest, connectAs(h, "u1").Code)

	h = newTestHandler(t, "http://localhost:8080")
	assert.Equal(t, http.StatusOK, connectAs(h, "u1").Code)

	w := httptest.NewRecorder()
	body, _ := json.Marshal(ConnectRequest{PluginID: pluginID, TokenField: "access_token"})
	h.connect(w, httptest.NewRequest(http.MethodPost, oc.BasePath+"/connect", bytes.NewReader(body)))
	assert.Equal(t, http.StatusForbidden, w.Code)
}
