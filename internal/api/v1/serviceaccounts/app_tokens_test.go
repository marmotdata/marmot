package serviceaccounts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/serviceaccount"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// wire applies a route's middleware to its handler the same way the server does.
func wire(t *testing.T, h *Handler, method, pattern string) http.HandlerFunc {
	t.Helper()
	for _, r := range h.Routes() {
		if r.Path != pattern || r.Method != method {
			continue
		}
		handler := r.Handler
		for i := len(r.Middleware) - 1; i >= 0; i-- {
			handler = r.Middleware[i](handler)
		}
		return handler
	}
	t.Fatalf("no route for %s %s", method, pattern)
	return nil
}

// A service account key outlives any app, so an app the person connected cannot create or rotate one; the person's own sign-in still can.
func TestAppTokensCannotCreateServiceAccountKeys(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()

	userSvc := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), userSvc)
	saSvc := serviceaccount.NewService(serviceaccount.NewPostgresRepository(db))
	h := NewHandler(saSvc, userSvc, authSvc, &config.Config{})

	admin, err := userSvc.Create(ctx, user.CreateUserInput{Username: "admin-person@example.com", Name: "Admin", Password: "the-first-password", RoleNames: []string{"admin"}})
	require.NoError(t, err)
	_, err = db.Exec(ctx, `UPDATE users SET must_change_password = false WHERE id = $1`, admin.ID)
	require.NoError(t, err)

	sa, err := saSvc.Create(ctx, serviceaccount.CreateInput{Name: "pipeline"}, &admin.ID)
	require.NoError(t, err)
	existing, err := saSvc.CreateAPIKey(ctx, sa.ID, "existing", nil)
	require.NoError(t, err)

	session, err := authSvc.GenerateToken(ctx, admin, nil)
	require.NoError(t, err)
	appToken, err := authSvc.GenerateTokenForClient(ctx, admin, "client-1", "grant-1", nil)
	require.NoError(t, err)
	exchanged, err := authSvc.GenerateTokenForClient(ctx, admin, "urn:marmot:token-exchange", "", nil)
	require.NoError(t, err)

	create := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/service-accounts/"+sa.ID+"/api-keys", strings.NewReader(`{"name":"from-somewhere"}`))
		req.Header.Set("Authorization", "Bearer "+token)
		req.SetPathValue("id", sa.ID)
		rec := httptest.NewRecorder()
		wire(t, h, http.MethodPost, "/api/v1/service-accounts/{id}/api-keys")(rec, req)
		return rec
	}
	rotate := func(token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/service-accounts/"+sa.ID+"/api-keys/"+existing.ID+"/rotate", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		req.SetPathValue("id", sa.ID)
		req.SetPathValue("keyId", existing.ID)
		rec := httptest.NewRecorder()
		wire(t, h, http.MethodPost, "/api/v1/service-accounts/{id}/api-keys/{keyId}/rotate")(rec, req)
		return rec
	}

	for name, token := range map[string]string{"app token": appToken, "exchanged token": exchanged} {
		t.Run("create with an "+name, func(t *testing.T) {
			rec := create(token)
			assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		})
		t.Run("rotate with an "+name, func(t *testing.T) {
			rec := rotate(token)
			assert.Equal(t, http.StatusForbidden, rec.Code, rec.Body.String())
		})
	}
	keys, err := saSvc.ListAPIKeys(ctx, sa.ID)
	require.NoError(t, err)
	require.Len(t, keys, 1, "no key may have been created by an app")
	assert.Equal(t, existing.ID, keys[0].ID)

	t.Run("the person's own sign-in can create a key", func(t *testing.T) {
		rec := create(session)
		assert.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	})
}
