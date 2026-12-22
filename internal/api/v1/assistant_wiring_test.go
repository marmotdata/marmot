package v1

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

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
func newTestServer(t *testing.T) (*Server, func(method, path, body string) *httptest.ResponseRecorder) {
	t.Helper()
	db := pgtest.TempDB(t)
	cfg := &config.Config{}
	cfg.Server.RootURL = "https://marmot.example.com"
	cfg.Query.Enabled = true // as it is by default
	s := New(cfg, db, lookups.NewRecorder())
	t.Cleanup(s.Stop)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)

	ctx := context.Background()
	users := user.NewService(user.NewPostgresRepository(db))
	alice, err := users.Create(ctx, user.CreateUserInput{Username: "alice", Name: "Alice", Password: "a-long-password", RoleNames: []string{"user"}})
	require.NoError(t, err)
	_, err = db.Exec(ctx, `UPDATE users SET must_change_password = false WHERE id = $1`, alice.ID)
	require.NoError(t, err)
	token, err := auth.NewService(auth.NewPostgresRepository(db), users).GenerateToken(ctx, alice, nil)
	require.NoError(t, err)
	return s, func(method, path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
}

// A process can hold one server, since its metrics are registered once, so these share it. The server starts with no model and one is connected while it runs.
func TestTheServerAndItsAssistant(t *testing.T) {
	s, call := newTestServer(t)
	t.Run("everything else works with no model connected", func(t *testing.T) { testNoModel(t, call) })
	t.Run("every allowed operation is served", func(t *testing.T) { testOperationsServed(t, s) })
	connectFakeModel(s.modelConnections)
	t.Run("a change runs through the server once approved", func(t *testing.T) { testChangeOnceApproved(t, call) })
}

type caller = func(method, path, body string) *httptest.ResponseRecorder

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
		svc := newAssistant(&config.Config{}, db, modelconn.NewService(db, store, nil), store)
		t.Cleanup(svc.Stop)
		st, err := svc.Status(t.Context())
		require.NoError(t, err)
		assert.Equal(t, want, st.Available, "%s=%q", fakeModelEnv, value)
	}
}
