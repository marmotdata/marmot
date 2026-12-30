// Package suggestions serves the sources Marmot has seen that nobody has connected.
package suggestions

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/rs/zerolog/log"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sight"
	"github.com/marmotdata/marmot/internal/core/suggest"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

// Suggester works out what to offer.
type Suggester interface {
	List(ctx context.Context) ([]suggest.Suggestion, error)
	Ignore(ctx context.Context, id, by string, told bool) error
	Restore(ctx context.Context, id string, told bool) error
}

type Handler struct {
	suggester   Suggester
	userService user.Service
	authService auth.Service
	config      *config.Config
	sight       sight.Sight
}

func NewHandler(suggester Suggester, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	return &Handler{suggester: suggester, userService: userService, authService: authService, config: cfg}
}

// WithSight lets whoever is told on Home of a source that would help settle it here.
func (h *Handler) WithSight(s sight.Sight) *Handler {
	h.sight = s
	return h
}

// told reports whether Home tells the caller of a source that would help. The routes ask for the permissions.
func (h *Handler) told(r *http.Request) (bool, error) {
	by, _ := common.PrincipalFromContext(r.Context())
	if h.sight == nil || sight.IsVisitor(by) || !apiauth.IsPerson(r, h.authService) {
		return false, nil
	}
	return h.sight.SeesEverything(r.Context(), by)
}

func (h *Handler) Routes() []common.Route {
	// A suggestion names a container and where it is, so it takes the right to see assets besides the one to connect a source.
	middleware := []func(http.HandlerFunc) http.HandlerFunc{
		common.WithAuth(h.userService, h.authService, h.config),
		common.RequirePermission(h.userService, "ingestion", "manage"),
		common.RequirePermission(h.userService, "assets", "view"),
	}
	return []common.Route{
		{Path: "/api/v1/ingestion/suggestions", Method: http.MethodGet, Handler: h.list, Middleware: middleware},
		{Path: "/api/v1/ingestion/suggestions/{id}", Method: http.MethodDelete, Handler: h.ignore, Middleware: middleware},
		{Path: "/api/v1/ingestion/suggestions/{id}/restore", Method: http.MethodPost, Handler: h.restore, Middleware: middleware},
	}
}

// ListResponse holds the best suggestions and how many there are in all.
type ListResponse struct {
	Suggestions []suggest.Suggestion `json:"suggestions"`
	Total       int                  `json:"total"`
} // @name SourceSuggestionsResponse

const maxLimit = 100

// @Summary List suggested sources
// @Description Returns sources that connected ones have shown and that no pipeline reads, such as a database in a container of a connected Docker host, best first. An address is worked out from what the container publishes and has not been tried. Each comes with the plugin's settings that take the address, never with a user or a secret.
// @Tags ingestion
// @Produce json
// @Param limit query int false "Number of suggestions, at most 100" default(100)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} ListResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID listSourceSuggestions
// @Router /api/v1/ingestion/suggestions [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
	if err != nil || limit <= 0 || limit > maxLimit {
		limit = maxLimit
	}
	suggestions, err := h.suggester.List(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to list suggested sources")
		common.RespondError(w, http.StatusInternalServerError, "Failed to list suggested sources")
		return
	}
	common.RespondJSON(w, http.StatusOK, ListResponse{Suggestions: suggestions[:min(limit, len(suggestions))], Total: len(suggestions)})
}

// @Summary Ignore a suggested source
// @Description Stops suggesting a source, for everyone and for good. It can still be connected like any other.
// @Tags ingestion
// @Param id path string true "ID of the suggestion"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID ignoreSourceSuggestion
// @Router /api/v1/ingestion/suggestions/{id} [delete]
func (h *Handler) ignore(w http.ResponseWriter, r *http.Request) {
	by := ""
	if id := common.CreatedBy(r.Context()); id != nil {
		by = *id
	}
	told, err := h.told(r)
	if err == nil {
		err = h.suggester.Ignore(r.Context(), r.PathValue("id"), by, told)
	}
	switch {
	case errors.Is(err, suggest.ErrNotFound):
		common.RespondError(w, http.StatusNotFound, "Suggestion not found")
	case err != nil:
		log.Error().Err(err).Msg("Failed to ignore a suggested source")
		common.RespondError(w, http.StatusInternalServerError, "Failed to ignore the suggested source")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// @Summary Suggest an ignored source again
// @Description Undoes ignoring a source, for everyone.
// @Tags ingestion
// @Param id path string true "ID of the suggestion"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID restoreSourceSuggestion
// @Router /api/v1/ingestion/suggestions/{id}/restore [post]
func (h *Handler) restore(w http.ResponseWriter, r *http.Request) {
	told, err := h.told(r)
	if err == nil {
		err = h.suggester.Restore(r.Context(), r.PathValue("id"), told)
	}
	switch {
	case errors.Is(err, suggest.ErrNotFound):
		common.RespondError(w, http.StatusNotFound, "Suggestion not found")
	case err != nil:
		log.Error().Err(err).Msg("Failed to suggest an ignored source again")
		common.RespondError(w, http.StatusInternalServerError, "Failed to suggest the ignored source again")
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}
