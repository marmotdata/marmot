package users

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

// A body in the wrong shape is refused instead of answering OK having changed nothing, and no update, of any shape, loses settings it did not name.
func TestUpdatePreferences(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()

	userSvc := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), userSvc)
	h := NewHandler(userSvc, authSvc, &config.Config{})
	update := wire(t, h, http.MethodPut, "/api/v1/users/preferences")

	var userID string
	require.NoError(t, db.QueryRow(ctx,
		`INSERT INTO users (username, name, active) VALUES ('robin', 'Robin', true) RETURNING id`).Scan(&userID))
	u, err := userSvc.Get(ctx, userID)
	require.NoError(t, err)
	token, err := authSvc.GenerateToken(ctx, u, nil)
	require.NoError(t, err)

	do := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, "/api/v1/users/preferences", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		rec := httptest.NewRecorder()
		update(rec, req)
		return rec
	}
	saved := func() map[string]interface{} {
		t.Helper()
		got, err := userSvc.Get(ctx, userID)
		require.NoError(t, err)
		return got.Preferences
	}

	start := `{"preferences":{"theme":"dark","language":"en","tour":{"status":"done"},"notifications":{"mention":false,"system":false}}}`
	require.Equal(t, http.StatusOK, do(start).Code)
	before := saved()

	for name, body := range map[string]string{
		"the settings at the top level": `{"theme":"light"}`,
		"no preferences":                `{}`,
		"null preferences":              `{"preferences":null}`,
		"empty preferences":             `{"preferences":{}}`,
		"preferences not an object":     `{"preferences":"light"}`,
		"a field beside preferences":    `{"preferences":{"theme":"light"},"theme":"light"}`,
		"an unknown theme":              `{"preferences":{"theme":"peat"}}`,
		"a theme that is not a string":  `{"preferences":{"theme":null}}`,
		"notifications not an object":   `{"preferences":{"notifications":false}}`,
		"not JSON":                      `theme=light`,
	} {
		t.Run(name, func(t *testing.T) {
			rec := do(body)
			assert.Equal(t, http.StatusBadRequest, rec.Code)
			assert.Equal(t, before, saved(), "a refused update changes nothing")
		})
	}

	t.Run("the shape is named when the body is wrong", func(t *testing.T) {
		rec := do(`{"theme":"light"}`)
		assert.Contains(t, rec.Body.String(), `{\"preferences\": {\"theme\": \"dark\"}}`)
	})

	t.Run("one setting changes and the rest stay", func(t *testing.T) {
		require.Equal(t, http.StatusOK, do(`{"preferences":{"theme":"light"}}`).Code)
		got := saved()
		assert.Equal(t, "light", got["theme"])
		assert.Equal(t, "en", got["language"])
		assert.Equal(t, before["tour"], got["tour"])
		assert.Equal(t, before["notifications"], got["notifications"])
	})

	t.Run("one notification changes and the others stay", func(t *testing.T) {
		require.Equal(t, http.StatusOK, do(`{"preferences":{"notifications":{"mention":true}}}`).Code)
		assert.Equal(t, map[string]interface{}{"mention": true, "system": false}, saved()["notifications"])
	})
}
