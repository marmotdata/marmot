package search

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type recordingSearch struct{ got search.Filter }

func (r *recordingSearch) Search(_ context.Context, f search.Filter) (*search.Response, error) {
	r.got = f
	return &search.Response{}, nil
}

func TestSearchIsForThePersonAsking(t *testing.T) {
	svc := &recordingSearch{}
	h := &Handler{searchService: svc}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/search?types=agent", nil)

	rec := httptest.NewRecorder()
	h.search(rec, req)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Nil(t, svc.got.Viewer)

	person := auth.NewOperatorPrincipal()
	h.search(httptest.NewRecorder(), req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, person)))
	assert.Equal(t, person, svc.got.Viewer)
	assert.Equal(t, []search.ResultType{"agent"}, svc.got.Types)
}

type madeByAda struct{}

func (madeByAda) Search(context.Context, search.Filter) (*search.Response, error) {
	return &search.Response{Results: []*search.Result{{Name: "orders", Metadata: map[string]any{"created_by": "ada", "type": "Table"}}, {Name: "shop"}}}, nil
}

func TestAVisitorDoesNotFindWhoCreatedAnAsset(t *testing.T) {
	h := &Handler{searchService: madeByAda{}}
	ask := func(p auth.Principal) string {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/search", nil)
		rec := httptest.NewRecorder()
		h.search(rec, req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, p)))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	assert.Contains(t, ask(auth.NewUserPrincipal(&user.User{ID: "u1", Username: "grace"})), `"ada"`)
	visitor := ask(auth.NewUserPrincipal(&user.User{Username: "anonymous"}))
	assert.Contains(t, visitor, `"type":"Table"`)
	assert.NotContains(t, visitor, `"ada"`)
}

func TestAListingIsAskedForInParts(t *testing.T) {
	svc := &recordingSearch{}
	h := &Handler{searchService: svc}
	for query, code := range map[string]int{"": http.StatusOK, "part=results": http.StatusOK, "part=counts": http.StatusOK, "part=owners": http.StatusBadRequest} {
		svc.got = search.Filter{}
		req := httptest.NewRequest(http.MethodGet, "/api/v1/search?"+query, nil)
		rec := httptest.NewRecorder()
		h.search(rec, req)
		assert.Equal(t, code, rec.Code, query)
		if code == http.StatusOK {
			assert.Equal(t, search.Part(req.URL.Query().Get("part")), svc.got.Part)
		}
	}
}

type oneTable struct{ table *asset.Asset }

func (o oneTable) Search(context.Context, search.Filter) (*search.Response, error) {
	return &search.Response{Results: []*search.Result{{Type: search.ResultTypeAsset, ID: o.table.ID, Name: "trips"}, {Type: "team", ID: o.table.ID, Name: "trips"}}}, nil
}

func (o oneTable) GetByIDs(context.Context, []string) ([]*asset.Asset, error) {
	return []*asset.Asset{o.table}, nil
}

func (oneTable) GetTermsOf(context.Context, []string) (map[string][]asset.AssetTerm, error) {
	return nil, nil
}

type clean struct{ sensitivity.Classifier }

func (clean) Classify(context.Context, sensitivity.Origin) sensitivity.Held {
	return sensitivity.Held{Class: sensitivity.Clean}
}

func TestATableFoundSaysWhatPeriodItsRowsAreAbout(t *testing.T) {
	db := pgtest.TempDB(t)
	mrn := "mrn://asset/table/postgresql/db.shop.trips"
	table := &asset.Asset{ID: "t1", MRN: &mrn, Type: "Table", Schema: map[string]string{"columns": `[{"column_name":"report_year","data_type":"integer"}]`}}
	for _, statement := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('t1', 'trips', '` + mrn + `', 'Table', '{postgresql}', 't')`,
		`INSERT INTO ingestion_schedules (name, plugin_id, config, cron_expression, enabled, queryable, check_tables) VALUES ('shop', 'postgresql', '{}', '', true, true, true)`,
		`INSERT INTO asset_facts (asset_id, field_path, kind, fact, column_type, source) VALUES ('t1', 'report_year', 'counts', '{"rows":9,"first":"2010","last":"2020"}', 'integer', 'shop')`,
	} {
		_, err := db.Exec(context.Background(), statement)
		require.NoError(t, err)
	}
	svc := oneTable{table}
	h := (&Handler{searchService: svc}).WithMeasured(tablefacts.NewReader(db, svc, assetdetail.NewStore(db), clean{}))
	ask := func(p auth.Principal) string {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/search", nil)
		rec := httptest.NewRecorder()
		h.search(rec, req.WithContext(context.WithValue(req.Context(), common.PrincipalContextKey, p)))
		require.Equal(t, http.StatusOK, rec.Code)
		return rec.Body.String()
	}
	assert.Equal(t, 1, strings.Count(ask(auth.NewUserPrincipal(&user.User{ID: "u1", Username: "grace"})), `"span":{"column":"report_year","first":"2010","last":"2020"}`), "of the table and nothing else")
	assert.NotContains(t, ask(auth.NewUserPrincipal(&user.User{Username: "anonymous"})), "2010")
}
