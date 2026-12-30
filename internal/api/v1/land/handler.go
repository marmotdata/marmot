// Package land serves the places of the catalog.
package land

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/land"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

const path = "/api/v1/land"

// defaultThings is how many things of a place are listed when nothing is asked for.
const defaultThings = 50

type Handler struct {
	store       *land.Store
	userService user.Service
	authService auth.Service
	config      *config.Config
}

func NewHandler(store *land.Store, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	return &Handler{store: store, userService: userService, authService: authService, config: cfg}
}

func (h *Handler) Routes() []common.Route {
	middleware := []func(http.HandlerFunc) http.HandlerFunc{
		common.WithAuth(h.userService, h.authService, h.config),
		common.RequirePermission(h.userService, "assets", "view"),
	}
	return []common.Route{
		{Path: path, Method: http.MethodGet, Handler: h.overview, Middleware: middleware},
		{Path: path + "/where", Method: http.MethodGet, Handler: h.where, Middleware: middleware},
		{Path: path + "/{id}", Method: http.MethodGet, Handler: h.place, Middleware: middleware},
	}
}

// unchanged answers somebody who has the land as it is already. The tag is of the land as a whole and only for those who see everything, since what others see is worked out for each answer.
func (h *Handler) unchanged(w http.ResponseWriter, r *http.Request, principal auth.Principal) bool {
	w.Header().Set("Cache-Control", "no-store")
	revision, err := h.store.Revision(r.Context(), principal)
	if err != nil {
		log.Error().Err(err).Msg("Failed to read the revision of the land")
	}
	if err != nil || revision == "" {
		return false
	}
	tag := `"` + revision + `"`
	w.Header().Set("ETag", tag)
	if r.Header.Get("If-None-Match") != tag {
		return false
	}
	w.WriteHeader(http.StatusNotModified)
	return true
}

// @Summary List the places of the catalog
// @Description Returns the places that the assets of the catalog lie in, largest first: data products, containers such as schemas and namespaces, and words that names begin with. Assets that sources list are counted, and the caller is told only of those they may view. Up to 18 places are listed, each with up to 18 of its own, and the rest are counted.
// @Tags land
// @Produce json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param If-None-Match header string false "The ETag of an earlier answer"
// @Success 200 {object} land.Overview
// @Success 304 "The land is as it was"
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getLand
// @Router /api/v1/land [get]
func (h *Handler) overview(w http.ResponseWriter, r *http.Request) {
	principal, _ := common.PrincipalFromContext(r.Context())
	if h.unchanged(w, r, principal) {
		return
	}
	o, err := h.store.Overview(r.Context(), principal)
	if err != nil {
		log.Error().Err(err).Msg("Failed to read the land")
		common.RespondError(w, http.StatusInternalServerError, "Failed to read the places of the catalog")
		return
	}
	common.RespondJSON(w, http.StatusOK, o)
}

// @Summary Find where assets lie
// @Description Returns the place that each asset lies in, and the place within that when there is one, in the order asked for. An asset that is gone, that the caller may not view or that lies in no place is left out.
// @Tags land
// @Produce json
// @Param ids query string true "Asset IDs, separated by commas, at most 100"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} land.Where
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getLandWhere
// @Router /api/v1/land/where [get]
func (h *Handler) where(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ids := strings.Split(r.URL.Query().Get("ids"), ",")
	if ids[0] == "" && len(ids) == 1 {
		common.RespondError(w, http.StatusBadRequest, "ids is required")
		return
	}
	if len(ids) > land.MostWhere {
		common.RespondError(w, http.StatusBadRequest, "At most "+strconv.Itoa(land.MostWhere)+" ids can be looked up at once")
		return
	}
	principal, _ := common.PrincipalFromContext(r.Context())
	found, err := h.store.Where(r.Context(), principal, ids)
	if err != nil {
		log.Error().Err(err).Msg("Failed to read where assets lie")
		common.RespondError(w, http.StatusInternalServerError, "Failed to read where the assets lie")
		return
	}
	common.RespondJSON(w, http.StatusOK, found)
}

// @Summary Get a place
// @Description Returns one place with the places in it and the assets that lie there, each with the rule that put it there. A place that is gone, that never was or that holds nothing the caller may view is not found.
// @Tags land
// @Produce json
// @Param id path string true "Place ID"
// @Param after query string false "List the assets after the one with this ID, the next of the page before"
// @Param limit query int false "Number of assets, at most 200" default(50)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Param If-None-Match header string false "The ETag of an earlier answer"
// @Success 200 {object} land.Inside
// @Success 304 "The land is as it was"
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getLandPlace
// @Router /api/v1/land/{id} [get]
func (h *Handler) place(w http.ResponseWriter, r *http.Request) {
	limit := defaultThings
	if asked, err := strconv.Atoi(r.URL.Query().Get("limit")); err == nil && asked > 0 {
		limit = asked
	}
	principal, _ := common.PrincipalFromContext(r.Context())
	if h.unchanged(w, r, principal) {
		return
	}
	in, err := h.store.Place(r.Context(), principal, r.PathValue("id"), r.URL.Query().Get("after"), limit)
	if errors.Is(err, land.ErrNotFound) {
		// Nobody is told by a header that there is more than one kind of not found
		w.Header().Del("ETag")
		common.RespondError(w, http.StatusNotFound, "Place not found")
		return
	}
	if err != nil {
		log.Error().Err(err).Msg("Failed to read a place")
		common.RespondError(w, http.StatusInternalServerError, "Failed to read the place")
		return
	}
	common.RespondJSON(w, http.StatusOK, in)
}
