package dataquery

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/firstquestions"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

type oneUser struct {
	user.Service
}

func (oneUser) ValidateAPIKey(context.Context, string) (*user.User, error) {
	return &user.User{ID: "u", Username: "u", Active: true}, nil
}

func (oneUser) HasPermission(context.Context, string, string, string) (bool, error) {
	return false, nil
}

type door struct {
	dataquery.Service
	open bool
}

func (d door) Admits(context.Context, auth.Principal) bool { return d.open }

type noSources struct{ firstquestions.Sources }

func (noSources) ListSources(context.Context, dataquery.SourceFilter) ([]*dataquery.Source, int, error) {
	return nil, 0, nil
}

func TestFirstQuestionsNeedThePermissionToQuery(t *testing.T) {
	for mayQuery, want := range map[bool]int{false: http.StatusForbidden, true: http.StatusOK} {
		h := NewWorkspaceHandler(door{open: mayQuery}, nil, nil, firstquestions.NewService(noSources{}, nil, nil), oneUser{}, nil, &config.Config{})
		rec := httptest.NewRecorder()
		for _, r := range h.Routes() {
			if r.Path != "/api/v1/query/first-questions" {
				continue
			}
			handler := r.Handler
			for i := len(r.Middleware) - 1; i >= 0; i-- {
				handler = r.Middleware[i](handler)
			}
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, r.Path, nil)
			req.Header.Set("X-API-Key", "k")
			handler(rec, req)
		}
		require.Equal(t, want, rec.Code, rec.Body.String())
		if mayQuery {
			assert.JSONEq(t, `{"questions":[]}`, rec.Body.String())
		}
	}
}
