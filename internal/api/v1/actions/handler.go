// Package actions serves the changes people and agents ask for through plugin tools: reading them, deciding them and pausing them all. No route asks for a change, and only a person signed in as themselves decides one.
package actions

import (
	"context"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// maxBody bounds a decision, which is a version and a line of text.
const maxBody = 16 << 10

// Handler serves /api/v1/actions and /api/v1/action-rules.
type Handler struct {
	service     *core.Service
	db          *pgxpool.Pool
	userService user.Service
	authService auth.Service
	config      *config.Config
}

// NewHandler serves the changes service keeps.
func NewHandler(service *core.Service, db *pgxpool.Pool, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	return &Handler{service: service, db: db, userService: userService, authService: authService, config: cfg}
}

type middleware = func(http.HandlerFunc) http.HandlerFunc

// Routes lists the endpoints. What each person may see or decide within them is the service's to say.
func (h *Handler) Routes() []common.Route {
	route := func(method, path string, handler http.HandlerFunc, needs [][2]string, extra ...middleware) common.Route {
		mw := []middleware{common.WithAuth(h.userService, h.authService, h.config)}
		for _, n := range needs {
			mw = append(mw, common.RequirePermission(h.userService, n[0], n[1]))
		}
		return common.Route{Path: path, Method: method, Handler: handler, Middleware: append(mw, extra...)}
	}
	var (
		use    = [][2]string{{"tool", "use"}}
		decide = [][2]string{{"tool", "use"}, {"tool", "approve"}}
		plan   = [][2]string{{"tool", "use"}, {"tool", "approve"}, {"assets", "view"}}
		manage = [][2]string{{"tool", "manage"}}
		// The log says what the catalog said
		readsLog = [][2]string{{"tool", "manage"}, {"assets", "view"}}
	)
	return []common.Route{
		// Not /assets/{id}/tools, which would clash with routes such as /assets/tags/{id}.
		route(http.MethodGet, "/api/v1/assets/tools/{id}", h.assetTools, [][2]string{{"tool", "use"}, {"assets", "view"}}),
		route(http.MethodGet, "/api/v1/actions", h.list, use),
		route(http.MethodGet, "/api/v1/actions/settings", h.getSettings, manage),
		route(http.MethodPut, "/api/v1/actions/settings", h.putSettings, manage),
		// Not /actions/rules/{id}, which would clash with /actions/{id}/approve.
		route(http.MethodGet, "/api/v1/action-rules", h.listRules, use),
		route(http.MethodPost, "/api/v1/action-rules", h.denyRule, decide, h.signedIn),
		// Somebody who may no longer approve can still end what they said.
		route(http.MethodDelete, "/api/v1/action-rules/{id}", h.withdrawRule, use, h.signedIn),
		route(http.MethodGet, "/api/v1/actions/log", h.readLog, readsLog),
		route(http.MethodGet, "/api/v1/actions/log/export", h.exportLog, readsLog, common.WithRateLimit(h.config, 10, 60)),
		// Checking the log reads all of it.
		route(http.MethodGet, "/api/v1/actions/log/verify", h.verifyLog, manage, common.WithRateLimit(h.config, 10, 60)),
		route(http.MethodGet, "/api/v1/actions/{id}", h.get, use),
		route(http.MethodGet, "/api/v1/actions/{id}/events", h.events, use),
		route(http.MethodPost, "/api/v1/actions/{id}/approve", h.approve, decide, h.signedIn),
		// No permission is asked for, as for one's own notifications: whoever asked for a change may always withdraw it. The service refuses anyone else without permission to approve.
		route(http.MethodPost, "/api/v1/actions/{id}/reject", h.reject, nil, h.signedIn),
		route(http.MethodPost, "/api/v1/actions/{id}/replan", h.replan, plan, h.signedIn),
		route(http.MethodPost, "/api/v1/actions/{id}/undo", h.undo, plan, h.signedIn),
		route(http.MethodPost, "/api/v1/actions/{id}/followed-up", h.followedUp, use, h.signedIn),
	}
}

type personKey struct{}

// signedIn admits only a person's own sign-in and hands them to the handler. It answers before the change is looked at, so a refusal says nothing about it.
func (h *Handler) signedIn(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		who, err := h.person(r)
		if err != nil {
			respond(w, r, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), personKey{}, who)))
	}
}

// personOf is who signedIn admitted. Without it, it is the zero Person, who decides nothing.
func personOf(r *http.Request) core.Person {
	who, _ := r.Context().Value(personKey{}).(core.Person)
	return who
}

// person asks the service who is behind a request, which is the only way to a core.Person.
func (h *Handler) person(r *http.Request) (core.Person, error) {
	return h.service.SignedIn(r.Context(), SignIn(r))
}

// SignIn is what a request authenticated with.
func SignIn(r *http.Request) core.SignIn {
	principal, _ := common.PrincipalFromContext(r.Context())
	credential, _ := common.CredentialFromContext(r.Context())
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return core.SignIn{Principal: principal, Credential: credential, Token: strings.TrimSpace(token)}
}

func principal(r *http.Request) auth.Principal {
	p, _ := common.PrincipalFromContext(r.Context())
	return p
}

func isUUID(s string) bool { return uuid.Validate(s) == nil }
