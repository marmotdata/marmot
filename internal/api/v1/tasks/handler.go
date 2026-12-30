// Package tasks serves the agents Marmot runs over HTTP: making and changing them, their runs and results, drafting one from a sentence, and the webhooks that start them. The API calls an agent a task, its first name, since /api/v1/agents is where agents that run elsewhere report. A change an agent asks for is read and decided at /api/v1/actions.
package tasks

import (
	"context"
	"net/http"

	"github.com/google/uuid"

	actionsAPI "github.com/marmotdata/marmot/internal/api/v1/actions"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	core "github.com/marmotdata/marmot/internal/core/tasks"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// maxBody bounds a definition, which is mostly its instructions.
const maxBody = 256 << 10

// Changes reads what agents asked for. The actions service implements it.
type Changes interface {
	List(ctx context.Context, by auth.Principal, f actions.Filter) ([]*actions.Proposal, int, error)
	ListForTask(ctx context.Context, taskID string, f actions.Filter) ([]*actions.Proposal, int, error)
	Counts(ctx context.Context, by auth.Principal, f actions.Filter) (map[string]int, error)
	CountsForTask(ctx context.Context, taskID string, f actions.Filter) (map[string]int, error)
}

// Handler serves agents and their runs.
type Handler struct {
	service     *core.Service
	changes     Changes
	presenter   Presenter
	userService user.Service
	authService auth.Service
	config      *config.Config
}

// Presenter says of changes what the person looking may do about them. The handler of /api/v1/actions is one.
type Presenter interface {
	Present(ctx context.Context, in actions.SignIn, ps ...*actions.Proposal) ([]*actionsAPI.Action, error)
}

// NewHandler serves the agents service runs. service is nil where the configuration switches agents off: capabilities then says so and every other route answers 501. changes is nil when nothing on this instance runs tools, and no agent has asked for a change then: presenter is not asked.
func NewHandler(service *core.Service, changes Changes, presenter Presenter, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	// A server without tools has a nil *actions.Service, which is not a nil Changes until it is made one
	if s, ok := changes.(*actions.Service); ok && s == nil {
		changes = nil
	}
	return &Handler{service: service, changes: changes, presenter: presenter, userService: userService, authService: authService, config: cfg}
}

type middleware = func(http.HandlerFunc) http.HandlerFunc

// Routes lists the endpoints. The permission to manage agents lets someone make their own: whose an agent is and who may read what it found is the service's to say, on every one of these.
func (h *Handler) Routes() []common.Route {
	route := func(method, path string, handler http.HandlerFunc, needs [][2]string, extra ...middleware) common.Route {
		mw := []middleware{common.WithAuth(h.userService, h.authService, h.config)}
		for _, n := range needs {
			mw = append(mw, common.RequirePermission(h.userService, n[0], n[1]))
		}
		if path != "/api/v1/tasks/capabilities" {
			mw = append(mw, h.enabled)
		}
		return common.Route{Path: path, Method: method, Handler: handler, Middleware: append(mw, extra...)}
	}
	var (
		view   = [][2]string{{resource, actionView}}
		manage = [][2]string{{resource, actionManage}}
		tools  = [][2]string{{resource, actionManage}, {toolResource, toolUse}}
		change = [][2]string{{resource, actionView}, {toolResource, toolUse}}
	)
	return []common.Route{
		route(http.MethodGet, "/api/v1/tasks/capabilities", h.capabilities, view),
		route(http.MethodGet, "/api/v1/tasks/overview", h.overview, view),
		route(http.MethodGet, "/api/v1/tasks", h.list, view),
		route(http.MethodPost, "/api/v1/tasks", h.create, manage, notAssistant),
		route(http.MethodGet, "/api/v1/tasks/{id}", h.get, view),
		route(http.MethodPut, "/api/v1/tasks/{id}", h.update, manage, notAssistant),
		route(http.MethodDelete, "/api/v1/tasks/{id}", h.delete, manage, notAssistant),
		route(http.MethodPost, "/api/v1/tasks/{id}/rename", h.rename, manage, notAssistant),
		route(http.MethodPost, "/api/v1/tasks/{id}/pause", h.pause, manage),
		route(http.MethodPost, "/api/v1/tasks/{id}/resume", h.resume, manage, notAssistant),
		route(http.MethodPost, "/api/v1/tasks/{id}/actions/pause", h.pauseActions, manage),
		route(http.MethodPost, "/api/v1/tasks/{id}/actions/resume", h.resumeActions, manage, notAssistant),
		route(http.MethodPost, "/api/v1/tasks/{id}/held-events/run", h.runHeldEvents, manage, notAssistant),
		route(http.MethodPost, "/api/v1/tasks/{id}/held-events/discard", h.discardHeldEvents, manage, notAssistant),

		route(http.MethodGet, "/api/v1/tasks/{id}/runs", h.listRuns, view),
		route(http.MethodPost, "/api/v1/tasks/{id}/runs", h.runNow, manage, notAssistant),
		route(http.MethodGet, "/api/v1/task-runs", h.listResults, view),
		route(http.MethodGet, "/api/v1/task-runs/{id}", h.getRun, view),
		route(http.MethodPost, "/api/v1/task-runs/{id}/cancel", h.cancelRun, manage),

		// The assistant may draft. Taking a draft is part of saving it.
		route(http.MethodPost, "/api/v1/tasks/draft", h.draft, manage),
		route(http.MethodGet, "/api/v1/task-drafts/{id}", h.getDraft, manage),
		route(http.MethodPost, "/api/v1/task-drafts/{id}/take", h.takeDraft, manage, notAssistant),

		route(http.MethodGet, "/api/v1/task-event-sources", h.eventSources, view),
		route(http.MethodGet, "/api/v1/task-actions/sources/{source}", h.sourceActions, tools),
		route(http.MethodGet, "/api/v1/task-proposals", h.listChanges, change),

		// A source's URL is half of what a sender needs, so the assistant is not shown it either.
		route(http.MethodGet, "/api/v1/task-alert-sources", h.listAlertSources, manage, notAssistant, adminOnly),
		route(http.MethodPost, "/api/v1/task-alert-sources", h.createAlertSource, manage, notAssistant, adminOnly),
		route(http.MethodPost, "/api/v1/task-alert-sources/{id}/rotate", h.rotateAlertSource, manage, notAssistant, adminOnly),
		route(http.MethodDelete, "/api/v1/task-alert-sources/{id}", h.deleteAlertSource, manage, notAssistant, adminOnly),

		// Whoever sends to a webhook has no sign-in: the URL and the secret are what it is checked by.
		{Path: "/api/v1/hooks/tasks/{endpoint}", Method: http.MethodPost, Handler: h.webhook},
	}
}

// enabled answers for an instance without agents, and for an id that is not one and so names nothing.
func (h *Handler) enabled(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.service == nil {
			common.RespondCoded(w, http.StatusNotImplemented, codeDisabled, "Agents are switched off on this instance")
			return
		}
		if id := r.PathValue("id"); id != "" && uuid.Validate(id) != nil {
			respond(w, r, core.ErrNotFound)
			return
		}
		next(w, r)
	}
}

// notAssistant refuses what a person does themselves. It answers before the agent is looked at, so a refusal says nothing about it.
func notAssistant(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if origin.IsAssistant(r.Context()) {
			respond(w, r, errAssistant)
			return
		}
		next(w, r)
	}
}

// adminOnly is for what reaches past one's own agents. The service asks the same.
func adminOnly(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if p := principal(r); p == nil || !p.IsAdmin() {
			respond(w, r, core.ErrAlertSourceAdminOnly)
			return
		}
		next(w, r)
	}
}

func principal(r *http.Request) auth.Principal {
	p, _ := common.PrincipalFromContext(r.Context())
	return p
}

func actor(r *http.Request) core.Actor { return core.Actor{Principal: principal(r)} }
