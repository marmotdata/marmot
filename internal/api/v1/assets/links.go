package assets

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assetlinks"
)

// WithLinks adds the links Marmot made between assets of different sources; without it their endpoints are not registered.
func (h *Handler) WithLinks(links *assetlinks.Service) *Handler {
	h.links = links
	return h
}

// SayPlaceRequest says where the source of an asset runs.
type SayPlaceRequest struct {
	// Scope is one of the places the links of the asset came with, or empty to take back what was said.
	Scope string `json:"scope"`
} // @name SayPlaceRequest

// @Summary Get links of an asset
// @Description Get the assets of other sources this one is linked to: one of the two names the other by an exact address or identifier that only the other answers to. A link shows only to somebody who may view both assets. For people who manage pipelines, the answer also has the identifiers that more than one asset answers to, and where the source of the asset may run.
// @Tags assets
// @Produce json
// @Param id path string true "Asset ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} assetlinks.Links
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAssetsLinksID
// @Router /api/v1/assets/links/{id} [get]
func (h *Handler) getLinks(w http.ResponseWriter, r *http.Request) {
	principal, _ := common.PrincipalFromContext(r.Context())
	links, err := h.links.Of(r.Context(), principal, r.PathValue("id"))
	if errors.Is(err, assetlinks.ErrNotFound) {
		common.RespondError(w, http.StatusNotFound, "Asset not found")
		return
	}
	if err != nil {
		log.Error().Err(err).Msg("Failed to read the links of an asset")
		common.RespondError(w, http.StatusInternalServerError, "Failed to read links")
		return
	}
	common.RespondJSON(w, http.StatusOK, links)
}

// @Summary Say where a source runs
// @Description Say which place the source of an asset runs in, such as the cluster its Grafana is in, when nothing shows it. Names and addresses that only mean something in that place are then linked. It holds for everything the same pipeline finds, until it is taken back with an empty scope.
// @Tags assets
// @Accept json
// @Produce json
// @Param id path string true "Asset ID"
// @Param place body SayPlaceRequest true "Where the source runs"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} assetlinks.Links
// @Failure 400 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID putAssetsLinksIDPlace
// @Router /api/v1/assets/links/{id}/place [put]
func (h *Handler) putPlace(w http.ResponseWriter, r *http.Request) {
	var req SayPlaceRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	principal, _ := common.PrincipalFromContext(r.Context())
	err := h.links.SayPlace(r.Context(), principal, r.PathValue("id"), req.Scope)
	switch {
	case errors.Is(err, assetlinks.ErrNotAllowed):
		common.RespondError(w, http.StatusForbidden, "You can't say where a source runs")
	case errors.Is(err, assetlinks.ErrNotFound):
		common.RespondError(w, http.StatusNotFound, "Asset not found")
	case errors.Is(err, assetlinks.ErrNoSuchPlace):
		common.RespondError(w, http.StatusBadRequest, "Nothing this asset points at is in that place")
	case err != nil:
		log.Error().Err(err).Msg("Failed to store where a source runs")
		common.RespondError(w, http.StatusInternalServerError, "Failed to save where the source runs")
	default:
		h.getLinks(w, r)
	}
}
