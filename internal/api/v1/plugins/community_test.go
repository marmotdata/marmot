package plugins

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// permissionUser signs every request in with an API key and grants only the permissions it holds, recording each one asked for.
type permissionUser struct {
	user.Service
	granted map[string]bool
	asked   []string
}

func (f *permissionUser) ValidateAPIKey(_ context.Context, key string) (*user.User, error) {
	if key != "k" {
		return nil, user.ErrInvalidAPIKey
	}
	return &user.User{ID: "u", Username: "u", Active: true}, nil
}

func (f *permissionUser) HasPermission(_ context.Context, _, resource, action string) (bool, error) {
	f.asked = append(f.asked, resource+":"+action)
	return f.granted[resource+":"+action], nil
}

// Approving, updating and removing a community plugin decides what code runs on the server, so only plugins:manage, held by the admin role, may do it; allowing a pipeline's plugin a private endpoint is managing that pipeline; reading is open to anyone who can see pipelines.
func TestCommunityRoutesNeedTheirPermission(t *testing.T) {
	want := map[string]string{
		"GET /api/v1/plugins/community":                                    "ingestion:view",
		"POST /api/v1/plugins/community":                                   "plugins:manage",
		"GET /api/v1/plugins/community/registry":                           "ingestion:view",
		"POST /api/v1/plugins/community/resolve":                           "plugins:manage",
		"GET /api/v1/plugins/community/approved":                           "ingestion:view",
		"GET /api/v1/plugins/community/allowances":                         "ingestion:view",
		"POST /api/v1/plugins/community/allowances":                        "ingestion:manage",
		"POST /api/v1/plugins/community/allowances/revoke":                 "ingestion:manage",
		"POST /api/v1/plugins/community/allowances/needs":                  "ingestion:manage",
		"POST /api/v1/plugins/community/{namespace}/{name}/update":         "plugins:manage",
		"POST /api/v1/plugins/community/{namespace}/{name}/update/resolve": "plugins:manage",
		"DELETE /api/v1/plugins/community/{namespace}/{name}":              "plugins:manage",
	}
	seen := 0
	for _, route := range NewHandler(nil, nil, nil).Routes() {
		key := route.Method + " " + route.Path
		if !strings.HasPrefix(route.Path, "/api/v1/plugins/community") {
			continue
		}
		seen++
		permission, ok := want[key]
		if !assert.True(t, ok, "%s has no expected permission in this test", key) {
			continue
		}
		t.Run(key, func(t *testing.T) {
			path := strings.NewReplacer("{namespace}", "kelp-data", "{name}", "warehouse").Replace(route.Path)
			mux := http.NewServeMux()
			svc := &permissionUser{granted: map[string]bool{}}
			for _, r := range NewHandler(svc, nil, &config.Config{}).Routes() {
				handler := r.Handler
				for i := len(r.Middleware) - 1; i >= 0; i-- {
					handler = r.Middleware[i](handler)
				}
				mux.HandleFunc(r.Method+" "+r.Path, handler)
			}

			anonymous := httptest.NewRecorder()
			mux.ServeHTTP(anonymous, httptest.NewRequest(route.Method, path, strings.NewReader("{}")))
			assert.Equal(t, http.StatusUnauthorized, anonymous.Code)

			denied := httptest.NewRecorder()
			req := httptest.NewRequest(route.Method, path, strings.NewReader("{}"))
			req.Header.Set("X-API-Key", "k")
			mux.ServeHTTP(denied, req)
			require.Equal(t, http.StatusForbidden, denied.Code)
			assert.Equal(t, []string{permission}, svc.asked)

			// With the permission, the request reaches the handler, which answers that community plugins are unavailable because no manager is set.
			svc.granted[permission] = true
			allowed := httptest.NewRecorder()
			req = httptest.NewRequest(route.Method, path, strings.NewReader("{}"))
			req.Header.Set("X-API-Key", "k")
			mux.ServeHTTP(allowed, req)
			assert.Equal(t, http.StatusServiceUnavailable, allowed.Code)
		})
	}
	assert.Equal(t, len(want), seen)
}
