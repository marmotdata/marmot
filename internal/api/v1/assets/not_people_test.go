package assets

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

func TestOnlyAnAdministratorOnThePageSaysThatATableIsNotAboutPeople(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	db := pgtest.TempDB(t)
	users := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), users)
	service, details := asset.NewService(asset.NewPostgresRepository(db, noRecorder{})), assetdetail.NewStore(db)
	h := (&Handler{assetService: service, userService: users, authService: authSvc, config: &config.Config{}}).WithDetails(details).
		WithMeasured(tablefacts.NewReader(db, service, details, nothingMarked{}))
	exec := func(statement string, args ...any) {
		_, err := db.Exec(t.Context(), statement, args...)
		require.NoError(t, err)
	}
	exec(`INSERT INTO assets (id, name, mrn, type, providers, schema, created_by, created_at, updated_at) VALUES ($1, 'user_agents', 'mrn://asset/table/postgresql/shop.user_agents', 'Table', '{PostgreSQL}', '{"columns": "[{\"column_name\": \"family\", \"data_type\": \"text\"}]"}', 't', now(), now())`, id)

	tokens, keys := map[string]string{}, map[string]string{}
	exec(`INSERT INTO roles (name, description) VALUES ('steward', '')`)
	exec(`INSERT INTO role_permissions (role_id, permission_id) SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = 'steward' AND p.resource_type = 'assets'`)
	for name, role := range map[string]string{"ada": "admin", "eve": "steward", "bob": "user"} {
		u, err := users.Create(t.Context(), user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{role}})
		require.NoError(t, err)
		exec(`UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		u.MustChangePassword = false
		tokens[name], err = authSvc.GenerateToken(t.Context(), u, nil)
		require.NoError(t, err)
		key, err := users.CreateAPIKey(t.Context(), u.ID, "k", nil)
		require.NoError(t, err)
		keys[name] = key.Key
	}
	mux := http.NewServeMux()
	for _, route := range h.Routes() {
		handler := route.Handler
		for i := len(route.Middleware) - 1; i >= 0; i-- {
			handler = route.Middleware[i](handler)
		}
		if strings.HasPrefix(route.Path, "/api/v1/assets/not-about-people/") {
			mux.HandleFunc(route.Method+" "+route.Path, handler)
		}
	}
	seen, ctx := `{"name": "user_agents", "signs": []}`, t.Context()
	call := func(method, header, value string) (int, TableFactsResponse) {
		r := httptest.NewRequestWithContext(ctx, method, "/api/v1/assets/not-about-people/"+id, strings.NewReader(seen))
		if header != "" {
			r.Header.Set(header, value)
		}
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		var out TableFactsResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		code, _ := call(method, "", "")
		assert.Equal(t, http.StatusUnauthorized, code)
		for _, who := range []string{"eve", "bob"} {
			code, _ = call(method, "Authorization", "Bearer "+tokens[who])
			assert.Equal(t, http.StatusForbidden, code, "%s may not %s", who, method)
		}
		code, _ = call(method, "X-API-Key", keys["ada"])
		assert.Equal(t, http.StatusForbidden, code, "an administrator's key is no person on the page")
	}
	ada := "Bearer " + tokens["ada"]
	ctx = origin.WithAssistant(t.Context())
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		code, _ := call(method, "Authorization", ada)
		assert.Equal(t, http.StatusForbidden, code, "Ask Marmot has the session of whoever it talks to")
	}
	ctx = t.Context()

	const columns = `UPDATE assets SET schema = jsonb_build_object('columns', $2::text) WHERE id = $1`
	exec(columns, id, `[{"column_name": "family"}, {"column_name": "first_name"}]`)
	code, _ := call(http.MethodPut, "Authorization", ada)
	assert.Equal(t, http.StatusConflict, code, "first_name came after the page was opened")
	seen = `{"name": "agents", "signs": ["first_name"]}`
	code, _ = call(http.MethodPut, "Authorization", ada)
	assert.Equal(t, http.StatusConflict, code, "it had another name")
	exec(columns, id, `[{"column_name": "family"}]`)
	seen = `{"name": "user_agents", "signs": []}`
	for range 2 {
		code, out := call(http.MethodPut, "Authorization", ada)
		require.Equal(t, http.StatusOK, code)
		require.NotNil(t, out.TableFacts)
		require.NotNil(t, out.TableFacts.People)
		assert.Equal(t, "ada", out.TableFacts.People.NotBy)
	}
	for range 2 {
		code, out := call(http.MethodDelete, "Authorization", ada)
		require.Equal(t, http.StatusOK, code)
		assert.Nil(t, out.TableFacts)
	}
	exec(`UPDATE assets SET name = 'shipments' WHERE id = $1`, id)
	code, _ = call(http.MethodPut, "Authorization", ada)
	assert.Equal(t, http.StatusConflict, code, "there is nothing to put right")

	// Its name alone holds the whole of this one, which the page stops saying once it's lifted
	heldBy := func() *HeldBy {
		a, err := service.Get(t.Context(), id)
		require.NoError(t, err)
		return h.heldBy(httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil), a)
	}
	exec(`UPDATE assets SET name = 'medical_devices', description = 'PostgreSQL table shop.medical_devices in database shop' WHERE id = $1`, id)
	assert.Equal(t, &HeldBy{By: "name"}, heldBy())
	seen = `{"name": "medical_devices", "signs": []}`
	code, out := call(http.MethodPut, "Authorization", ada)
	assert.Equal(t, http.StatusOK, code)
	assert.Nil(t, out.HeldBy, "the page goes by the answer to the press")
	assert.Nil(t, heldBy())
	_, out = call(http.MethodDelete, "Authorization", ada)
	assert.Equal(t, &HeldBy{By: "name"}, out.HeldBy)
	_, _ = call(http.MethodPut, "Authorization", ada)
	exec(`UPDATE assets SET user_description = 'Confidential' WHERE id = $1`, id)
	assert.Equal(t, &HeldBy{By: "description"}, heldBy())
}
