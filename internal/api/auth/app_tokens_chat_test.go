package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	coreauth "github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

type memoryKey struct {
	coreauth.Repository
	key string
}

func (m *memoryKey) StoreSigningKey(_ context.Context, _, value string) error {
	m.key = value
	return nil
}
func (m *memoryKey) GetSigningKey(context.Context, string) (string, error) {
	if m.key == "" {
		return "", coreauth.ErrNotFound
	}
	return m.key, nil
}

// A chat token creates no credential, confirms nobody's sign-in and authorises no app.
func TestAChatTokenCreatesNoCredentialAndNoSession(t *testing.T) {
	alice := &user.User{ID: "u-1", Username: "alice", Active: true, Roles: []user.Role{{Name: "admin"}}}
	users := &mockUserService{getFn: func(context.Context, string) (*user.User, error) { u := *alice; return &u, nil }}
	svc := coreauth.NewService(&memoryKey{}, users)
	token, err := svc.GenerateChatToken(t.Context(), alice, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	request := func(ctx context.Context, method string) *http.Request {
		r := httptest.NewRequestWithContext(ctx, method, "/api/v1/users/apikeys", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		return r
	}
	inside := origin.WithAssistant(t.Context())
	w := httptest.NewRecorder()
	common.WithAuth(users, svc, &config.Config{})(func(http.ResponseWriter, *http.Request) { t.Error("it creates an API key") })(w, request(inside, http.MethodPost))
	if w.Code != http.StatusForbidden {
		t.Errorf("creating an API key = %d", w.Code)
	}
	// What a route asks for itself refuses it too, tried on a read since nothing else gets this far.
	checked, reached := false, false
	common.WithAuth(users, svc, &config.Config{})(func(w http.ResponseWriter, r *http.Request) {
		checked = true
		if !IssuedToApp(r, svc) {
			t.Error("it counts as the person's own sign-in")
		}
		if _, ok := stepUpUser(r); ok {
			t.Error("it may confirm it is them")
		}
		RefuseAppTokens(svc)(func(http.ResponseWriter, *http.Request) { reached = true })(w, r)
	})(httptest.NewRecorder(), request(inside, http.MethodGet))
	if !checked || reached {
		t.Errorf("checked %v, reached the handler %v", checked, reached)
	}

	h := newAuthorizeHandler()
	h.authService, h.userService = svc, users
	for want, ctx := range map[int]context.Context{http.StatusForbidden: inside, http.StatusUnauthorized: t.Context()} {
		w := httptest.NewRecorder()
		h.handleAuthorizeComplete(w, request(ctx, http.MethodPost))
		if w.Code != want {
			t.Errorf("allowing an app = %d, want %d", w.Code, want)
		}
	}
}
