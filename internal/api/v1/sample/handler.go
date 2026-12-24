// Package sample serves the sample company: whether it is there, loading it and removing it.
package sample

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/sample"
	"github.com/marmotdata/marmot/pkg/config"
)

// atMost is how long a load or a removal may take. It goes on when the browser that asked for it is closed.
const atMost = 5 * time.Minute

type Handler struct {
	sample      *sample.Sample
	userService user.Service
	authService auth.Service
	config      *config.Config
}

// NewHandler takes a nil sample where it is switched off. Every route then answers 404.
func NewHandler(s *sample.Sample, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	return &Handler{sample: s, userService: userService, authService: authService, config: cfg}
}

func (h *Handler) Routes() []common.Route {
	admins := []func(http.HandlerFunc) http.HandlerFunc{
		common.WithAuth(h.userService, h.authService, h.config),
		common.RequirePermission(h.userService, "users", "manage"),
		h.whereOn,
	}
	return []common.Route{
		{Path: "/api/v1/sample", Method: http.MethodGet, Handler: h.get, Middleware: admins},
		{Path: "/api/v1/sample", Method: http.MethodPost, Handler: h.load, Middleware: admins},
		{Path: "/api/v1/sample", Method: http.MethodDelete, Handler: h.remove, Middleware: admins},
	}
}

func (h *Handler) whereOn(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if h.sample == nil {
			common.RespondError(w, http.StatusNotFound, "This Marmot has no sample company")
			return
		}
		next(w, r)
	}
}

// @Summary Get the sample company
// @Description Says whether the sample company is loaded, the questions it can answer and what people made that leans on it. Only administrators may ask, and only where Marmot was set up with a sample.
// @Tags sample
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} sample.Status
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse "Marmot was not set up with a sample"
// @Failure 500 {object} common.ErrorResponse
// @ID getSample
// @Router /api/v1/sample [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) { h.status(w, r) }

// @Summary Load the sample company
// @Description Loads the sample company into a catalog that holds nothing else, and answers when it is there.
// @Tags sample
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} sample.Status
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse "Marmot was not set up with a sample"
// @Failure 409 {object} common.ErrorResponse "It is loaded, being loaded or removed, or the catalog holds something else"
// @Failure 500 {object} common.ErrorResponse
// @ID loadSample
// @Router /api/v1/sample [post]
func (h *Handler) load(w http.ResponseWriter, r *http.Request) {
	h.change(w, r, h.sample.Load, "load")
}

// @Summary Remove the sample company
// @Description Removes the sample company with everything that using it left behind, and keeps what people made themselves. It answers when all of it is gone, also when it was not there.
// @Tags sample
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} sample.Status
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse "Marmot was not set up with a sample"
// @Failure 409 {object} common.ErrorResponse "It is being loaded or removed"
// @Failure 500 {object} common.ErrorResponse
// @ID removeSample
// @Router /api/v1/sample [delete]
func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	h.change(w, r, h.sample.Remove, "remove")
}

func (h *Handler) change(w http.ResponseWriter, r *http.Request, do func(ctx context.Context, by string) error, what string) {
	by := ""
	if u, ok := common.GetAuthenticatedUser(r.Context()); ok {
		by = u.Username
	} else if p, ok := common.PrincipalFromContext(r.Context()); ok {
		by = p.DisplayName()
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), atMost)
	defer cancel()
	err := do(ctx, by)
	switch {
	case err == nil, errors.Is(err, sample.ErrAbsent):
		h.status(w, r)
	case errors.Is(err, sample.ErrLoaded):
		common.RespondError(w, http.StatusConflict, "The sample is already loaded")
	case errors.Is(err, sample.ErrBusy):
		common.RespondError(w, http.StatusConflict, "The sample is being loaded or removed. Try again in a minute")
	case errors.Is(err, sample.ErrNotEmpty):
		common.RespondError(w, http.StatusConflict, "The sample is only loaded into an empty catalog, and this one already holds something")
	default:
		log.Error().Err(err).Msgf("Could not %s the sample company", what)
		common.RespondError(w, http.StatusInternalServerError, "Could not "+what+" the sample. Marmot's log says why")
	}
}

func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	st, err := h.sample.Status(r.Context())
	if err != nil {
		log.Error().Err(err).Msg("Failed to read the sample's state")
		common.RespondError(w, http.StatusInternalServerError, "Failed to read the sample's state")
		return
	}
	common.RespondJSON(w, http.StatusOK, st)
}
