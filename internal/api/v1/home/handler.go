// Package home serves what the Home page shows.
package home

import (
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	core "github.com/marmotdata/marmot/internal/core/home"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

type Handler struct {
	service     *core.Service
	userService user.Service
	authService auth.Service
	config      *config.Config
}

func NewHandler(service *core.Service, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	return &Handler{service: service, userService: userService, authService: authService, config: cfg}
}

// Routes asks for no permission of its own, as for one's own notifications: the service reads only the kinds the caller may.
func (h *Handler) Routes() []common.Route {
	return []common.Route{{
		Path: "/api/v1/home/needs", Method: http.MethodGet, Handler: h.needs,
		Middleware: []func(http.HandlerFunc) http.HandlerFunc{common.WithAuth(h.userService, h.authService, h.config)},
	}}
}

// @Summary List what waits for the caller
// @Description Up to three things that wait for the current person, what names them or is theirs first, and how many of each kind there are: changes they may approve now, pipelines they look after whose last run failed and knowledge entries of theirs that are due for review. Only kinds they may see are read, and one that could not be read is named. A job of the catalog whose newest run failed in the last day is told of beside them, with how many others there are, to whoever may view it. A caller without a user account gets nothing.
// @Tags users
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} core.Needs
// @Failure 401 {object} common.ErrorResponse
// @ID getHomeNeeds
// @Router /api/v1/home/needs [get]
func (h *Handler) needs(w http.ResponseWriter, r *http.Request) {
	var by auth.Principal
	if common.CreatedBy(r.Context()) != nil {
		by, _ = common.PrincipalFromContext(r.Context())
	}
	w.Header().Set("Cache-Control", "no-store")
	common.RespondJSON(w, http.StatusOK, h.service.Needs(r.Context(), by))
}
