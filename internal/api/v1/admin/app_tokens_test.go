package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Changing how people sign in would outlive the access of an app that made the change, so an app connected by an admin cannot do it; the admin's own sign-in still reaches the handler.
func TestAppTokensCannotChangeSignIn(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()

	userSvc := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), userSvc)
	h := NewHandler(nil, userSvc, authSvc, &config.Config{}).With(Extras{DB: db})

	admin, err := userSvc.Create(ctx, user.CreateUserInput{Username: "admin-person@example.com", Name: "Admin", Password: "the-first-password", RoleNames: []string{"admin"}})
	require.NoError(t, err)
	_, err = db.Exec(ctx, `UPDATE users SET must_change_password = false WHERE id = $1`, admin.ID)
	require.NoError(t, err)

	session, err := authSvc.GenerateToken(ctx, admin, nil)
	require.NoError(t, err)
	appToken, err := authSvc.GenerateTokenForClient(ctx, admin, "client-1", "grant-1", nil)
	require.NoError(t, err)
	exchanged, err := authSvc.GenerateTokenForClient(ctx, admin, "urn:marmot:token-exchange", "", nil)
	require.NoError(t, err)

	call := func(token, pattern, path string, pathValues map[string]string) int {
		t.Helper()
		var handler http.HandlerFunc
		for _, r := range h.Routes() {
			if r.Path == pattern && r.Method == http.MethodPut {
				handler = r.Handler
				for i := len(r.Middleware) - 1; i >= 0; i-- {
					handler = r.Middleware[i](handler)
				}
			}
		}
		require.NotNil(t, handler, "no route for PUT %s", pattern)
		req := httptest.NewRequest(http.MethodPut, path, strings.NewReader(`not json`))
		req.Header.Set("Authorization", "Bearer "+token)
		for k, v := range pathValues {
			req.SetPathValue(k, v)
		}
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec.Code
	}

	routes := []struct {
		pattern, path string
		values        map[string]string
	}{
		{"/api/v1/admin/auth/providers/{type}", "/api/v1/admin/auth/providers/okta", map[string]string{"type": "okta"}},
		{"/api/v1/admin/auth/settings", "/api/v1/admin/auth/settings", nil},
	}
	for _, rt := range routes {
		for name, token := range map[string]string{"app token": appToken, "exchanged token": exchanged} {
			t.Run(rt.pattern+" with an "+name, func(t *testing.T) {
				assert.Equal(t, http.StatusForbidden, call(token, rt.pattern, rt.path, rt.values))
			})
		}
		t.Run(rt.pattern+" with the admin's sign-in", func(t *testing.T) {
			assert.NotEqual(t, http.StatusForbidden, call(session, rt.pattern, rt.path, rt.values))
		})
	}
}
