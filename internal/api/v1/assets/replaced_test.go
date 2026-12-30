package assets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestAPersonWhoMayEditATableSaysWhatReplacesIt(t *testing.T) {
	db := pgtest.TempDB(t)
	users := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), users)
	service, details := asset.NewService(asset.NewPostgresRepository(db, noRecorder{})), assetdetail.NewStore(db)
	notices := notification.NewService(notification.NewPostgresRepository(db), nil)
	notices.Start(t.Context())
	t.Cleanup(notices.Stop)
	h := (&Handler{assetService: service, userService: users, authService: authSvc, teamService: team.NewService(team.NewPostgresRepository(db)), config: &config.Config{}}).WithDetails(details).
		WithMeasured(tablefacts.NewReader(db, service, details, nothingMarked{})).WithNotices(notices)
	exec := func(statement string, args ...any) {
		t.Helper()
		_, err := db.Exec(t.Context(), statement, args...)
		require.NoError(t, err)
	}
	const old, next, topic = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222", "33333333-3333-3333-3333-333333333333"
	exec(`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ($1, 'orders', 'mrn://asset/table/postgresql/shop.orders', 'Table', '{PostgreSQL}', 't'), ($2, 'orders_v2', 'mrn://asset/table/postgresql/shop.orders_v2', 'Table', '{PostgreSQL}', 't'), ($3, 'clicks', 'mrn://asset/topic/kafka/clicks', 'Topic', '{Kafka}', 't')`, old, next, topic)
	exec(`INSERT INTO roles (name, description) VALUES ('steward', '')`)
	exec(`INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = 'steward' AND p.resource_type = 'assets'`)
	ids, tokens, keys := map[string]string{}, map[string]string{}, map[string]string{}
	for name, role := range map[string]string{"ada": "steward", "eve": "steward", "bob": "user"} {
		u, err := users.Create(t.Context(), user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{role}})
		require.NoError(t, err)
		exec(`UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		u.MustChangePassword, ids[name] = false, u.ID
		tokens[name], err = authSvc.GenerateToken(t.Context(), u, nil)
		require.NoError(t, err)
		key, err := users.CreateAPIKey(t.Context(), u.ID, "k", nil)
		require.NoError(t, err)
		keys[name] = key.Key
	}
	exec(`INSERT INTO asset_owners (asset_id, user_id) VALUES ($1, $2)`, old, ids["eve"])

	mux := http.NewServeMux()
	for _, route := range h.Routes() {
		handler := route.Handler
		for i := len(route.Middleware) - 1; i >= 0; i-- {
			handler = route.Middleware[i](handler)
		}
		if strings.HasPrefix(route.Path, "/api/v1/assets/replaced-by/") {
			mux.HandleFunc(route.Method+" "+route.Path, handler)
		}
	}
	ctx, of, body := t.Context(), old, `{"asset_id": "`+next+`"}`
	call := func(method, header, value string) (int, *asset.Replaced) {
		r := httptest.NewRequestWithContext(ctx, method, "/api/v1/assets/replaced-by/"+of, strings.NewReader(body))
		if header != "" {
			r.Header.Set(header, value)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		var out TableFactsResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.Replaced
	}
	as := func(method, who string) (int, *asset.Replaced) {
		return call(method, "Authorization", "Bearer "+tokens[who])
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		code, _ := call(method, "", "")
		assert.Equal(t, http.StatusUnauthorized, code)
		code, _ = as(method, "bob")
		assert.Equal(t, http.StatusForbidden, code, "bob may not edit it")
		code, _ = call(method, "X-API-Key", keys["eve"])
		assert.Equal(t, http.StatusForbidden, code, "an owner's key is no person on the page")
		ctx = origin.WithAssistant(t.Context())
		code, _ = as(method, "eve")
		assert.Equal(t, http.StatusForbidden, code, "Ask Marmot has the session of whoever it talks to")
		ctx = t.Context()
	}
	for wrong, want := range map[string]int{`{}`: 400, `{"asset_id": "` + old + `"}`: 400, `{"asset_id": "` + topic + `"}`: 400, `{"asset_id": "44444444-4444-4444-4444-444444444444"}`: 404} {
		body = wrong
		code, _ := as(http.MethodPut, "ada")
		assert.Equal(t, want, code, wrong)
	}
	body = `{"asset_id": "` + next + `"}`

	code, is := as(http.MethodPut, "ada")
	require.Equal(t, http.StatusOK, code)
	require.NotNil(t, is)
	assert.Equal(t, "ada", is.SaidBy)
	assert.False(t, is.Confirmed)
	assert.False(t, is.CanConfirm, "it isn't hers")
	told := func(who string) (n int) {
		require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM notifications WHERE user_id = $1 AND title = 'orders is said to be replaced' AND message NOT LIKE '%orders_v2%'`, ids[who]).Scan(&n))
		return n
	}
	assert.Eventually(t, func() bool { return told("eve") == 1 }, 5*time.Second, 20*time.Millisecond, "its owner is told, without the name of the other")
	assert.Zero(t, told("ada"))

	code, is = as(http.MethodPut, "eve")
	require.Equal(t, http.StatusOK, code)
	assert.True(t, is.Confirmed)
	assert.Equal(t, "eve", is.ConfirmedBy)
	assert.Equal(t, "ada", is.SaidBy)
	assert.Equal(t, 1, told("eve"))

	of, body = next, `{"asset_id": "`+old+`"}`
	code, _ = as(http.MethodPut, "ada")
	assert.Equal(t, http.StatusConflict, code, "people said the opposite")
	of, body = old, `{"asset_id": "`+next+`"}`

	h.db, h.sight = db, closed{next}
	code, _ = as(http.MethodPut, "ada")
	assert.Equal(t, http.StatusNotFound, code, "what she may not view isn't there for her")
	code, is = as(http.MethodDelete, "ada")
	assert.Equal(t, http.StatusOK, code)
	assert.Nil(t, is)
	h.sight = closed{}
	code, is = as(http.MethodDelete, "ada")
	require.Equal(t, http.StatusOK, code)
	assert.Nil(t, is)
	code, is = as(http.MethodPut, "eve")
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, is.ConfirmedBy, "it was taken back, so this is the first word")
}

// closed is a catalog in which nobody may view one asset.
type closed struct{ id string }

func (c closed) Sees(_ context.Context, _ auth.Principal, ids []string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = id != c.id
	}
	return out, nil
}

func (c closed) SeesEverything(context.Context, auth.Principal) (bool, error) { return c.id == "", nil }
