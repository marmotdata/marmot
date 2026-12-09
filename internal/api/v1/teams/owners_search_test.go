package teams

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

type stubOwnerSearchRepo struct {
	team.Repository
}

func (stubOwnerSearchRepo) SearchOwners(_ context.Context, _ string, _ int) ([]*team.Owner, error) {
	username := "jane@example.com"
	return []*team.Owner{{Type: "user", ID: "u1", Name: "Jane", Username: &username}}, nil
}

type ownerSearchUserService struct {
	user.Service
	granted map[string]bool
}

func (f *ownerSearchUserService) ValidateAPIKey(_ context.Context, key string) (*user.User, error) {
	if key != "k" {
		return nil, user.ErrInvalidAPIKey
	}
	return &user.User{ID: "caller", Username: "caller", Active: true}, nil
}

func (f *ownerSearchUserService) HasPermission(_ context.Context, _, resourceType, action string) (bool, error) {
	return f.granted[resourceType+":"+action], nil
}

func (f *ownerSearchUserService) GetPermissionsByRoleName(_ context.Context, _ string) ([]user.Permission, error) {
	return []user.Permission{{ResourceType: "assets", Action: "view"}, {ResourceType: "teams", Action: "view"}}, nil
}

// The owner picker lists members by name, so it answers those who assign owners or read members, not everyone who can sign in or browse anonymously.
func TestSearchOwners_NeedsMemberDirectoryAccess(t *testing.T) {
	for _, tc := range []struct {
		name      string
		granted   []string
		anonymous bool
		want      int
	}{
		{name: "member who only reads the catalog", granted: []string{"assets:view", "teams:view"}, want: http.StatusForbidden},
		{name: "anonymous visitor with the read-only role", anonymous: true, want: http.StatusForbidden},
		{name: "member who edits asset owners", granted: []string{"assets:manage"}, want: http.StatusOK},
		{name: "member who edits teams", granted: []string{"teams:manage"}, want: http.StatusOK},
		{name: "member who edits pipeline owners", granted: []string{"ingestion:view", "ingestion:manage"}, want: http.StatusOK},
		{name: "member who reads members", granted: []string{"users:view"}, want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &ownerSearchUserService{granted: map[string]bool{}}
			for _, g := range tc.granted {
				svc.granted[g] = true
			}
			cfg := &config.Config{}
			cfg.Auth.Anonymous.Enabled = tc.anonymous
			cfg.Auth.Anonymous.Role = "user"
			h := NewHandler(team.NewService(stubOwnerSearchRepo{}), svc, nil, cfg)

			var handler http.HandlerFunc
			for _, r := range h.Routes() {
				if r.Path == "/api/v1/owners/search" && r.Method == http.MethodGet {
					handler = r.Handler
					for i := len(r.Middleware) - 1; i >= 0; i-- {
						handler = r.Middleware[i](handler)
					}
				}
			}
			if handler == nil {
				t.Fatal("no route for GET /api/v1/owners/search")
			}

			req := httptest.NewRequest(http.MethodGet, "/api/v1/owners/search?q=ja", nil)
			if !tc.anonymous {
				req.Header.Set("X-API-Key", "k")
			}
			rec := httptest.NewRecorder()
			handler(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
