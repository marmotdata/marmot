// Package models serves the language models an instance connects to and the defaults chosen for chat and agents.
package models

import (
	"context"
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// Handler serves /api/v1/models.
type Handler struct {
	service     *modelconn.Service
	userService user.Service
	authService auth.Service
	config      *config.Config
	agents      Agents
}

// Agents tells which agents use a model. It is tasks.Service.
type Agents interface {
	// CountByModel is how many agents name each connection, by its id.
	CountByModel(ctx context.Context) (map[string]int, error)
	// ReadableNames are the names of those agents whose results viewer may read.
	ReadableNames(ctx context.Context, viewer auth.Principal, ids []string) (map[string]string, error)
}

// NewHandler serves the connections service keeps.
func NewHandler(service *modelconn.Service, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	return &Handler{service: service, userService: userService, authService: authService, config: cfg}
}

// WithAgents has the handler say which agents use a model. Without it no model has any.
func (h *Handler) WithAgents(a Agents) *Handler {
	h.agents = a
	return h
}

func (h *Handler) route(path, method string, handler http.HandlerFunc, action string, extra ...func(http.HandlerFunc) http.HandlerFunc) common.Route {
	mw := []func(http.HandlerFunc) http.HandlerFunc{
		common.WithAuth(h.userService, h.authService, h.config),
		common.RequirePermission(h.userService, "models", action),
	}
	return common.Route{Path: path, Method: method, Handler: handler, Middleware: append(mw, extra...)}
}

// Routes lists the endpoints. Listing a service's models calls an address someone typed, so it is rate limited too. A test sends a request to a model, which costs money and time, so both test routes are rate limited.
func (h *Handler) Routes() []common.Route {
	testLimit := common.WithRateLimit(h.config, 20, 60)
	return []common.Route{
		h.route("/api/v1/models", http.MethodGet, h.list, "view"),
		h.route("/api/v1/models", http.MethodPost, h.create, "manage"),
		h.route("/api/v1/models/defaults", http.MethodGet, h.getDefaults, "view"),
		h.route("/api/v1/models/defaults", http.MethodPut, h.setDefaults, "manage"),
		h.route("/api/v1/models/sensitive-data", http.MethodGet, h.getSensitiveData, "view"),
		h.route("/api/v1/models/sensitive-data", http.MethodPut, h.setSensitiveData, "manage"),
		h.route("/api/v1/models/usage", http.MethodGet, h.usage, "view"),
		h.route("/api/v1/models/suggest-location", http.MethodPost, h.suggestLocation, "manage"),
		h.route("/api/v1/models/found", http.MethodGet, h.found, "manage", common.WithRateLimit(h.config, 20, 60)),
		h.route("/api/v1/models/offered", http.MethodPost, h.offered, "manage", common.WithRateLimit(h.config, 60, 60)),
		h.route("/api/v1/models/test", http.MethodPost, h.testInput, "manage", testLimit),
		h.route("/api/v1/models/{id}", http.MethodGet, h.get, "view"),
		h.route("/api/v1/models/{id}", http.MethodPut, h.update, "manage"),
		h.route("/api/v1/models/{id}", http.MethodDelete, h.delete, "manage"),
		h.route("/api/v1/models/{id}/test", http.MethodPost, h.test, "manage", testLimit),
	}
}
