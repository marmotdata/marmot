package answers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/answers"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// people knows two keys: one of somebody who may view assets and one of somebody who may not.
type people struct {
	user.Service
	roles sight.Roles
}

func (people) ValidateAPIKey(_ context.Context, key string) (*user.User, error) {
	switch key {
	case "views":
		return &user.User{ID: "views", Username: "views", Active: true, Roles: []user.Role{{Name: "user", Permissions: []user.Permission{{ResourceType: "assets", Action: "view"}}}}}, nil
	case "none":
		return &user.User{ID: "none", Username: "none", Active: true}, nil
	}
	return nil, user.ErrInvalidAPIKey
}

func (people) HasPermission(_ context.Context, id, _, _ string) (bool, error) {
	return id == "views", nil
}

func (p people) GetPermissionsByRoleName(ctx context.Context, role string) ([]user.Permission, error) {
	return p.roles.GetPermissionsByRoleName(ctx, role)
}

func TestTheRoute(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, metadata, created_by) VALUES
		('a', 'orders', 'mrn://asset/table/test/orders', 'Table', '{Test}', '{}', 't'), ('b', 'orders-app', 'mrn://asset/job/test/orders-app', 'Job', '{Test}', '{}', 't')`)
	require.NoError(t, err)
	svc := people{roles: user.NewPostgresRepository(db)}
	cfg := &config.Config{}
	ask := func(cfg *config.Config, key, question, about string) *httptest.ResponseRecorder {
		h := NewHandler(answers.New(db, sight.ByPermission(svc), svc), svc, nil, cfg)
		route := h.Routes()[0]
		handler := route.Handler
		for i := len(route.Middleware) - 1; i >= 0; i-- {
			handler = route.Middleware[i](handler)
		}
		r := httptest.NewRequest(route.Method, route.Path+"?"+url.Values{"question": {question}, "about": {about}}.Encode(), nil)
		if key != "" {
			r.Header.Set("X-API-Key", key)
		}
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}

	w := ask(cfg, "views", "what", "orders")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	var got answers.Answer
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
	assert.Equal(t, "a", got.About[0].ID)

	assert.Equal(t, http.StatusUnauthorized, ask(cfg, "", "what", "orders").Code)
	assert.Equal(t, http.StatusForbidden, ask(cfg, "none", "what", "orders").Code)
	assert.Equal(t, http.StatusBadRequest, ask(cfg, "views", "whether", "orders").Code)
	assert.Equal(t, http.StatusBadRequest, ask(cfg, "views", "what", "").Code)

	id, mrn, name := ask(cfg, "views", "what", "00000000-0000-0000-0000-000000000000"), ask(cfg, "views", "what", "mrn://asset/table/test/gone"), ask(cfg, "views", "what", "zebra")
	for _, w := range []*httptest.ResponseRecorder{id, mrn, name} {
		assert.Equal(t, http.StatusNotFound, w.Code)
		assert.JSONEq(t, `{"error":"Nothing here is called that","near":[]}`, w.Body.String())
		assert.Equal(t, id.Header(), w.Header())
	}
	assert.Contains(t, ask(cfg, "views", "what", "orders-ap").Body.String(), `"near":[{"id":"b"`)

	open := &config.Config{}
	open.Auth.Anonymous.Enabled, open.Auth.Anonymous.Role = true, "user"
	visitor := ask(open, "", "what", "orders")
	require.Equal(t, http.StatusOK, visitor.Code, visitor.Body.String())
	assert.JSONEq(t, w.Body.String(), visitor.Body.String())
}
