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
