package v1

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/marmotdata/marmot/pkg/config"
)

// newTestServer is a whole server on a fresh database, with alice, an ordinary person, signed in.
func newTestServer(t *testing.T) (s *Server, db *pgxpool.Pool, token string, call caller) {
	t.Helper()
	db = pgtest.TempDB(t)
	cfg := &config.Config{}
	cfg.Server.RootURL = "https://marmot.example.com"
	cfg.Query.Enabled = true // as it is by default
	limits := config.AgentLimitsConfig{MaxSteps: 5, MaxQueries: 5, MaxRows: 10, MaxTokens: 100_000, TimeoutSeconds: 60}
	cfg.Agents = config.AgentsConfig{Enabled: true, MaxConcurrentRuns: 1, Defaults: limits, Ceilings: limits}
	s = New(cfg, db, lookups.NewRecorder())
	t.Cleanup(s.Stop)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)

	ctx := context.Background()
	users := user.NewService(user.NewPostgresRepository(db))
	alice, err := users.Create(ctx, user.CreateUserInput{Username: "alice", Name: "Alice", Password: "a-long-password", RoleNames: []string{"user"}})
	require.NoError(t, err)
	_, err = db.Exec(ctx, `UPDATE users SET must_change_password = false WHERE id = $1`, alice.ID)
	require.NoError(t, err)
	token, err = auth.NewService(auth.NewPostgresRepository(db), users).GenerateToken(ctx, alice, nil)
	require.NoError(t, err)
	return s, db, token, signedIn(mux, token)
}

type caller = func(method, path, body string) *httptest.ResponseRecorder

// signedIn calls h as the person token signs in.
func signedIn(h http.Handler, token string) caller {
	return func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
}

// A process can hold one server, since its metrics are registered once, so these share it. The server starts with no model and one is connected while it runs.
func TestTheServerAndItsAssistant(t *testing.T) {
	s, db, token, call := newTestServer(t)
	t.Run("everything else works with no model connected", func(t *testing.T) { testNoModel(t, call) })
	t.Run("every allowed operation is served", func(t *testing.T) { testOperationsServed(t, s) })
	t.Run("asking whether a change is allowed never makes it", func(t *testing.T) { testAccessChecks(t, s, token, call) })
	t.Run("a chat token is held to its audience on every route", func(t *testing.T) { testChatTokens(t, s, db) })
	t.Run("a change that names no asset is never answered as made", func(t *testing.T) { testNoAssetNoChange(t, s, db) })
	connectFakeModel(s.modelConnections)
	t.Run("a change runs through the server once approved", func(t *testing.T) { testChangeOnceApproved(t, call) })
	t.Run("a change runs through the server once approved in a direct message", func(t *testing.T) { testChangeFromChat(t, s, db) })
	// Last, because it connects models of its own
	t.Run("sensitive data stays on the models that may have it", func(t *testing.T) { testSensitiveProof(t, s, db) })
}

func testNoModel(t *testing.T, call caller) {
	w := call(http.MethodGet, "/api/v1/assistant/status", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var st core.Status
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &st))
	assert.False(t, st.Available)
	assert.Equal(t, "no_model", st.Reason)

	w = call(http.MethodPost, "/api/v1/assistant/messages", `{"text":"who owns orders?"}`)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), `"code":"no_model"`)

	for _, path := range []string{"/api/v1/users/me", "/api/v1/assets/search?q=orders", "/api/v1/glossary/list", "/api/v1/models", "/api/v1/assistant/conversations"} {
		if w := call(http.MethodGet, path, ""); w.Code != http.StatusOK {
			t.Errorf("%s = %d %s", path, w.Code, w.Body)
		}
	}
}

// The assistant's changes go through the server's own routes as the person, and only once they approve.
func testChangeOnceApproved(t *testing.T, call caller) {
	theme := func() string {
		w := call(http.MethodGet, "/api/v1/users/me", "")
		var me struct {
			Preferences map[string]any `json:"preferences"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &me))
		s, _ := me.Preferences["theme"].(string)
		return s
	}

	w := call(http.MethodPost, "/api/v1/assistant/messages", `{"text":"dark mode please"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, w.Flushed, "a turn streams as it happens")
	stream := w.Body.String()
	assert.Contains(t, stream, `"connection":"Stand-in for development"`)
	id := regexp.MustCompile(`"action_id":"([^"]+)"`).FindStringSubmatch(stream)
	require.NotNil(t, id, stream)
	assert.NotEqual(t, "dark", theme(), "nothing changes before the person approves")

	w = call(http.MethodPost, "/api/v1/assistant/actions/"+id[1]+"/approve", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "dark", theme())
}

// Alice may change her own settings and may not tag assets. Asking about either answers from the route's own checks and does neither.
func testAccessChecks(t *testing.T, s *Server, token string, call caller) {
	ask := signedIn(s.AccessChecks(), token)
	assert.Equal(t, http.StatusNoContent, ask(http.MethodPut, "/api/v1/users/preferences", `{"preferences":{"theme":"dark"}}`).Code)
	assert.NotContains(t, call(http.MethodGet, "/api/v1/users/me", "").Body.String(), `"theme":"dark"`)
	assert.Equal(t, http.StatusForbidden, ask(http.MethodPost, "/api/v1/assets/tags/a1", `{"tag":"pii"}`).Code)
	assert.Equal(t, http.StatusUnauthorized, signedIn(s.AccessChecks(), "not-a-token")(http.MethodPut, "/api/v1/users/preferences", `{}`).Code)

	assert.Equal(t, http.StatusForbidden, ask(http.MethodGet, "/api/v1/query/sources", "").Code, "she may not query, which is how the assistant knows why it has no tool for it")

	// The answer is the server's own for every change the assistant can ask for
	_, ops, err := core.Operations()
	require.NoError(t, err)
	param := regexp.MustCompile(`\{[^}]*\}`)
	for _, op := range ops {
		if op.Effect == core.EffectRead {
			continue
		}
		path := param.ReplaceAllString(op.Path, uuid.NewString())
		if got := ask(op.Method, path, "{}").Code; got != http.StatusNoContent && got != http.StatusForbidden {
			t.Errorf("%s: asking whether alice may do it answered %d", op.Name, got)
		} else if real := call(op.Method, path, "{}").Code; (got == http.StatusForbidden) != (real == http.StatusForbidden) {
			t.Errorf("%s: asked %d, made %d", op.Name, got, real)
		}
	}
}

// Whatever checks a route has, asking about it never reaches what the route does.
func TestAskingAboutARouteNeverRunsIt(t *testing.T) {
	ran := 0
	writes := func(w http.ResponseWriter, _ *http.Request) { ran++; w.WriteHeader(http.StatusOK) }
	gate := func(status int) func(http.HandlerFunc) http.HandlerFunc {
		return func(next http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				if status != 0 {
					w.WriteHeader(status)
					return
				}
				next(w, r)
			}
		}
	}
	type gates = []func(http.HandlerFunc) http.HandlerFunc
	ask := signedIn(accessChecks([]common.Route{
		{Path: "/open", Method: http.MethodPost, Handler: writes},
		{Path: "/may/{id}", Method: http.MethodPost, Handler: writes, Middleware: gates{gate(0), gate(0)}},
		{Path: "/may-not/{id}", Method: http.MethodPost, Handler: writes, Middleware: gates{gate(0), gate(http.StatusForbidden)}},
		{Path: "/expired", Method: http.MethodPost, Handler: writes, Middleware: gates{gate(http.StatusUnauthorized), gate(http.StatusForbidden)}},
	}), "token")
	for path, want := range map[string]int{
		"/open": http.StatusNoContent, "/open/": http.StatusNoContent, "/may/a1": http.StatusNoContent, "/may-not/a1": http.StatusForbidden, "/may-not/a1/": http.StatusForbidden,
		"/expired": http.StatusUnauthorized, "/nowhere": http.StatusNotFound,
	} {
		assert.Equal(t, want, ask(http.MethodPost, path, `{}`).Code, path)
	}
	assert.Equal(t, http.StatusMethodNotAllowed, ask(http.MethodDelete, "/open", "").Code)
	assert.Zero(t, ran)
}

// An operation the server does not serve would be offered to the model and always fail.
func testOperationsServed(t *testing.T, s *Server) {
	param := regexp.MustCompile(`\{[^}]*\}`)
	shape := func(method, path string) string {
		return method + " " + param.ReplaceAllString(strings.TrimSuffix(path, "/"), "{}")
	}
	served := map[string]bool{}
	for _, h := range s.handlers {
		for _, r := range h.Routes() {
			served[shape(r.Method, r.Path)] = true
		}
	}
	_, ops, err := core.Operations()
	require.NoError(t, err)
	require.NotEmpty(t, ops)
	for _, op := range ops {
		if !served[shape(op.Method, op.Path)] {
			t.Errorf("%s: the server has no %s %s", op.Name, op.Method, op.Path)
		}
	}
}

func TestTheStandInModelIsConnectedOnlyWhenAsked(t *testing.T) {
	db := pgtest.TempDB(t)
	for value, want := range map[string]bool{"": false, "1": false, "true": true} {
		t.Setenv(fakeModelEnv, value)
		store := settings.NewPostgresStore(db)
		svc := newAssistant(&config.Config{}, db, modelconn.NewService(db, store, nil), store, nil, nil)
		t.Cleanup(svc.Stop)
		st, err := svc.Status(t.Context())
		require.NoError(t, err)
		assert.Equal(t, want, st.Available, "%s=%q", fakeModelEnv, value)
	}
}
