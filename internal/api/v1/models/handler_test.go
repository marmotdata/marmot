package models

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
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
	db    *pgxpool.Pool
	users user.Service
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
		db:    db,
		users: userSvc,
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
	assert.JSONEq(t, `{"chat_model_id":"`+created.ID+`","tasks_model_id":"","chat_in_use_id":"`+created.ID+`","tasks_in_use_id":"`+created.ID+`"}`, rec.Body.String())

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
		{http.MethodPost, "/api/v1/models/offered", "/api/v1/models/offered", inputJSON(t, base, nil)},
		{http.MethodGet, "/api/v1/models/found", "/api/v1/models/found", ""},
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

// A connection and a default from the configuration can be seen and tested, and every change to them is refused with the reason.
func TestConfiguredModelsAndDefaultsAreReadOnly(t *testing.T) {
	f := newFixture(t)
	base := fakeModel(t)
	t.Setenv("GATEWAY_MODEL_KEY", secretKey)
	cfg := config.ModelsConfig{ModelConfig: config.ModelConfig{Name: "Gateway", Protocol: "openai", BaseURL: base, Model: "gpt-oss:20b", ContextTokens: 32768, APIKeyEnv: "GATEWAY_MODEL_KEY"}}
	cfg.Defaults.Chat = "Gateway"
	fromConfig, err := modelconn.FromConfig(cfg)
	require.NoError(t, err)
	require.NoError(t, f.h.service.UseConfig(context.Background(), fromConfig))
	const id = "config:gateway"

	call := func(method, pattern, path, body string, want int) string {
		rec := f.call(t, f.admin, method, "/api/v1/models"+pattern, "/api/v1/models"+path, body)
		assert.Equal(t, want, rec.Code, "%s %s: %s", method, path, rec.Body.String())
		assert.NotContains(t, rec.Body.String(), secretKey)
		return rec.Body.String()
	}
	var list ListModelsResponse
	require.NoError(t, json.Unmarshal([]byte(call(http.MethodGet, "", "", "", http.StatusOK)), &list))
	require.Len(t, list.Models, 1)
	assert.True(t, list.Models[0].ReadOnly)
	assert.True(t, list.Models[0].HasAPIKey)
	assert.Equal(t, &modelconn.APIKeySource{Type: "env", Name: "GATEWAY_MODEL_KEY"}, list.Models[0].APIKeySource)
	assert.Contains(t, call(http.MethodGet, "/{id}", "/"+id, "", http.StatusOK), "GATEWAY_MODEL_KEY")
	for pattern, path := range map[string]string{"": "", "/{id}": "/" + id} {
		rec := f.call(t, f.user, http.MethodGet, "/api/v1/models"+pattern, "/api/v1/models"+path, "")
		require.Equal(t, http.StatusOK, rec.Code)
		assert.Contains(t, rec.Body.String(), `"has_api_key":true`)
		assert.NotContains(t, rec.Body.String(), "api_key_source", "where the key comes from is only for those who manage models")
		assert.NotContains(t, rec.Body.String(), "GATEWAY_MODEL_KEY")
	}
	assert.Contains(t, call(http.MethodPost, "/{id}/test", "/"+id+"/test", "", http.StatusOK), `"ok":true`)

	const reason = "comes from Marmot's configuration"
	assert.Contains(t, call(http.MethodPut, "/{id}", "/"+id, inputJSON(t, base, nil), http.StatusConflict), reason)
	assert.Contains(t, call(http.MethodDelete, "/{id}", "/"+id, "", http.StatusConflict), reason)
	assert.Contains(t, call(http.MethodPost, "/test", "/test", inputJSON(t, base, map[string]any{"id": id, "api_key": nil}), http.StatusConflict), reason)
	call(http.MethodPost, "", "", inputJSON(t, base, map[string]any{"name": "gateway"}), http.StatusConflict)

	assert.JSONEq(t, `{"chat_model_id":"config:gateway","tasks_model_id":"","chat_from_config":true,"chat_in_use_id":"config:gateway","tasks_in_use_id":"config:gateway"}`, call(http.MethodGet, "/defaults", "/defaults", "", http.StatusOK))
	assert.Contains(t, call(http.MethodPut, "/defaults", "/defaults", `{"chat_model_id":"","tasks_model_id":""}`, http.StatusConflict), "models.defaults.chat")
	assert.JSONEq(t, `{"chat_model_id":"config:gateway","tasks_model_id":"config:gateway","chat_from_config":true,"chat_in_use_id":"config:gateway","tasks_in_use_id":"config:gateway"}`,
		call(http.MethodPut, "/defaults", "/defaults", `{"chat_model_id":"config:gateway","tasks_model_id":"config:gateway"}`, http.StatusOK))
}

func TestManagedModelsAreListedAndRefuseChanges(t *testing.T) {
	f := newFixture(t)
	body := inputJSON(t, "http://127.0.0.1:1/v1", nil)
	rec := f.call(t, f.admin, http.MethodPost, "/api/v1/models", "/api/v1/models", body)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body)
	var c modelconn.Connection
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &c))
	list := func() (out ListModelsResponse) {
		rec := f.call(t, f.user, http.MethodGet, "/api/v1/models", "/api/v1/models", "")
		require.Equal(t, http.StatusOK, rec.Code)
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		return out
	}
	assert.False(t, list().Managed)

	f.h.service.SetManaged(true)
	for _, r := range []struct{ method, pattern, path, body string }{
		{http.MethodPost, "/api/v1/models", "/api/v1/models", body},
		{http.MethodPost, "/api/v1/models/test", "/api/v1/models/test", body},
		{http.MethodPost, "/api/v1/models/offered", "/api/v1/models/offered", body},
		{http.MethodPut, "/api/v1/models/{id}", "/api/v1/models/" + c.ID, body},
		{http.MethodDelete, "/api/v1/models/{id}", "/api/v1/models/" + c.ID, ""},
	} {
		rec := f.call(t, f.admin, r.method, r.pattern, r.path, r.body)
		assert.Equal(t, http.StatusConflict, rec.Code, "%s %s", r.method, r.pattern)
		assert.Contains(t, rec.Body.String(), modelconn.ErrManaged.Error())
	}
	got := list()
	assert.True(t, got.Managed)
	assert.Len(t, got.Models, 1)
}

func TestOfferedModels(t *testing.T) {
	f := newFixture(t)
	var keys []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		keys = append(keys, r.Header.Get("Authorization"))
		_, _ = io.WriteString(w, `{"data":[{"id":"small"},{"id":"large","max_model_len":65536}]}`)
	}))
	defer srv.Close()
	ask := func(body string) (*httptest.ResponseRecorder, modelconn.Offered) {
		rec := f.call(t, f.admin, http.MethodPost, "/api/v1/models/offered", "/api/v1/models/offered", body)
		var got modelconn.Offered
		if rec.Code == http.StatusOK {
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &got))
		}
		return rec, got
	}

	rec, got := ask(`{"protocol":"openai","base_url":"` + srv.URL + `/","api_key":"` + secretKey + `"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, modelconn.Offered{Models: []modelconn.OfferedModel{{ID: "small"}, {ID: "large", ContextTokens: 65536}}, BaseURL: srv.URL + "/v1"}, got)
	assert.NotContains(t, rec.Body.String(), secretKey)

	created := f.call(t, f.admin, http.MethodPost, "/api/v1/models", "/api/v1/models", inputJSON(t, srv.URL+"/v1", nil))
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var c modelconn.Connection
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &c))
	keys = nil
	_, got = ask(`{"protocol":"openai","base_url":"` + srv.URL + `/v1","id":"` + c.ID + `"}`)
	assert.Len(t, got.Models, 2)
	assert.Equal(t, []string{"Bearer " + secretKey}, keys)

	// The stored key goes only where it was set for
	keys = nil
	rec, _ = ask(`{"protocol":"openai","base_url":"` + srv.URL + `","id":"` + c.ID + `"}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Empty(t, keys)

	rec, _ = ask(`{"protocol":"openai","base_url":"http://169.254.169.254/v1"}`)
	assert.Equal(t, http.StatusBadRequest, rec.Code)

	rec, got = ask(`{"protocol":"openai","base_url":"` + srv.URL + `/elsewhere"}`)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, got.Models)
	assert.Empty(t, got.Problem)

	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	_, got = ask(`{"protocol":"openai","base_url":"` + closed.URL + `"}`)
	assert.Equal(t, "no_answer", got.Problem)
	locked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" {
			http.NotFound(w, r)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer locked.Close()
	for _, protocol := range []string{"openai", "anthropic"} {
		_, got = ask(`{"protocol":"` + protocol + `","base_url":"` + locked.URL + `","api_key":"` + secretKey + `"}`)
		assert.Equal(t, "key_refused", got.Problem, protocol)
	}
}

// Everyone who sees a model sees that it signs in with a workload identity. Only those who manage models see the token's file, and nobody the token.
func TestAWorkloadIdentityIsShownWithoutItsToken(t *testing.T) {
	const token = "eyJmYWtl.eyJzdWIiOiJtYXJtb3QifQ.bm90LWEtc2lnbmF0dXJl"
	path := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(path, []byte(token), 0o600))
	f := newFixture(t)
	fromConfig, err := modelconn.FromConfig(config.ModelsConfig{ModelConfig: config.ModelConfig{
		Name: "Claude", Protocol: "anthropic", Model: "claude-opus-5-6", ContextTokens: 200000,
		IdentityTokenPath: path, FederationRuleID: "fdrl_01abc", OrganizationID: "9b43825e-0000-0000-0000-000000000000",
	}})
	require.NoError(t, err)
	require.NoError(t, f.h.service.UseConfig(context.Background(), fromConfig))
	for pattern, at := range map[string]string{"": "", "/{id}": "/config:claude"} {
		// The viewer first, so that hiding the path from one does not take it from the other
		viewer := f.call(t, f.user, http.MethodGet, "/api/v1/models"+pattern, "/api/v1/models"+at, "").Body.String()
		admin := f.call(t, f.admin, http.MethodGet, "/api/v1/models"+pattern, "/api/v1/models"+at, "").Body.String()
		for _, body := range []string{viewer, admin} {
			assert.Contains(t, body, `"has_api_key":false`)
			assert.Contains(t, body, `"federation_rule_id":"fdrl_01abc"`)
			assert.NotContains(t, body, token)
		}
		assert.NotContains(t, viewer, path)
		assert.NotContains(t, viewer, "identity_token_path")
		assert.Contains(t, admin, path)
	}
}

// The assistant is held to the rule for sensitive data, so it can't change it with the sign-in of the administrator it works for. Someone who may not manage models can't either.
func TestWhereSensitiveDataMayGoIsNotTheAssistantsToChange(t *testing.T) {
	f := newFixture(t)
	const path, allow = "/api/v1/models/sensitive-data", `{"allowed":"local","untraced":"allowed","continue_on":""}`
	assert.Equal(t, http.StatusForbidden, f.call(t, f.user, http.MethodPut, path, path, allow).Code)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(allow))
	f.h.setSensitiveData(rec, req.WithContext(origin.WithAssistant(req.Context())))
	assert.Equal(t, http.StatusForbidden, rec.Code)
	assert.Contains(t, f.call(t, f.admin, http.MethodGet, path, path, "").Body.String(), `"untraced":"sensitive"`)

	rec = f.call(t, f.admin, http.MethodPut, path, path, allow)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Contains(t, rec.Body.String(), `"untraced":"allowed"`)
	assert.Contains(t, rec.Body.String(), `"allowed":"local"`)
}

// The assistant is held to what was chosen for a model, so it can't change that with the sign-in of whoever it works for.
func TestTheAssistantCannotChooseWhatAModelMayHave(t *testing.T) {
	f := newFixture(t)
	c := f.connect(t, nil)
	for _, may := range []string{`"private_data":"allowed"`, `"private_data":"withheld"`, `"private_data":""`, `"location":"local"`} {
		body := `{"name":"Other","protocol":"openai","base_url":"http://localhost:1/v1","model":"kelp","context_tokens":65536,` + may + `}`
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/models", strings.NewReader(body))
		f.h.create(rec, req.WithContext(origin.WithAssistant(req.Context())))
		assert.Equal(t, http.StatusForbidden, rec.Code, may)

		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPut, "/api/v1/models/"+c.ID, strings.NewReader(body))
		req.SetPathValue("id", c.ID)
		f.h.update(rec, req.WithContext(origin.WithAssistant(req.Context())))
		assert.Equal(t, http.StatusForbidden, rec.Code, may)
	}
}
