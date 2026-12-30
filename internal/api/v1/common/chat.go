package common

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// chatPath is the route a chat turn is authenticated for: the one the assistant reads the catalog through.
const chatPath = "/api/v1/mcp"

// AuthenticateChatToken returns who a chat token acts as, narrowed to its channel's audience, with every check a request gets: a deactivated account, a pending password change or two-factor enrolment and an audience that cannot be read are all refused. It is the only way to build the assistant's Caller for a chat turn, and it takes nothing but a chat token. On a refusal the principal is nil and the status is what REST would have answered.
func AuthenticateChatToken(ctx context.Context, userService user.Service, authService auth.Service, cfg *config.Config, token string) (auth.Principal, auth.Credential, int) {
	if token == "" {
		return nil, auth.Credential{}, http.StatusUnauthorized
	}
	authed, status := AuthenticateToken(origin.WithAssistant(ctx), userService, authService, cfg, chatPath, token)
	if status != http.StatusOK {
		return nil, auth.Credential{}, status
	}
	p, ok := PrincipalFromContext(authed)
	cred, _ := CredentialFromContext(authed)
	if !ok || p == nil || cred.Type != auth.CredentialChat {
		return nil, auth.Credential{}, http.StatusUnauthorized
	}
	return p, cred, http.StatusOK
}

var chatWrites map[string]bool

// SetChatWrites registers the routes a chat token may send anything but a read to: those the assistant is allowed to ask for. Every other one is refused, whatever the person may do themselves, so no credential, role, sign-in or approval comes of a chat token. Until it is set, only the catalog can be read.
func SetChatWrites(routes []Route) {
	allowed := map[string]bool{}
	for _, r := range routes {
		allowed[r.Method+" "+routeShape(r.Path)] = true
	}
	chatWrites = allowed
}

var pathParam = regexp.MustCompile(`\{[^}]*\}`)

// routeShape is a route's path whatever its parameters are called and however it is registered: with its method in front, or for a trailing slash.
func routeShape(pattern string) string {
	if i := strings.IndexByte(pattern, '/'); i > 0 {
		pattern = pattern[i:]
	}
	return pathParam.ReplaceAllString(strings.TrimSuffix(strings.TrimSuffix(pattern, "/{$}"), "/"), "{}")
}

// chatMay reports whether a chat token may make r at all. It goes by the route that matched rather than by the path, so one route is never taken for another.
func chatMay(r *http.Request) bool {
	if r.Method == http.MethodGet || r.Method == http.MethodHead || r.URL.Path == chatPath {
		return true
	}
	return r.Pattern != "" && chatWrites[r.Method+" "+routeShape(r.Pattern)]
}

// BeyondAudience reports whether the request is held to a channel's audience and asks for more than that allows. Every check that looks a person's permissions up by their id, or lets them through for what they own, asks this first.
func BeyondAudience(ctx context.Context, resourceType, action string) bool {
	p, ok := PrincipalFromContext(ctx)
	return ok && auth.IsNarrowed(p) && !p.HasPermission(resourceType, action)
}

// channelPaths are the parts of the API whose answers depend only on permissions, so what a narrowed person reads there is what their audience may read too. Everything else is refused to them, since it may answer with what is theirs alone, such as notifications, saved queries and their own account. A new route is refused until it is added here.
var channelPaths = []string{
	"answers", "assets", "docs", "glossary", "ingestion/runs", "knowledge", "land", "lineage", "mcp", "metrics", "mrn", "owners", "products", "runs", "search", "teams",
}

// channelTaskPaths are open to a narrowed person whose audience may read every agent's results. Otherwise they answer with those of the agents the person owns, which the audience may not read.
var channelTaskPaths = []string{"tasks", "task-runs", "task-proposals"}

func openToChannels(r *http.Request, p auth.Principal) bool {
	rest, ok := strings.CutPrefix(r.URL.Path, "/api/v1/")
	if !ok {
		return false
	}
	under := func(paths []string) bool {
		return slices.ContainsFunc(paths, func(path string) bool { return rest == path || strings.HasPrefix(rest, path+"/") })
	}
	return under(channelPaths) || r.Method == http.MethodGet && p.HasPermission("tasks", "read") && under(channelTaskPaths)
}
