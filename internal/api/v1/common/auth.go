package common

import (
	"context"
	"net/http"
	"sync"

	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
)

var (
	anonymousUser     *user.User
	anonymousUserLock sync.RWMutex
)

// GetAnonymousUser returns a singleton anonymous user with the specified role
func GetAnonymousUser(roleName string) *user.User {
	anonymousUserLock.RLock()
	if anonymousUser != nil && anonymousUser.Roles[0].Name == roleName {
		defer anonymousUserLock.RUnlock()
		return anonymousUser
	}
	anonymousUserLock.RUnlock()

	anonymousUserLock.Lock()
	defer anonymousUserLock.Unlock()

	if anonymousUser != nil && anonymousUser.Roles[0].Name == roleName {
		return anonymousUser
	}

	anonymousUser = &user.User{
		ID:       uuid.MustParse("00000000-0000-0000-0000-000000000000").String(), // Fixed ID for anonymous user
		Username: "anonymous",
		Name:     "Anonymous User",
		Active:   true,
		Roles: []user.Role{
			{
				Name: roleName,
			},
		},
	}
	return anonymousUser
}

// AnonymousContext represents an authentication context for anonymous access
type AnonymousContext struct {
	RoleName string
}

// WithAnonymousContext adds anonymous context to the request context
func WithAnonymousContext(ctx context.Context, role string) context.Context {
	return context.WithValue(ctx, "anonymous_role", AnonymousContext{RoleName: role})
}

// GetAnonymousContext retrieves anonymous context from the request context
func GetAnonymousContext(ctx context.Context) (AnonymousContext, bool) {
	val, ok := ctx.Value("anonymous_role").(AnonymousContext)
	return val, ok
}

// CreatedBy returns the id to store in a created_by column that references
// users, or nil when the caller has no row there. Anonymous access and the
// operator token reach handlers with a user built in memory, and a service
// account has no user at all. Inserting any of their ids fails the foreign
// key, which surfaced as "Failed to create service account" for an anonymous
// admin.
func CreatedBy(ctx context.Context) *string {
	u, ok := GetAuthenticatedUser(ctx)
	if !ok || u == nil || IsSyntheticUser(u) {
		return nil
	}
	id := u.ID
	return &id
}

// IsSyntheticUser reports whether u was built in memory for anonymous or
// operator access rather than loaded from the users table. Both usernames are
// reserved, so a real user can never match.
func IsSyntheticUser(u *user.User) bool {
	return u.Username == "anonymous" || u.Username == "operator"
}

// IsVisitor reports whether p is somebody without an account, whom anonymous access lets in.
func IsVisitor(p auth.Principal) bool {
	return p == nil || p.AsUser() != nil && p.AsUser().Username == "anonymous"
}

// PrincipalFromContext retrieves the authenticated Principal from the request context.
func PrincipalFromContext(ctx context.Context) (auth.Principal, bool) {
	p, ok := ctx.Value(PrincipalContextKey).(auth.Principal)
	return p, ok
}

// CanManageIngestion reports whether the caller may manage ingestion. Only
// those callers see a pipeline's own settings, such as the host and account it
// connects with; viewers get the settings every plugin shares.
func CanManageIngestion(r *http.Request) bool {
	p, ok := PrincipalFromContext(r.Context())
	return ok && p.HasPermission("ingestion", "manage")
}
