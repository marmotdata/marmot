package common

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// oneUser is a user service that knows one person, and says they hold every permission when asked by id, as RequirePermission does.
type oneUser struct {
	mockUserService
	u *user.User
}

func (o *oneUser) Get(context.Context, string) (*user.User, error) { u := *o.u; return &u, nil }
func (o *oneUser) HasPermission(context.Context, string, string, string) (bool, error) {
	return true, nil
}

// oneKey keeps the signing key in memory.
type oneKey struct {
	auth.Repository
	key string
}

func (m *oneKey) StoreSigningKey(_ context.Context, _, value string) error { m.key = value; return nil }
func (m *oneKey) GetSigningKey(context.Context, string) (string, error) {
	if m.key == "" {
		return "", auth.ErrNotFound
	}
	return m.key, nil
}

type audienceFunc func() (auth.Principal, error)

func (f audienceFunc) Audience(context.Context, string) (auth.Principal, error) { return f() }

func withAudience(t *testing.T, a auth.AudienceResolver) {
	t.Helper()
	old := globalAudience
	SetAudienceResolver(a)
	t.Cleanup(func() { SetAudienceResolver(old) })
}

func person(id string, permissions ...user.Permission) *user.User {
	return &user.User{ID: id, Username: id, Active: true, Roles: []user.Role{{Name: "user", Permissions: permissions}}}
}

var (
	viewAssets   = user.Permission{ResourceType: "assets", Action: "view"}
	manageAssets = user.Permission{ResourceType: "assets", Action: "manage"}
)

func TestOnlyAChatTokenMakesAChatCaller(t *testing.T) {
	cfg := &config.Config{}
	alice := person("alice", viewAssets, manageAssets)
	users := &oneUser{u: alice}
	svc := auth.NewService(&oneKey{}, users)
	ctx := t.Context()
	withAudience(t, audienceFunc(func() (auth.Principal, error) { return auth.NewUserPrincipal(person("team", viewAssets)), nil }))
	mint := func(team string) string {
		token, err := svc.GenerateChatToken(ctx, alice, team, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	direct, channel := mint(""), mint(uuid.NewString())

	p, cred, status := AuthenticateChatToken(ctx, users, svc, cfg, direct)
	if status != http.StatusOK || auth.IsNarrowed(p) || cred.Type != auth.CredentialChat || cred.AuthMethod != auth.AuthMethodChat || !p.HasPermission("assets", "manage") {
		t.Fatalf("a direct message = %v %+v %d", p, cred, status)
	}
	p, cred, status = AuthenticateChatToken(ctx, users, svc, cfg, channel)
	if status != http.StatusOK || !auth.IsNarrowed(p) || cred.Type != auth.CredentialChat || p.HasPermission("assets", "manage") || !p.HasPermission("assets", "view") {
		t.Fatalf("a channel = %v %+v %d", p, cred, status)
	}

	refused := func(name, token string, cfg *config.Config) {
		t.Helper()
		if p, cred, status := AuthenticateChatToken(ctx, users, svc, cfg, token); status == http.StatusOK || p != nil || cred != (auth.Credential{}) {
			t.Errorf("%s = %v %+v %d", name, p, cred, status)
		}
	}
	session, err := svc.GenerateToken(ctx, alice, nil)
	if err != nil {
		t.Fatal(err)
	}
	app, err := svc.GenerateTokenForClient(ctx, alice, "claude", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	anonymous := &config.Config{}
	anonymous.Auth.Anonymous.Enabled = true
	refused("nothing", "", anonymous)
	refused("no token", "not-a-token", anonymous)
	refused("a session", session, cfg)
	refused("an app's token", app, cfg)

	totp := &config.Config{}
	totp.Auth.TOTP.Required = true
	refused("a person two-factor sign-in cannot be checked for", direct, totp)
	alice.MustChangePassword = true
	refused("a person who has to choose a new password", direct, cfg)
	alice.MustChangePassword = false

	withAudience(t, audienceFunc(func() (auth.Principal, error) { return nil, errors.New("database down") }))
	refused("a channel whose audience cannot be read", channel, cfg)
	withAudience(t, nil)
	refused("a channel with nothing to say who its audience is", channel, cfg)

	alice.Active = false
	refused("someone deactivated", direct, cfg)
}

// A chat token that arrives over the network is refused before anything else is asked about it, and one inside the process is never a sign-in.
func TestAChatTokenIsNeverASession(t *testing.T) {
	alice := person("alice", viewAssets)
	users := &oneUser{u: alice}
	svc := auth.NewService(&oneKey{}, users)
	token, err := svc.GenerateChatToken(t.Context(), alice, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	send := func(ctx context.Context, cfg *config.Config, wrap func(http.HandlerFunc) http.HandlerFunc) (int, bool) {
		reached := false
		h := WithAuth(users, svc, cfg)(wrap(func(_ http.ResponseWriter, r *http.Request) {
			reached = true
			if SignedInRecently(r, svc, time.Now()) {
				t.Error("it counts as a recent sign-in")
			}
			// Nor would it with the mark of the assistant taken off.
			if SignedInRecently(r.WithContext(context.WithoutCancel(outOf(r.Context()))), svc, time.Now()) {
				t.Error("it counts as a recent sign-in outside the assistant")
			}
		}))
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/assets/summary", nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h(w, r)
		return w.Code, reached
	}
	as := func(next http.HandlerFunc) http.HandlerFunc { return next }
	inside := origin.WithAssistant(t.Context())
	if code, reached := send(inside, &config.Config{}, as); code != http.StatusOK || !reached {
		t.Fatalf("inside = %d", code)
	}
	anonymous := &config.Config{}
	anonymous.Auth.Anonymous.Enabled = true
	for _, cfg := range []*config.Config{{}, anonymous} {
		if code, reached := send(t.Context(), cfg, as); code != http.StatusUnauthorized || reached {
			t.Errorf("over the network = %d, reached %v", code, reached)
		}
	}
	for _, method := range []string{"", auth.AuthMethodLocal, auth.AuthMethodSSO, auth.AuthMethodChat} {
		if code, reached := send(inside, &config.Config{}, RequireJWTSession(method)); code != http.StatusForbidden || reached {
			t.Errorf("a route for a session (%q) = %d, reached %v", method, code, reached)
		}
	}
}

// outOf is ctx's principal and credential without the assistant's mark.
func outOf(ctx context.Context) context.Context {
	p, _ := PrincipalFromContext(ctx)
	c, _ := CredentialFromContext(ctx)
	return withCredential(setPrincipalContext(context.Background(), p), c)
}

// RequirePermission asks the database about the person, who may do everything here, so only the audience is left to refuse.
func TestAPermissionTheAudienceLacksIsRefusedWhateverThePersonHolds(t *testing.T) {
	alice := person("alice", viewAssets, manageAssets)
	users := &oneUser{u: alice}
	svc := auth.NewService(&oneKey{}, users)
	withAudience(t, audienceFunc(func() (auth.Principal, error) { return auth.NewUserPrincipal(person("team", viewAssets)), nil }))
	token, err := svc.GenerateChatToken(t.Context(), alice, uuid.NewString(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		method, path, action string
		want                 int
	}{
		{"GET", "/api/v1/assets/summary", "view", http.StatusOK},
		{"GET", "/api/v1/assets", "view", http.StatusOK},
		{"GET", "/api/v1/answers", "view", http.StatusOK},
		{"GET", "/api/v1/home", "view", http.StatusForbidden},
		{"POST", "/api/v1/assets/tags/1", "manage", http.StatusForbidden},
		{"GET", "/api/v1/users/me", "view", http.StatusForbidden},
		{"GET", "/api/v1/notifications", "view", http.StatusForbidden},
		{"GET", "/api/v1/assetsother", "view", http.StatusForbidden},
		{"GET", "/api/v1/assets/../users/me", "manage", http.StatusForbidden},
		{"GET", "/api/v1/tasks", "view", http.StatusForbidden},
		{"GET", "/assets", "view", http.StatusForbidden},
	} {
		h := WithAuth(users, svc, &config.Config{})(RequirePermission(users, "assets", c.action)(func(http.ResponseWriter, *http.Request) {}))
		r := httptest.NewRequestWithContext(origin.WithAssistant(t.Context()), c.method, c.path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h(w, r)
		if w.Code != c.want {
			t.Errorf("%s %s for %s = %d, want %d", c.method, c.path, c.action, w.Code, c.want)
		}
	}
}

// A chat token sends only what the assistant may ask for, by the route that matched and not by what the path looks like.
func TestAChatTokenChangesOnlyWhatTheAssistantMayAskFor(t *testing.T) {
	alice := person("alice", viewAssets, manageAssets)
	users := &oneUser{u: alice}
	svc := auth.NewService(&oneKey{}, users)
	token, err := svc.GenerateChatToken(t.Context(), alice, "", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	old := chatWrites
	t.Cleanup(func() { chatWrites = old })
	try := func(method, path string) int {
		mux := http.NewServeMux()
		h := WithAuth(users, svc, &config.Config{})(func(http.ResponseWriter, *http.Request) {})
		for _, pattern := range []string{"/api/v1/assets/{assetId}", "/api/v1/assets/{assetId}/{$}", "/api/v1/assets/keys", "PUT /api/v1/teams/{id}", "/api/v1/mcp"} {
			mux.HandleFunc(pattern, h)
		}
		r := httptest.NewRequestWithContext(origin.WithAssistant(t.Context()), method, path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Code
	}
	check := func(method, path string, want int) {
		t.Helper()
		if got := try(method, path); got != want {
			t.Errorf("%s %s = %d, want %d", method, path, got, want)
		}
	}
	chatWrites = nil
	check("PUT", "/api/v1/assets/1", http.StatusForbidden)
	check("GET", "/api/v1/assets/1", http.StatusOK)
	check("POST", "/api/v1/mcp", http.StatusOK)
	SetChatWrites([]Route{{Method: "PUT", Path: "/api/v1/assets/{id}"}, {Method: "PUT", Path: "/api/v1/teams/{id}"}})
	check("PUT", "/api/v1/assets/1", http.StatusOK)
	check("PUT", "/api/v1/assets/1/", http.StatusOK)
	check("PUT", "/api/v1/teams/1", http.StatusOK)
	check("PUT", "/api/v1/assets/keys", http.StatusForbidden)
	check("DELETE", "/api/v1/assets/1", http.StatusForbidden)
	check("POST", "/api/v1/assets/1", http.StatusForbidden)
}
