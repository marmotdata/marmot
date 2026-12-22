package assistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	core "github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/llm/llmtest"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

type fixture struct {
	db                *pgxpool.Pool
	mux               *http.ServeMux
	alice, bob, admin string
	aliceKey          string
}

func newFixture(t *testing.T, contextTokens int, replies ...any) fixture {
	t.Helper()
	db := pgtest.TempDB(t)
	ctx := context.Background()
	users := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), users)
	f := fixture{db: db, mux: http.NewServeMux()}
	signIn := func(name, role string) (token, apiKey string) {
		u, err := users.Create(ctx, user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{role}})
		require.NoError(t, err)
		_, err = db.Exec(ctx, `UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		require.NoError(t, err)
		token, err = authSvc.GenerateToken(ctx, u, nil)
		require.NoError(t, err)
		k, err := users.CreateAPIKey(ctx, u.ID, "test", nil)
		require.NoError(t, err)
		return token, k.Key
	}
	f.alice, f.aliceKey = signIn("alice", "user")
	f.bob, _ = signIn("bob", "user")
	f.admin, _ = signIn("ada", "admin")

	store := settings.NewPostgresStore(db)
	models := modelconn.NewService(db, store, nil)
	model := &llmtest.Scripted{Replies: replies}
	require.NoError(t, models.AddProvided(modelconn.Provided{
		Connection: modelconn.Connection{ID: "scripted", Name: "Scripted", ContextTokens: contextTokens},
		Build:      func(modelconn.Purpose) (llm.ChatModel, error) { return model, nil },
	}))
	svc := core.New(db, models, core.Config{}).WithSettings(store)
	svc.SetAPI(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"id":"a1","name":"orders"}`)) }))
	for _, rt := range NewHandler(svc, users, authSvc, &config.Config{}).Routes() {
		h := rt.Handler
		for i := len(rt.Middleware) - 1; i >= 0; i-- {
			h = rt.Middleware[i](h)
		}
		f.mux.HandleFunc(rt.Method+" "+rt.Path, h)
	}
	return f
}

func (f fixture) call(token, method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if strings.Count(token, ".") == 2 {
		r.Header.Set("Authorization", "Bearer "+token)
	} else {
		r.Header.Set("X-API-Key", token)
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func code(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var e ErrorResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &e), w.Body.String())
	return e.Code
}

// A conversation is its person's alone: to anyone else, an administrator included, it is not there.
func TestAConversationIsItsPersonsAlone(t *testing.T) {
	f := newFixture(t, 200_000,
		&llm.Reply{Calls: []llm.ToolCall{{ID: "c1", Name: "call_api", Input: json.RawMessage(`{"operation":"postAssetsTagsID","path_params":{"id":"a1"},"body":{"tag":"pii"}}`)}}, Stop: llm.StopToolUse},
	)
	w := f.call(f.alice, http.MethodPost, "/api/v1/assistant/messages", `{"text":"tag orders pii"}`)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var conversation, action string
	require.NoError(t, f.db.QueryRow(t.Context(), `SELECT id::text FROM assistant_conversations`).Scan(&conversation))
	require.NoError(t, f.db.QueryRow(t.Context(), `SELECT id::text FROM assistant_actions`).Scan(&action))

	for who, token := range map[string]string{"another user": f.bob, "an administrator": f.admin} {
		for _, c := range []struct{ method, path, body string }{
			{http.MethodGet, "/api/v1/assistant/conversations/" + conversation, ""},
			{http.MethodPatch, "/api/v1/assistant/conversations/" + conversation, `{"title":"mine"}`},
			{http.MethodDelete, "/api/v1/assistant/conversations/" + conversation, ""},
			{http.MethodPost, "/api/v1/assistant/messages", `{"conversation_id":"` + conversation + `","text":"hello"}`},
			{http.MethodPost, "/api/v1/assistant/actions/" + action + "/approve", ""},
			{http.MethodPost, "/api/v1/assistant/actions/" + action + "/reject", ""},
			{http.MethodPost, "/api/v1/assistant/actions/" + action + "/undo", ""},
		} {
			if w := f.call(token, c.method, c.path, c.body); w.Code != http.StatusNotFound {
				t.Errorf("%s: %s %s = %d %s", who, c.method, c.path, w.Code, w.Body)
			}
		}
		w := f.call(token, http.MethodGet, "/api/v1/assistant/conversations", "")
		assert.Contains(t, w.Body.String(), `"total":0`, who)
	}
	w = f.call(f.alice, http.MethodGet, "/api/v1/assistant/conversations/"+conversation, "")
	assert.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), `"status":"pending"`)
}

func TestRefusalsHaveACodeAndStoreNothing(t *testing.T) {
	f := newFixture(t, 9_000)
	w := f.call(f.alice, http.MethodPost, "/api/v1/assistant/messages", `{"text":"use postgres://admin:hunter2secret@db/orders"}`)
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Equal(t, "secret_refused", code(t, w))
	assert.NotContains(t, w.Body.String(), "hunter2secret")

	w = f.call(f.alice, http.MethodPost, "/api/v1/assistant/messages", `{"text":"who owns orders?"}`)
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Equal(t, "context_too_small", code(t, w))
	assert.Contains(t, w.Body.String(), "Model Scripted has a 9000-token context window")

	var n int
	require.NoError(t, f.db.QueryRow(t.Context(), `SELECT (SELECT COUNT(*) FROM assistant_conversations) + (SELECT COUNT(*) FROM assistant_messages) + (SELECT COUNT(*) FROM assistant_turns)`).Scan(&n))
	assert.Zero(t, n)
}

func TestTheAssistantNeedsItsPermissionAndAnOwnSignIn(t *testing.T) {
	f := newFixture(t, 200_000)
	assert.Equal(t, http.StatusOK, f.call(f.alice, http.MethodGet, "/api/v1/assistant/status", "").Code)
	assert.Equal(t, http.StatusForbidden, f.call(f.alice, http.MethodGet, "/api/v1/assistant/settings", "").Code)
	assert.Equal(t, http.StatusOK, f.call(f.admin, http.MethodGet, "/api/v1/assistant/settings", "").Code)
	w := f.call(f.aliceKey, http.MethodGet, "/api/v1/assistant/status", "")
	assert.Equal(t, http.StatusForbidden, w.Code)
	assert.Equal(t, "own_sign_in_required", code(t, w))

	_, err := f.db.Exec(t.Context(), `DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE name = 'use_assistant')`)
	require.NoError(t, err)
	assert.Equal(t, http.StatusForbidden, f.call(f.alice, http.MethodGet, "/api/v1/assistant/status", "").Code)
}
