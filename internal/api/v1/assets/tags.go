package assets

import (
	"encoding/json"
	"errors"
	"net/http"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/rs/zerolog/log"
)

type TagRequest struct {
	Tag string `json:"tag" validate:"required"`
} // @name TagRequest

// @Summary Add tag to asset
// @Description Add a new tag to an existing asset
// @Tags assets
// @Accept json
// @Produce json
// @Param id path string true "Asset ID"
// @Param tag body TagRequest true "Tag to add"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} asset.Asset
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @ID postAssetsTagsID
// @Router /api/v1/assets/tags/{id} [post]
func (h *Handler) addTag(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Asset ID is required")
		return
	}

	var input TagRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if input.Tag == "" {
		common.RespondError(w, http.StatusBadRequest, "Tag is required")
		return
	}

	updated, err := h.assetService.AddTag(r.Context(), id, input.Tag)
	if err != nil {
		switch {
		case errors.Is(err, asset.ErrAssetNotFound):
			common.RespondError(w, http.StatusNotFound, "Asset not found")
		case errors.Is(err, asset.ErrInvalidInput):
			common.RespondError(w, http.StatusBadRequest, err.Error())
		default:
			log.Error().Err(err).Str("id", id).Str("tag", input.Tag).Msg("Failed to add tag")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	common.RespondJSON(w, http.StatusOK, common.ForReader(r.Context(), h.measured, updated)[0])
}

// @Summary Remove tag from asset
// @Description Remove a tag from an existing asset. The tag sensitive that Marmot put on for what was written on an earlier asset can come back; to keep it off, a person takes it off on the asset's page.
// @Tags assets
// @Accept json
// @Produce json
// @Param id path string true "Asset ID"
// @Param tag body TagRequest true "Tag to remove"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} asset.Asset
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @ID deleteAssetsTagsID
// @Router /api/v1/assets/tags/{id} [delete]
func (h *Handler) removeTag(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Asset ID is required")
		return
	}

	var input TagRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if input.Tag == "" {
		common.RespondError(w, http.StatusBadRequest, "Tag is required")
		return
	}

	take := h.assetService.RemoveTag
	if h.inPerson(r) {
		take = h.assetService.TakeTagOff
	}
	updated, err := take(r.Context(), id, input.Tag)
	if err != nil {
		switch {
		case errors.Is(err, asset.ErrAssetNotFound):
			common.RespondError(w, http.StatusNotFound, "Asset not found")
		default:
			log.Error().Err(err).Str("id", id).Str("tag", input.Tag).Msg("Failed to remove tag")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	common.RespondJSON(w, http.StatusOK, common.ForReader(r.Context(), h.measured, updated)[0])
}

// inPerson reports whether a person makes the request with their own sign-in, and not an API key, an app or Ask Marmot with it.
func (h *Handler) inPerson(r *http.Request) bool {
	who, _ := common.PrincipalFromContext(r.Context())
	cred, _ := common.CredentialFromContext(r.Context())
	return !common.IsVisitor(who) && who.Type() == auth.PrincipalTypeUser && cred.Type == auth.CredentialSession && !origin.IsAssistant(r.Context()) && !apiauth.IssuedToApp(r, h.authService)
}

// @Summary Get tag suggestions
// @Description Get suggestions for asset tags
// @Tags assets
// @Produce json
// @Param prefix query string false "Tag prefix to filter by"
// @Param limit query int false "Maximum number of suggestions" default(10)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {array} string
// @Failure 500 {object} common.ErrorResponse
// @ID getAssetsSuggestionsTags
// @Router /api/v1/assets/suggestions/tags [get]
func (h *Handler) getTagSuggestions(w http.ResponseWriter, r *http.Request) {
	prefix := r.URL.Query().Get("prefix")
	limit := common.ParseLimit(r.URL.Query().Get("limit"), 10, 100)

	suggestions, err := h.assetService.GetTagSuggestions(r.Context(), prefix, limit)
	if err != nil {
		log.Error().Err(err).Msg("Failed to get tag suggestions")
		common.RespondError(w, http.StatusInternalServerError, "Failed to get suggestions")
		return
	}

	common.RespondJSON(w, http.StatusOK, suggestions)
}
