package search

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/search"
	"github.com/marmotdata/marmot/internal/core/user"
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
