package assets

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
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
	call := func(method, line string) (int, TableFactsResponse) {
		mux := http.NewServeMux()
		for _, route := range h.Routes() {
			handler := route.Handler
			for i := len(route.Middleware) - 1; i >= 0; i-- {
				handler = route.Middleware[i](handler)
			}
			if route.Path == "/api/v1/assets/table-facts/{id}/{line}" {
				mux.HandleFunc(route.Method+" "+route.Path, handler)
			}
		}
		r := httptest.NewRequest(method, "/api/v1/assets/table-facts/"+id+"/"+line, nil)
		r.Header.Set("X-API-Key", "k")
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, r)
		var out TableFactsResponse
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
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
}
