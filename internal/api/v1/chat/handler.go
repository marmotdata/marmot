// Package chat serves the chat bots Marmot answers through, the channels teams chose for them and the chat accounts people linked. No route returns a bot's token, and none logs one.
package chat

import (
	"context"
	"net/http"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/team"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/integrations/chatops"
	"github.com/marmotdata/marmot/pkg/config"
)

// Teams names the teams channels belong to. It is team.Service.
type Teams interface {
	GetTeam(ctx context.Context, id string) (*team.Team, error)
}

// Deps are what the handler serves.
type Deps struct {
	Service     *chatops.Service
	Connections *chatops.Connections
	// Platforms are those a bot can be connected on, in the order they are shown.
	Platforms []Platform
	Teams     Teams
	// HasKey is whether the server has an encryption key to store a token with.
	HasKey bool
}

// Handler serves /api/v1/chat and what teams choose about chat.
type Handler struct {
	Deps
	userService user.Service
	authService auth.Service
	config      *config.Config
}

// NewHandler serves deps.
func NewHandler(deps Deps, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	return &Handler{Deps: deps, userService: userService, authService: authService, config: cfg}
}

type middleware = func(http.HandlerFunc) http.HandlerFunc

// Routes lists the endpoints. What calls a platform is rate limited, since platforms limit the bot as a whole. The channels of a bot can be private ones, so their names go to whoever manages chat, or the channels of the team in the path. Those a team chose are for everyone in it.
func (h *Handler) Routes() []common.Route {
	signIn := common.WithAuth(h.userService, h.authService, h.config)
	route := func(method, path string, handler http.HandlerFunc, checks ...middleware) common.Route {
		return common.Route{Method: method, Path: "/api/v1" + path, Handler: handler, Middleware: append([]middleware{signIn}, checks...)}
	}
	manage := common.RequirePermission(h.userService, "chat", "manage")
	link := common.RequirePermission(h.userService, "chat", "link")
	teams := common.RequirePermission(h.userService, "teams", "view")
	noApps := apiauth.RefuseAppTokens(h.authService)
	calls, lists := common.WithRateLimit(h.config, 20, 60), common.WithRateLimit(h.config, 60, 60)
	return []common.Route{
		route(http.MethodGet, "/chat/status", h.status, link),
		route(http.MethodGet, "/chat/platforms", h.listPlatforms, manage),
		route(http.MethodGet, "/chat/settings", h.getSettings, manage),
		route(http.MethodPut, "/chat/settings", h.setSettings, manage),

		route(http.MethodGet, "/chat/connections", h.listConnections, manage),
		route(http.MethodPost, "/chat/connections", h.createConnection, manage, noApps, calls),
		route(http.MethodPost, "/chat/connections/verify", h.verifyConnection, manage, noApps, calls),
		route(http.MethodGet, "/chat/connections/{id}", h.getConnection, manage),
		route(http.MethodPut, "/chat/connections/{id}", h.updateConnection, manage, noApps, calls),
		route(http.MethodDelete, "/chat/connections/{id}", h.deleteConnection, manage),
		route(http.MethodPost, "/chat/connections/{id}/test", h.testConnection, manage, calls),
		route(http.MethodGet, "/chat/connections/{id}/channels", h.connectionChannels, manage, lists),
		route(http.MethodGet, "/chat/connections/{id}/links", h.connectionLinks, manage),
		route(http.MethodGet, "/chat/destinations", h.listAllDestinations, manage),

		route(http.MethodGet, "/chat/links", h.listLinks, link),
		route(http.MethodPost, "/chat/links/code", h.createLinkCode, link, calls),
		route(http.MethodDelete, "/chat/links/{id}", h.deleteLink, h.linkOrManage),

		route(http.MethodGet, "/teams/{id}/chat-workspaces", h.teamWorkspaces, teams, h.managesTeam),
		route(http.MethodGet, "/teams/{id}/chat-channels", h.teamChannels, teams, h.managesTeam, lists),
		route(http.MethodGet, "/teams/{id}/chat-destinations", h.listDestinations, teams, h.readsTeam),
		route(http.MethodPost, "/teams/{id}/chat-destinations", h.createDestination, teams, h.managesTeam, calls),
		route(http.MethodGet, "/teams/{id}/chat-destinations/{destinationId}", h.getDestination, teams, h.readsTeam),
		route(http.MethodPut, "/teams/{id}/chat-destinations/{destinationId}", h.updateDestination, teams, h.managesTeam),
		route(http.MethodDelete, "/teams/{id}/chat-destinations/{destinationId}", h.deleteDestination, teams, h.managesTeam),
		route(http.MethodPost, "/teams/{id}/chat-destinations/{destinationId}/test", h.testDestination, teams, h.managesTeam, calls),
	}
}

// linkOrManage lets through whoever may link an account of their own or manages everyone's. The handler removes only what each may.
func (h *Handler) linkOrManage(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		action := "link"
		if p, ok := common.PrincipalFromContext(r.Context()); ok && p != nil && p.HasPermission("chat", "manage") {
			action = "manage"
		}
		common.RequirePermission(h.userService, "chat", action)(next)(w, r)
	}
}

// managesTeam lets through whoever may choose the channels of the team in the path. Owning the team is not enough for someone who asks in a channel, since those who read the answer do not own it.
func (h *Handler) managesTeam(next http.HandlerFunc) http.HandlerFunc {
	return h.teamOnly(h.Service.MayManage, next)
}

// readsTeam lets through whoever may see which channels the team in the path chose. Someone who asks in a channel is refused here as well.
func (h *Handler) readsTeam(next http.HandlerFunc) http.HandlerFunc {
	return h.teamOnly(h.Service.MayRead, next)
}

func (h *Handler) teamOnly(allowed func(context.Context, auth.Principal, string) (bool, error), next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, ok := common.PrincipalFromContext(r.Context())
		if !ok || p == nil {
			common.RespondCoded(w, http.StatusUnauthorized, "not_signed_in", "Authentication required")
			return
		}
		may := false
		if !auth.IsNarrowed(p) {
			var err error
			if may, err = allowed(r.Context(), p, r.PathValue("id")); err != nil {
				respond(w, r, err)
				return
			}
		}
		if !may {
			respond(w, r, chatops.ErrForbidden)
			return
		}
		next(w, r)
	}
}
