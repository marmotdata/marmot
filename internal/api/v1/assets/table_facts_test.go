package assets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/marmotdata/marmot/pkg/config"
)

// people knows a person by an API key that names what they may do.
type people struct {
	user.Service
	may map[string]bool
}

func (p people) ValidateAPIKey(context.Context, string) (*user.User, error) {
	return &user.User{ID: "00000000-0000-0000-0000-000000000001", Username: "ana", Name: "Ana", Active: true}, nil
}

func (p people) HasPermission(_ context.Context, _, resource, action string) (bool, error) {
	return p.may[resource+":"+action], nil
}

type nothingMarked struct{ sensitivity.Classifier }

func (nothingMarked) Classify(context.Context, sensitivity.Origin) sensitivity.Held {
	return sensitivity.Held{Class: sensitivity.Clean}
}

func TestSomebodyWhoMayEditATableTurnsOffWhatWasCounted(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	db := pgtest.TempDB(t)
	for _, statement := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, schema, created_by, created_at, updated_at) VALUES ('` + id + `', 'orders', 'mrn://asset/table/postgresql/shop.orders', 'Table', '{PostgreSQL}', '{"columns": "[{\"column_name\": \"qty\", \"data_type\": \"integer\"}]"}', 't', now(), now())`,
		`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`,
		`INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source) VALUES ('` + id + `', 'qty', 'counts', '{"rows":100,"empty":40}', 'integer', 'shop')`,
	} {
		_, err := db.Exec(t.Context(), statement)
		require.NoError(t, err)
	}
	service := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	details := assetdetail.NewStore(db)
	who := people{may: map[string]bool{"assets:view": true}}
	h := (&Handler{assetService: service, userService: who, config: &config.Config{}}).WithDetails(details).
		WithMeasured(tablefacts.NewReader(db, service, details, nothingMarked{}))
	ask := func(method, path, body string, out any) int {
		mux := http.NewServeMux()
		for _, route := range h.Routes() {
			handler := route.Handler
			for i := len(route.Middleware) - 1; i >= 0; i-- {
				handler = route.Middleware[i](handler)
			}
			if strings.HasPrefix(route.Path, "/api/v1/assets/table-facts/") || strings.HasPrefix(route.Path, "/api/v1/assets/field-annotations/") {
				mux.HandleFunc(route.Method+" "+route.Path, handler)
			}
		}
		r := httptest.NewRequest(method, "/api/v1/assets/"+path, strings.NewReader(body))
		r.Header.Set("X-API-Key", "k")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		_ = json.Unmarshal(rec.Body.Bytes(), out)
		return rec.Code
	}
	call := func(method, line string) (int, TableFactsResponse) {
		var out TableFactsResponse
		code := ask(method, "table-facts/"+id+"/"+line, "", &out)
		return code, out
	}
	a, err := service.Get(t.Context(), id)
	require.NoError(t, err)
	told, err := h.measured.Of(t.Context(), a)
	require.NoError(t, err)
	require.Len(t, told, 1)
	line := told[0].ID

	for _, method := range []string{http.MethodDelete, http.MethodPut} {
		code, _ := call(method, line)
		assert.Equal(t, http.StatusForbidden, code, "viewing is not enough to %s", method)
	}
	who.may["assets:manage"] = true
	code, out := call(http.MethodDelete, line)
	require.Equal(t, http.StatusOK, code)
	assert.Empty(t, out.ColumnFacts)
	require.Len(t, out.TableFacts.TurnedOff, 1)
	assert.Equal(t, "Ana", out.TableFacts.TurnedOff[0].By)
	code, _ = call(http.MethodDelete, "another")
	assert.Equal(t, http.StatusNotFound, code)
	code, out = call(http.MethodPut, line)
	require.Equal(t, http.StatusOK, code)
	assert.Len(t, out.ColumnFacts, 1)
	assert.Nil(t, out.TableFacts)
	code, out = call(http.MethodPut, line)
	assert.Equal(t, http.StatusOK, code, "another tab was quicker")
	assert.Len(t, out.ColumnFacts, 1)
	code, _ = call(http.MethodPut, "another")
	assert.Equal(t, http.StatusNotFound, code)

	// The answer to a mark says what the column is and is told since
	mark := func(body string) FieldAnnotationsResponse {
		var out FieldAnnotationsResponse
		require.Equal(t, http.StatusOK, ask(http.MethodPut, "field-annotations/"+id, body, &out))
		return out
	}
	_, err = db.Exec(t.Context(), `INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source) VALUES ($1, 'qty', 'values', '{"rows":100,"values":[{"value":"7","rows":60}]}', 'integer', 'shop')`, id)
	require.NoError(t, err)
	values := func(out FieldAnnotationsResponse) int {
		n := 0
		for _, f := range out.ColumnFacts {
			n += len(f.Values)
		}
		return n
	}
	certified := mark(`{"schema":"columns","path":"qty","certified":true}`)
	require.Equal(t, 1, values(certified))
	assert.False(t, certified.Annotations[0].PII, "nobody marked it")
	assert.Empty(t, certified.PersonalColumns)
	assert.Zero(t, values(mark(`{"schema":"columns","path":"qty","pii":true}`)))
	assert.Empty(t, mark(`{"schema":"columns","path":"qty","pii":false}`).PersonalColumns)
	described := mark(`{"schema":"columns","path":"qty","description":"their home address"}`)
	assert.Equal(t, []PersonalColumn{{Path: "qty", By: "description"}}, described.PersonalColumns)
	assert.False(t, described.Annotations[0].PII)
}

func TestSomebodyTurnsOffAKeyThatATestShowed(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, schema, metadata, created_by, created_at, updated_at) VALUES ($1, 'orders', 'mrn://asset/table/postgresql/shop.orders', 'Table', '{PostgreSQL}', '{"columns": "[{\"column_name\": \"id\", \"data_type\": \"integer\"}]"}', '{"unique_keys": [{"columns": ["id"], "source": "dbt", "tested": "2026-12-03"}], "foreign_keys": [{"columns": ["id"], "referenced_table": "shop.carts", "referenced_columns": ["id"], "source": "dbt", "tested": "2026-12-03"}]}', 't', now(), now())`, id)
	require.NoError(t, err)
	service := asset.NewService(asset.NewPostgresRepository(db, noRecorder{}))
	details := assetdetail.NewStore(db)
	h := (&Handler{assetService: service, userService: people{may: map[string]bool{"assets:view": true, "assets:manage": true}}, config: &config.Config{}}).WithDetails(details).
		WithMeasured(tablefacts.NewReader(db, service, details, nothingMarked{}).WithoutCounts())
	mux := http.NewServeMux()
	for _, route := range h.Routes() {
		if strings.HasPrefix(route.Path, "/api/v1/assets/table-facts/") {
			handler := route.Handler
			for i := len(route.Middleware) - 1; i >= 0; i-- {
				handler = route.Middleware[i](handler)
			}
			mux.HandleFunc(route.Method+" "+route.Path, handler)
		}
	}
	call := func(method, line string) TableFactsResponse {
		r := httptest.NewRequest(method, "/api/v1/assets/table-facts/"+id+"/"+line, nil)
		r.Header.Set("X-API-Key", "k")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		require.Equal(t, http.StatusOK, rec.Code)
		var out TableFactsResponse
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &out))
		return out
	}
	a, err := service.Get(t.Context(), id)
	require.NoError(t, err)
	told, err := h.measured.Tested(t.Context(), a)
	require.NoError(t, err)
	require.Len(t, told, 1)

	out := call(http.MethodDelete, told[0].ID)
	assert.Empty(t, out.TestedKeys)
	assert.Equal(t, []string{"id"}, out.TableFacts.TurnedOff[0].Columns)
	out = call(http.MethodPut, told[0].ID)
	require.Len(t, out.TestedKeys, 1)
	assert.Equal(t, "2026-12-03", out.TestedKeys[0].Day)
	assert.Empty(t, out.TableFacts.TurnedOff)

	require.Len(t, out.TableFacts.References, 1)
	foreign := out.TableFacts.References[0].ID
	out = call(http.MethodDelete, foreign)
	assert.Empty(t, out.TableFacts.References)
	assert.Equal(t, foreign, out.TableFacts.TurnedOff[0].ID)
	as := func(username string) context.Context {
		return context.WithValue(t.Context(), common.PrincipalContextKey, auth.NewUserPrincipal(&user.User{ID: "u-1", Username: username}))
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	h.assetService, h.assetRuleService = noRuns{}, noLinks{}
	assert.Contains(t, h.enrichAssetResponse(r.WithContext(as("ada")), a).Metadata, "foreign_keys", "as dbt sent it")
	assert.NotContains(t, h.enrichAssetResponse(r.WithContext(origin.WithAssistant(as("ada"))), a).Metadata, "foreign_keys")
	h.assetService = service
	_, err = db.Exec(t.Context(), `UPDATE assets SET created_by = 'grace' WHERE id = $1`, id)
	require.NoError(t, err)
	page := func(w http.ResponseWriter, r *http.Request) {
		a, err := service.Get(r.Context(), id)
		require.NoError(t, err)
		common.RespondJSON(w, http.StatusOK, h.enrichAssetResponse(r, a))
	}
	for name, answer := range map[string]http.HandlerFunc{"the asset": page, "a search": h.searchAssets, "a pattern": h.matchAssetPattern, "a batch": h.batchGetAssets, "a tag": h.addTag, "a tag less": h.removeTag, "an update": h.updateAsset} {
		read := func(ctx context.Context) string {
			r := httptest.NewRequest(http.MethodPost, "/?types=Table&type=Table&pattern=orders", strings.NewReader(`{"tag":"core","ids":["`+id+`"]}`)).WithContext(ctx)
			r.SetPathValue("id", id)
			rec := httptest.NewRecorder()
			answer(rec, r)
			require.Equal(t, http.StatusOK, rec.Code, name+rec.Body.String())
			assert.Contains(t, rec.Body.String(), "orders", name)
			return rec.Body.String()
		}
		person := read(as("ada"))
		assert.Contains(t, person, "shop.carts", name)
		assert.Contains(t, person, "grace", name)
		told := read(origin.WithAssistant(as("ada")))
		assert.NotContains(t, told, "shop.carts", name)
		assert.Contains(t, told, "grace", name)
		for _, ctx := range []context.Context{as("anonymous"), origin.WithAssistant(as("anonymous"))} {
			visitor := read(ctx)
			assert.NotContains(t, visitor, "shop.carts", name)
			assert.NotContains(t, visitor, "grace", name)
		}
	}
	out = call(http.MethodPut, foreign)
	require.Len(t, out.TableFacts.References, 1)
	assert.Empty(t, out.TableFacts.TurnedOff)
}

func TestOnlyAPersonSeesAGuessAndSaysThatItIsRight(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	db := pgtest.TempDB(t)
	users := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), users)
	service, details := asset.NewService(asset.NewPostgresRepository(db, noRecorder{})), assetdetail.NewStore(db)
	h := (&Handler{assetService: service, userService: users, authService: authSvc, config: &config.Config{}}).WithDetails(details).
		WithMeasured(tablefacts.NewReader(db, service, details, nothingMarked{}))
	for _, statement := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, schema, created_by, created_at, updated_at) VALUES ('` + id + `', 'readings', 'mrn://asset/table/postgresql/shop.readings', 'Table', '{PostgreSQL}', '{"columns": "[{\"column_name\": \"kind\", \"data_type\": \"text\"}, {\"column_name\": \"report_year\", \"data_type\": \"integer\"}, {\"column_name\": \"value\", \"data_type\": \"numeric\"}]"}', 't', now(), now())`,
		`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`,
		`INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source, statement) VALUES ('` + id + `', 'kind', 'repeats', '{"repeats":[{"id":"r1","value":{"value":"north","rows":40},"same":[{"column":"value","periods":11,"of":11}],"period":"report_year","grain":"year"}],"types":{"value":"numeric","report_year":"integer"}}', 'text', 'shop', 'SELECT 1')`,
	} {
		_, err := db.Exec(t.Context(), statement)
		require.NoError(t, err)
	}
	headers := map[string][2]string{}
	for name, role := range map[string]string{"ada": "admin", "bob": "user"} {
		u, err := users.Create(t.Context(), user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{role}})
		require.NoError(t, err)
		_, err = db.Exec(t.Context(), `UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		require.NoError(t, err)
		u.MustChangePassword = false
		token, err := authSvc.GenerateToken(t.Context(), u, nil)
		require.NoError(t, err)
		key, err := users.CreateAPIKey(t.Context(), u.ID, "k", nil)
		require.NoError(t, err)
		headers[name], headers[name+"'s key"] = [2]string{"Authorization", "Bearer " + token}, [2]string{"X-API-Key", key.Key}
	}
	mux := http.NewServeMux()
	for _, route := range h.Routes() {
		handler := route.Handler
		for i := len(route.Middleware) - 1; i >= 0; i-- {
			handler = route.Middleware[i](handler)
		}
		if route.Path == "/api/v1/assets/field-annotations/{id}" || strings.HasPrefix(route.Path, "/api/v1/assets/table-facts/") {
			mux.HandleFunc(route.Method+" "+route.Path, handler)
		}
	}
	call := func(ctx context.Context, who, method, path string) (int, []tablefacts.Repeat) {
		r := httptest.NewRequestWithContext(ctx, method, "/api/v1/assets/"+path, nil)
		r.Header.Set(headers[who][0], headers[who][1])
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		var out TableFactsResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		if len(out.ColumnFacts) == 0 {
			assert.NotContains(t, rec.Body.String(), "north")
			return rec.Code, nil
		}
		return rec.Code, out.ColumnFacts[0].Repeats
	}
	page := "field-annotations/" + id
	asked, right := origin.WithAssistant(t.Context()), "table-facts/"+id+"/r1/right"
	for _, who := range []string{"ada", "bob"} {
		_, seen := call(t.Context(), who, http.MethodGet, page)
		require.Len(t, seen, 1, who)
		assert.True(t, seen[0].Guess)
		_, seen = call(asked, who, http.MethodGet, page)
		assert.Empty(t, seen, "Ask Marmot reads with the session of %s", who)
		code, seen := call(t.Context(), who+"'s key", http.MethodGet, page)
		assert.Equal(t, http.StatusOK, code)
		assert.Empty(t, seen, "a key may be an agent's")
		code, _ = call(t.Context(), who+"'s key", http.MethodPut, right)
		assert.Equal(t, http.StatusForbidden, code)
		code, _ = call(asked, who, http.MethodPut, right)
		assert.Equal(t, http.StatusForbidden, code)
	}
	code, _ := call(t.Context(), "bob", http.MethodPut, right)
	assert.Equal(t, http.StatusForbidden, code, "who may not edit the table")
	code, _ = call(t.Context(), "ada", http.MethodPut, "table-facts/"+id+"/r2/right")
	assert.Equal(t, http.StatusNotFound, code)
	code, seen := call(t.Context(), "ada", http.MethodPut, right)
	require.Equal(t, http.StatusOK, code)
	require.Len(t, seen, 1)
	assert.False(t, seen[0].Guess)
	assert.Equal(t, "ada", seen[0].Confirmed.By)
	_, seen = call(asked, "bob", http.MethodGet, page)
	assert.Len(t, seen, 1, "a fact by now")
}

func TestOnlyAPersonSeesAJoinThatIsAGuess(t *testing.T) {
	const lines, orders = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"
	db := pgtest.TempDB(t)
	users := user.NewService(user.NewPostgresRepository(db))
	authSvc := auth.NewService(auth.NewPostgresRepository(db), users)
	service, details := asset.NewService(asset.NewPostgresRepository(db, noRecorder{})), assetdetail.NewStore(db)
	h := (&Handler{assetService: service, userService: users, authService: authSvc, config: &config.Config{}}).WithDetails(details).
		WithMeasured(tablefacts.NewReader(db, service, details, nothingMarked{}))
	for _, statement := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, schema, created_by, created_at, updated_at) SELECT id, name, 'mrn://asset/table/postgresql/shop.' || name, 'Table', '{PostgreSQL}', '{"columns": "[{\"column_name\": \"id\", \"data_type\": \"integer\"}, {\"column_name\": \"order_id\", \"data_type\": \"integer\"}]"}', 't', now(), now() FROM (VALUES ('` + lines + `', 'order_lines'), ('` + orders + `', 'orders')) v (id, name)`,
		`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`,
		`INSERT INTO asset_schedules (asset_id, schedule_id) SELECT a.id, s.id FROM assets a, ingestion_schedules s`,
		`INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES ('` + lines + `', '["order_id"]', 'join', '[{"to":"` + orders + `","to_columns":["id"],"types":[["integer","integer"]],"counted":"guess","standing":"guess","doubts":["so few values, or codes that count up, match by chance"],"match":{"rows":6000,"rows_found":6000,"values":6000,"values_found":6000,"run":6000}}]', 'shop')`,
	} {
		_, err := db.Exec(t.Context(), statement)
		require.NoError(t, err)
	}
	headers := map[string][2]string{}
	for name, role := range map[string]string{"ada": "admin", "bob": "user"} {
		u, err := users.Create(t.Context(), user.CreateUserInput{Username: name, Name: name, Password: "a-long-password", RoleNames: []string{role}})
		require.NoError(t, err)
		_, err = db.Exec(t.Context(), `UPDATE users SET must_change_password = false WHERE id = $1`, u.ID)
		require.NoError(t, err)
		u.MustChangePassword = false
		token, err := authSvc.GenerateToken(t.Context(), u, nil)
		require.NoError(t, err)
		key, err := users.CreateAPIKey(t.Context(), u.ID, "k", nil)
		require.NoError(t, err)
		headers[name], headers[name+"'s key"] = [2]string{"Authorization", "Bearer " + token}, [2]string{"X-API-Key", key.Key}
	}
	mux := http.NewServeMux()
	for _, route := range h.Routes() {
		handler := route.Handler
		for i := len(route.Middleware) - 1; i >= 0; i-- {
			handler = route.Middleware[i](handler)
		}
		if route.Path == "/api/v1/assets/field-annotations/{id}" || strings.HasPrefix(route.Path, "/api/v1/assets/table-facts/") {
			mux.HandleFunc(route.Method+" "+route.Path, handler)
		}
	}
	call := func(ctx context.Context, who, method, path string) (int, []tablefacts.KnownJoin) {
		r := httptest.NewRequestWithContext(ctx, method, "/api/v1/assets/"+path, nil)
		r.Header.Set(headers[who][0], headers[who][1])
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		var out TableFactsResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out.Joins
	}
	page, asked := "field-annotations/"+lines, origin.WithAssistant(t.Context())
	_, seen := call(t.Context(), "bob", http.MethodGet, page)
	require.Len(t, seen, 1)
	assert.True(t, seen[0].Guess)
	line := "table-facts/" + lines + "/" + seen[0].ID
	for _, who := range []string{"ada", "bob"} {
		_, seen = call(asked, who, http.MethodGet, page)
		assert.Empty(t, seen, "Ask Marmot reads with the session of %s", who)
		_, seen = call(t.Context(), who+"'s key", http.MethodGet, page)
		assert.Empty(t, seen, "a key may be an agent's")
		code, _ := call(t.Context(), who+"'s key", http.MethodPut, line+"/right")
		assert.Equal(t, http.StatusForbidden, code)
		code, _ = call(asked, who, http.MethodPut, line+"/right")
		assert.Equal(t, http.StatusForbidden, code)
	}
	for _, path := range []string{line, line + "/right"} {
		code, _ := call(t.Context(), "bob", map[bool]string{true: http.MethodDelete, false: http.MethodPut}[path == line], path)
		assert.Equal(t, http.StatusForbidden, code, "who may not edit the table")
	}
	code, seen := call(t.Context(), "ada", http.MethodPut, line+"/right")
	require.Equal(t, http.StatusOK, code)
	require.Len(t, seen, 1)
	assert.Equal(t, "ada", seen[0].Confirmed.By)
	for _, who := range []string{"bob", "bob's key"} {
		_, seen = call(t.Context(), who, http.MethodGet, page)
		require.Len(t, seen, 1, "everybody is told by now")
		assert.False(t, seen[0].Guess)
	}
	code, seen = call(t.Context(), "ada", http.MethodDelete, line)
	assert.Equal(t, http.StatusOK, code)
	assert.Empty(t, seen)
	code, seen = call(t.Context(), "ada", http.MethodPut, line)
	assert.Equal(t, http.StatusOK, code)
	require.Len(t, seen, 1)
	assert.True(t, seen[0].Guess, "taken back, it is a guess again")
}
