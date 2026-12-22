package models

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/crypto"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// secretKey is a fake API key; no response or stored column may show it in clear.
const secretKey = "sk-test-not-a-real-key-4f8a2c"

type fixture struct {
	h     *Handler
	admin string
	user  string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	db := pgtest.TempDB(t)
	ctx := context.Background()
	key, err := crypto.GenerateKey()
	require.NoError(t, err)
	enc, err := crypto.NewEncryptor(key)
	require.NoError(t, err)

	userSvc := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), userSvc)
	apiKey := func(name, role string) string {
		u, err := userSvc.Create(ctx, user.CreateUserInput{Username: name + "@example.com", Name: name, Password: "a-long-password", RoleNames: []string{role}})
		require.NoError(t, err)
		_, err = db.Exec(ctx, `UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		require.NoError(t, err)
		k, err := userSvc.CreateAPIKey(ctx, u.ID, "test", nil)
		require.NoError(t, err)
		return k.Key
	}
	svc := modelconn.NewService(db, settings.NewPostgresStore(db), enc)
	return fixture{
		h:     NewHandler(svc, userSvc, authSvc, &config.Config{}),
		admin: apiKey("alex", "admin"),
		user:  apiKey("sam", "user"),
	}
}

// call sends a request through the route's middleware, as the server does, so authentication and the permission check run.
func (f fixture) call(t *testing.T, apiKey, method, pattern, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	for _, rt := range f.h.Routes() {
		if rt.Path != pattern || rt.Method != method {
			continue
		}
		handler := rt.Handler
		for i := len(rt.Middleware) - 1; i >= 0; i-- {
			handler = rt.Middleware[i](handler)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("X-API-Key", apiKey)
		req.RemoteAddr = "192.0.2.10:1234"
		if strings.Contains(pattern, "{id}") {
			parts := strings.Split(strings.TrimPrefix(path, "/api/v1/models/"), "/")
			req.SetPathValue("id", parts[0])
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec
	}
	t.Fatalf("no route for %s %s", method, pattern)
	return nil
}

// fakeModel answers like an OpenAI-compatible server and fails the test if a request arrives without the stored key.
func fakeModel(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		assert.Equal(t, "Bearer "+secretKey, r.Header.Get("Authorization"))
		_, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, `{"model":"gpt-oss:20b","choices":[{"message":{"content":"OK"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func inputJSON(t *testing.T, baseURL string, extra map[string]any) string {
	t.Helper()
	in := map[string]any{"name": "Local", "protocol": "openai", "base_url": baseURL, "model": "gpt-oss:20b", "context_tokens": 32768, "api_key": secretKey}
	for k, v := range extra {
		in[k] = v
	}
	b, err := json.Marshal(in)
	require.NoError(t, err)
	return string(b)
}

func TestAdminManagesModelsAndTheKeyNeverComesBack(t *testing.T) {
	f := newFixture(t)
	base := fakeModel(t)

	rec := f.call(t, f.admin, http.MethodPost, "/api/v1/models", "/api/v1/models", inputJSON(t, base, nil))
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), secretKey)
	var created modelconn.Connection
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	assert.True(t, created.HasAPIKey)

	bodies := []string{}
	for _, c := range []struct{ method, pattern, path, body string }{
		{http.MethodGet, "/api/v1/models", "/api/v1/models", ""},
		{http.MethodGet, "/api/v1/models/{id}", "/api/v1/models/" + created.ID, ""},
		{http.MethodPost, "/api/v1/models/{id}/test", "/api/v1/models/" + created.ID + "/test", ""},
		{http.MethodPost, "/api/v1/models/test", "/api/v1/models/test", inputJSON(t, base, map[string]any{"id": created.ID, "api_key": nil})},
		{http.MethodPut, "/api/v1/models/defaults", "/api/v1/models/defaults", `{"chat_model_id":"` + created.ID + `","tasks_model_id":""}`},
		{http.MethodPut, "/api/v1/models/{id}", "/api/v1/models/" + created.ID, inputJSON(t, base, map[string]any{"name": "Local GPU", "api_key": nil})},
	} {
		rec := f.call(t, f.admin, c.method, c.pattern, c.path, c.body)
		require.Equal(t, http.StatusOK, rec.Code, "%s %s: %s", c.method, c.path, rec.Body.String())
		bodies = append(bodies, rec.Body.String())
	}
	for _, b := range bodies {
		assert.NotContains(t, b, secretKey)
	}
	var tested modelconn.TestResult
	require.NoError(t, json.Unmarshal([]byte(bodies[2]), &tested))
	assert.True(t, tested.OK, tested.Message)
	require.NoError(t, json.Unmarshal([]byte(bodies[3]), &tested))
	assert.True(t, tested.OK, "a test of unsaved settings reuses the stored key: %s", tested.Message)

	rec = f.call(t, f.admin, http.MethodGet, "/api/v1/models/defaults", "/api/v1/models/defaults", "")
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"chat_model_id":"`+created.ID+`","tasks_model_id":""}`, rec.Body.String())

	rec = f.call(t, f.admin, http.MethodDelete, "/api/v1/models/{id}", "/api/v1/models/"+created.ID, "")
	assert.Equal(t, http.StatusNoContent, rec.Code)
	rec = f.call(t, f.admin, http.MethodGet, "/api/v1/models/{id}", "/api/v1/models/"+created.ID, "")
	assert.Equal(t, http.StatusNotFound, rec.Code)
}

func TestUserRoleCanListButNotManage(t *testing.T) {
	f := newFixture(t)
	base := fakeModel(t)
	rec := f.call(t, f.admin, http.MethodPost, "/api/v1/models", "/api/v1/models", inputJSON(t, base, nil))
	require.Equal(t, http.StatusCreated, rec.Code)
	var created modelconn.Connection
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))

	for _, c := range []struct{ method, pattern, path string }{
		{http.MethodGet, "/api/v1/models", "/api/v1/models"},
		{http.MethodGet, "/api/v1/models/{id}", "/api/v1/models/" + created.ID},
		{http.MethodGet, "/api/v1/models/defaults", "/api/v1/models/defaults"},
	} {
		rec := f.call(t, f.user, c.method, c.pattern, c.path, "")
		assert.Equal(t, http.StatusOK, rec.Code, "%s %s", c.method, c.path)
		assert.NotContains(t, rec.Body.String(), secretKey)
	}

	for _, c := range []struct{ method, pattern, path, body string }{
		{http.MethodPost, "/api/v1/models", "/api/v1/models", inputJSON(t, base, map[string]any{"name": "Other"})},
		{http.MethodPut, "/api/v1/models/{id}", "/api/v1/models/" + created.ID, inputJSON(t, base, nil)},
		{http.MethodDelete, "/api/v1/models/{id}", "/api/v1/models/" + created.ID, ""},
		{http.MethodPost, "/api/v1/models/{id}/test", "/api/v1/models/" + created.ID + "/test", ""},
		{http.MethodPost, "/api/v1/models/test", "/api/v1/models/test", inputJSON(t, base, nil)},
		{http.MethodPut, "/api/v1/models/defaults", "/api/v1/models/defaults", `{"chat_model_id":"` + created.ID + `"}`},
	} {
		rec := f.call(t, f.user, c.method, c.pattern, c.path, c.body)
		assert.Equal(t, http.StatusForbidden, rec.Code, "%s %s", c.method, c.path)
	}
}

func TestErrorsNameTheFieldAndStatus(t *testing.T) {
	f := newFixture(t)
	base := fakeModel(t)

	rec := f.call(t, f.admin, http.MethodPost, "/api/v1/models", "/api/v1/models", inputJSON(t, base, map[string]any{"context_tokens": 16384}))
	require.Equal(t, http.StatusBadRequest, rec.Code)
	var verr struct {
		Fields []struct{ Field string } `json:"fields"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &verr))
	require.Len(t, verr.Fields, 1)
	assert.Equal(t, "context_tokens", verr.Fields[0].Field)
	assert.NotContains(t, rec.Body.String(), secretKey)

	rec = f.call(t, f.admin, http.MethodPost, "/api/v1/models", "/api/v1/models", inputJSON(t, base, nil))
	require.Equal(t, http.StatusCreated, rec.Code)
	rec = f.call(t, f.admin, http.MethodPost, "/api/v1/models", "/api/v1/models", inputJSON(t, base, nil))
	assert.Equal(t, http.StatusConflict, rec.Code, "a second connection with the same name")

	rec = f.call(t, f.admin, http.MethodGet, "/api/v1/models/{id}", "/api/v1/models/not-a-uuid", "")
	assert.Equal(t, http.StatusNotFound, rec.Code)

	rec = f.call(t, f.admin, http.MethodPut, "/api/v1/models/defaults", "/api/v1/models/defaults", `{"chat_model_id":"00000000-0000-0000-0000-000000000000"}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "chat_model_id")
}

// Without server.encryption_key, saving a key is refused with a message that says what to set.
func TestKeyWithoutEncryptionIsRefused(t *testing.T) {
	f := newFixture(t)
	db := pgtest.TempDB(t)
	f.h.service = modelconn.NewService(db, settings.NewPostgresStore(db), nil)

	rec := f.call(t, f.admin, http.MethodPost, "/api/v1/models", "/api/v1/models", inputJSON(t, "http://localhost:11434/v1", nil))
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Contains(t, rec.Body.String(), "server.encryption_key")
	assert.NotContains(t, rec.Body.String(), secretKey)
}
