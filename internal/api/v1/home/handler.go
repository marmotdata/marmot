// Package home serves what the Home page shows.
package home

import (
	"net/http"

	"github.com/rs/zerolog/log"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	core "github.com/marmotdata/marmot/internal/core/home"
	"github.com/marmotdata/marmot/internal/core/learned"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

type Handler struct {
	service     *core.Service
	userService user.Service
	authService auth.Service
	config      *config.Config
	learned     *learned.Service
}

func NewHandler(service *core.Service, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	return &Handler{service: service, userService: userService, authService: authService, config: cfg}
}

// WithLearned adds what Marmot worked out by itself.
func (h *Handler) WithLearned(s *learned.Service) *Handler {
	h.learned = s
	return h
}

func (h *Handler) Routes() []common.Route {
	withAuth := common.WithAuth(h.userService, h.authService, h.config)
	return []common.Route{
		// Asks for no permission of its own, as for one's own notifications: the service reads only the kinds the caller may.
		{Path: "/api/v1/home/needs", Method: http.MethodGet, Handler: h.needs, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth}},
		{Path: "/api/v1/home/learned", Method: http.MethodGet, Handler: h.whatWasLearned, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, common.RequirePermission(h.userService, "assets", "view")}},
	}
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

// @Summary Say what Marmot has worked out by itself
// @Description What Marmot has worked out from the connected sources and what it is doing at this moment, as far as the caller may view it, with both ends of anything that joins two things. now holds only what runs: a pipeline that reads or writes and a source being counted are told to whoever may view pipelines, a table being counted to whoever may view it. newest is up to eight things, the last first. to_confirm is up to five guesses, joins and rows that may be there twice by turns, told only to a person who is signed in themselves; PUT /assets/table-facts/{id}/{line}/right says that one is right. would_help is a source that nobody has connected and that at least 25 things in the catalog point at, told only to a person who is signed in themselves, may connect a source and may view every asset; DELETE /ingestion/suggestions/{id} stops it for everyone. The numbers are exact and up to a few seconds old, or older on a catalog that takes long to count. now is at most two seconds old.
// @Tags assets
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} learned.Learned
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getHomeLearned
// @Router /api/v1/home/learned [get]
func (h *Handler) whatWasLearned(w http.ResponseWriter, r *http.Request) {
	by, _ := common.PrincipalFromContext(r.Context())
	w.Header().Set("Cache-Control", "no-store")
	known, err := h.learned.Of(r.Context(), by, h.isPerson(r))
	if err != nil {
		if r.Context().Err() == nil {
			log.Error().Err(err).Msg("Failed to read what was learned")
		}
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	common.RespondJSON(w, http.StatusOK, known)
}

// isPerson reports whether somebody who is signed in themselves asks, and no key, app or Ask Marmot, whose answers a model reads.
func (h *Handler) isPerson(r *http.Request) bool {
	cred, ok := common.CredentialFromContext(r.Context())
	return ok && cred.Type == auth.CredentialSession && !origin.IsAssistant(r.Context()) && h.authService != nil && !apiauth.IssuedToApp(r, h.authService)
}
