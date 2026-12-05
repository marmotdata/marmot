// Package hostidentity serves which identities a source can sign in with on
// this server, so the add source form offers them only where they work.
package hostidentity

import (
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/hostidentity"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

type Handler struct {
	detector    hostidentity.Detector
	userService user.Service
	authService auth.Service
	config      *config.Config
}

func NewHandler(detector hostidentity.Detector, userService user.Service, authService auth.Service, config *config.Config) *Handler {
	return &Handler{detector: detector, userService: userService, authService: authService, config: config}
}

// Routes lets only those who may set up sources read which identities Marmot
// signs in with.
func (h *Handler) Routes() []common.Route {
	return []common.Route{
		{
			Path:   "/api/v1/host-identities",
			Method: http.MethodGet,
			Middleware: []func(http.HandlerFunc) http.HandlerFunc{
				common.WithAuth(h.userService, h.authService, h.config),
				common.RequirePermission(h.userService, "ingestion", "manage"),
			},
			Handler: h.list,
		},
	}
}

// ListResponse lists the identities this server holds.
type ListResponse struct {
	Identities []hostidentity.Identity `json:"identities"`
} // @name HostIdentities

// @Summary List the identities Marmot can sign in to sources with
// @Description Which identities a source can sign in with instead of a secret on this server: Marmot's own identity, with its issuer and key set URL, wherever the server has an issuer, and the service account of the Kubernetes cluster Marmot runs in. Never returns a token.
// @Tags plugins
// @Produce json
// @Success 200 {object} ListResponse
// @Failure 403 {object} common.ErrorResponse
// @ID listHostIdentities
// @Router /api/v1/host-identities [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	common.RespondJSON(w, http.StatusOK, ListResponse{Identities: h.detector.Detect()})
}
