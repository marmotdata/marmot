package home

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	core "github.com/marmotdata/marmot/internal/core/home"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

type users struct{ user.Service }

func (users) ValidateAPIKey(_ context.Context, key string) (*user.User, error) {
	if key != "k" {
		return nil, user.ErrInvalidAPIKey
	}
	return &user.User{ID: "me", Username: "me", Active: true, Roles: []user.Role{{Name: auth.AdminRoleName}}}, nil
}

func (users) GetPermissionsByRoleName(context.Context, string) ([]user.Permission, error) {
	return []user.Permission{{ResourceType: "tool", Action: "use"}, {ResourceType: "tool", Action: "approve"}, {ResourceType: "ingestion", Action: "view"}}, nil
}

type one struct{}

func (one) List(context.Context, auth.Principal, actions.Filter) ([]*actions.Proposal, int, error) {
	return []*actions.Proposal{{ID: "c", Summary: "Restart checkout"}}, 1, nil
}

func (one) SearchSchedules(context.Context, runs.ScheduleFilter) ([]*runs.Schedule, int, error) {
	return nil, 0, nil
}

type none struct{}

func (none) List(context.Context, knowledge.ListFilter) ([]knowledge.Summary, int, error) {
	return nil, 0, nil
}

type noJobs struct{}

func (noJobs) Failed(context.Context, auth.Principal) (*core.Failed, error) { return nil, nil }

func TestWhatWaitsIsToldToAPersonAndNobodyElse(t *testing.T) {
	for name, c := range map[string]struct {
		key       string
		anonymous bool
		status    int
		rows      int
	}{
		"a person":                         {key: "k", status: http.StatusOK, rows: 1},
		"a visitor whose role may approve": {anonymous: true, status: http.StatusOK},
		"no account":                       {status: http.StatusUnauthorized},
	} {
		cfg := &config.Config{}
		cfg.Auth.Anonymous.Enabled, cfg.Auth.Anonymous.Role = c.anonymous, "user"
		route := NewHandler(core.NewService(one{}, one{}, none{}, noJobs{}), users{}, nil, cfg).Routes()[0]
		handle := route.Handler
		for i := len(route.Middleware) - 1; i >= 0; i-- {
			handle = route.Middleware[i](handle)
		}
		r := httptest.NewRequestWithContext(t.Context(), route.Method, route.Path, nil)
		if c.key != "" {
			r.Header.Set("X-API-Key", c.key)
		}
		w := httptest.NewRecorder()
		handle(w, r)
		require.Equal(t, c.status, w.Code, name)
		if c.status != http.StatusOK {
			continue
		}
		var got core.Needs
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		assert.Len(t, got.Rows, c.rows, name)
		assert.Equal(t, c.rows > 0, len(got.Looked) > 0, name)
		assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
	}
}
