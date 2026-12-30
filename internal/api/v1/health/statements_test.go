package health

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/health"
)

type fakeReporter struct {
	asked  health.Ask
	viewer auth.Principal
}

func (f *fakeReporter) Report(_ context.Context, viewer auth.Principal, ask health.Ask) (*health.Report, error) {
	f.asked, f.viewer = ask, viewer
	switch ask.AssetID {
	case "closed":
		return nil, health.ErrNotFound
	case "broken":
		return nil, errors.New("password=hunter2")
	}
	return &health.Report{State: health.StateNotRead, Statements: []health.Statement{}}, nil
}

func get(t *testing.T, f *fakeReporter, path string, perms ...string) *httptest.ResponseRecorder {
	t.Helper()
	routes := NewStatementsHandler(f, nil, nil, nil).Routes()
	require.Len(t, routes, 1)
	require.Len(t, routes[0].Middleware, 2, "auth and a permission check")
	ctx := context.WithValue(t.Context(), common.PrincipalContextKey, auth.NewServiceAccountPrincipal("sa1", "bot", nil, perms))
	rec := httptest.NewRecorder()
	routes[0].Middleware[1](routes[0].Handler)(rec, httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx))
	return rec
}

func TestStatementsNeedSightOfAssets(t *testing.T) {
	f := &fakeReporter{}
	assert.Equal(t, http.StatusForbidden, get(t, f, "/api/v1/health-statements", "ingestion:view", "tool:use").Code)
	assert.Nil(t, f.viewer)
	rec := get(t, f, "/api/v1/health-statements", "assets:view")
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.JSONEq(t, `{"state": "not_read", "statements": [], "total": 0, "limit": 0, "offset": 0}`, rec.Body.String())
	assert.Equal(t, health.Ask{Limit: 50}, f.asked)
	assert.Equal(t, "sa1", f.viewer.ID())
}

func TestStatementsAskForWhatTheQuerySays(t *testing.T) {
	f := &fakeReporter{}
	assert.Equal(t, http.StatusOK, get(t, f, "/api/v1/health-statements?asset_id=a1&ended=true&limit=7&offset=3", "assets:view").Code)
	assert.Equal(t, health.Ask{AssetID: "a1", Ended: true, Limit: 7, Offset: 3}, f.asked)
	for _, q := range []string{"limit=0", "limit=201", "limit=x", "offset=-1", "ended=perhaps"} {
		assert.Equal(t, http.StatusBadRequest, get(t, f, "/api/v1/health-statements?"+q, "assets:view").Code, q)
	}
	assert.Equal(t, http.StatusNotFound, get(t, f, "/api/v1/health-statements?asset_id=closed", "assets:view").Code)
	rec := get(t, f, "/api/v1/health-statements?asset_id=broken", "assets:view")
	assert.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.NotContains(t, rec.Body.String(), "hunter2")
}
