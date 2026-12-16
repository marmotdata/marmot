package users

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// directoryUserService answers permission checks from a fixed set and lists one active member, which is all the directory search reaches.
type directoryUserService struct {
	user.Service
	granted   map[string]bool
	roleGrant map[string][]user.Permission
}

func (f *directoryUserService) ValidateAPIKey(_ context.Context, key string) (*user.User, error) {
	if key != "k" {
		return nil, user.ErrInvalidAPIKey
	}
	return &user.User{ID: "caller", Username: "caller", Active: true}, nil
}

func (f *directoryUserService) HasPermission(_ context.Context, _, resourceType, action string) (bool, error) {
	return f.granted[resourceType+":"+action], nil
}

func (f *directoryUserService) GetPermissionsByRoleName(_ context.Context, roleName string) ([]user.Permission, error) {
	return f.roleGrant[roleName], nil
}

func (f *directoryUserService) List(_ context.Context, _ user.Filter) ([]*user.User, int, error) {
	return []*user.User{{ID: "u1", Username: "jane@example.com", Name: "Jane", Active: true}}, 1, nil
}

// The built-in user role reads the catalog and nothing else.
var readOnlyRole = map[string][]user.Permission{"user": {
	{ResourceType: "assets", Action: "view"},
	{ResourceType: "glossary", Action: "view"},
	{ResourceType: "ingestion", Action: "view"},
	{ResourceType: "teams", Action: "view"},
	{ResourceType: "metrics", Action: "view"},
}}

// Searching for members lists who has an account, so it is open to those who read members or who assign people to things, and not to everyone who can sign in or browse anonymously.
func TestSearchUsers_NeedsMemberDirectoryAccess(t *testing.T) {
	for _, tc := range []struct {
		name      string
		granted   []string
		anonymous bool
		want      int
	}{
		{name: "member who only reads the catalog", granted: []string{"assets:view", "glossary:view", "teams:view"}, want: http.StatusForbidden},
		{name: "anonymous visitor with the read-only role", anonymous: true, want: http.StatusForbidden},
		{name: "member who reads members", granted: []string{"users:view"}, want: http.StatusOK},
		{name: "member who edits asset owners", granted: []string{"assets:manage"}, want: http.StatusOK},
		{name: "member who edits glossary owners", granted: []string{"glossary:manage"}, want: http.StatusOK},
		{name: "member who edits teams", granted: []string{"teams:manage"}, want: http.StatusOK},
		{name: "member who edits pipeline owners", granted: []string{"ingestion:view", "ingestion:manage"}, want: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := &directoryUserService{granted: map[string]bool{}, roleGrant: readOnlyRole}
			for _, g := range tc.granted {
				svc.granted[g] = true
			}
			cfg := &config.Config{}
			cfg.Auth.Anonymous.Enabled = tc.anonymous
			cfg.Auth.Anonymous.Role = "user"
			h := NewHandler(svc, nil, cfg)

			req := httptest.NewRequest(http.MethodGet, "/api/v1/users/search?q=ja", nil)
			if !tc.anonymous {
				req.Header.Set("X-API-Key", "k")
			}
			rec := httptest.NewRecorder()
			wire(t, h, http.MethodGet, "/api/v1/users/search")(rec, req)

			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d (body %s)", rec.Code, tc.want, rec.Body.String())
			}
		})
	}
}
