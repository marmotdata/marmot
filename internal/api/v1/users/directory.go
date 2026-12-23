package users

import (
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/user"
)

// directoryPermissions open the member directory: reading members, or editing something people are assigned to, which is where the owner and member pickers appear.
var directoryPermissions = []struct{ resourceType, action string }{
	{"users", "view"},
	{"assets", "manage"},
	{"glossary", "manage"},
	{"teams", "manage"},
	{"ingestion", "manage"},
}

// RequireDirectoryAccess lets a request through when its principal holds any of the directory permissions, so searching members by name is open to those who read members or assign people to things and not to every signed-in or anonymous caller. Anonymous requests are judged by the anonymous role, as RequirePermission does. It runs after WithAuth.
func RequireDirectoryAccess(userService user.Service) func(http.HandlerFunc) http.HandlerFunc {
	return func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if _, ok := common.PrincipalFromContext(r.Context()); !ok {
				common.RespondError(w, http.StatusUnauthorized, "Authentication required")
				return
			}
			for _, p := range directoryPermissions {
				ok, err := holdsPermission(r, userService, p.resourceType, p.action)
				if err != nil {
					common.RespondError(w, http.StatusInternalServerError, "Failed to check permissions")
					return
				}
				if ok {
					next(w, r)
					return
				}
			}
			common.RespondError(w, http.StatusForbidden, "Permission denied")
		}
	}
}

// holdsPermission answers one permission check the way RequirePermission does: from the anonymous role for anonymous requests, from the database for members so a role change applies at once, and from the principal otherwise.
func holdsPermission(r *http.Request, userService user.Service, resourceType, action string) (bool, error) {
	ctx := r.Context()
	if common.BeyondAudience(ctx, resourceType, action) {
		return false, nil
	}
	if usr, ok := common.GetAuthenticatedUser(ctx); ok {
		if anon, isAnon := common.GetAnonymousContext(ctx); isAnon && usr.Username == "anonymous" {
			perms, err := userService.GetPermissionsByRoleName(ctx, anon.RoleName)
			if err != nil {
				return false, err
			}
			for _, p := range perms {
				if p.ResourceType == resourceType && p.Action == action {
					return true, nil
				}
			}
			return false, nil
		}
		return userService.HasPermission(ctx, usr.ID, resourceType, action)
	}
	p, ok := common.PrincipalFromContext(ctx)
	return ok && p.HasPermission(resourceType, action), nil
}
