package assets

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/team"
)

// AssetOwnersResponse lists the users and teams that own an asset.
type AssetOwnersResponse struct {
	Owners []*team.Owner `json:"owners"`
} // @name AssetOwnersResponse

// AddAssetOwnerRequest names a user or team to add as an owner of an asset.
type AddAssetOwnerRequest struct {
	OwnerType string `json:"owner_type" enums:"user,team"`
	OwnerID   string `json:"owner_id"`
} // @name AddAssetOwnerRequest

// AssetOwnerMessageResponse confirms an owner change.
type AssetOwnerMessageResponse struct {
	Message string `json:"message"`
} // @name AssetOwnerMessageResponse

// @Summary List an asset's owners
// @Description The users and teams that own the asset.
// @Tags assets
// @Produce json
// @Param asset_id query string true "Asset ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} AssetOwnersResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAssetsOwners
// @Router /api/v1/assets/owners/ [get]
func (h *Handler) listAssetOwners(w http.ResponseWriter, r *http.Request) {
	assetID := r.URL.Query().Get("asset_id")
	if assetID == "" {
		common.RespondError(w, http.StatusBadRequest, "asset_id query parameter is required")
		return
	}

	owners, err := h.teamService.ListAssetOwners(r.Context(), assetID)
	if err != nil {
		common.RespondError(w, http.StatusInternalServerError, "Failed to list asset owners")
		return
	}

	common.RespondJSON(w, http.StatusOK, AssetOwnersResponse{Owners: owners})
}

// @Summary Add an owner to an asset
// @Description Adds a user or team as an owner of the asset. Adding an owner the asset already has changes nothing.
// @Tags assets
// @Accept json
// @Produce json
// @Param asset_id query string true "Asset ID"
// @Param owner body AddAssetOwnerRequest true "Owner to add"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 201 {object} AssetOwnerMessageResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID postAssetsOwners
// @Router /api/v1/assets/owners/ [post]
func (h *Handler) addAssetOwner(w http.ResponseWriter, r *http.Request) {
	assetID := r.URL.Query().Get("asset_id")
	if assetID == "" {
		common.RespondError(w, http.StatusBadRequest, "asset_id query parameter is required")
		return
	}

	var req AddAssetOwnerRequest

	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if req.OwnerType == "" || req.OwnerID == "" {
		common.RespondError(w, http.StatusBadRequest, "Owner type and ID are required")
		return
	}

	if req.OwnerType != team.OwnerTypeUser && req.OwnerType != team.OwnerTypeTeam {
		common.RespondError(w, http.StatusBadRequest, "Invalid owner type")
		return
	}

	a, ok := h.assetNamed(w, r, assetID)
	if !ok {
		return
	}
	err := h.teamService.AddAssetOwner(r.Context(), a.ID, req.OwnerType, req.OwnerID)
	if err != nil {
		if errors.Is(err, team.ErrTeamNotFound) || errors.Is(err, team.ErrOwnerNotFound) {
			common.RespondError(w, http.StatusNotFound, "That user or team does not exist")
			return
		}
		common.RespondError(w, http.StatusInternalServerError, "Failed to add asset owner")
		return
	}

	common.RespondJSON(w, http.StatusCreated, AssetOwnerMessageResponse{Message: "Owner added"})
}

// @Summary Remove an owner from an asset
// @Description Removes a user or team from the asset's owners.
// @Tags assets
// @Produce json
// @Param asset_id query string true "Asset ID"
// @Param owner_type query string true "Owner type" Enums(user, team)
// @Param owner_id query string true "User or team ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} AssetOwnerMessageResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID deleteAssetsOwners
// @Router /api/v1/assets/owners/ [delete]
func (h *Handler) removeAssetOwner(w http.ResponseWriter, r *http.Request) {
	assetID := r.URL.Query().Get("asset_id")
	if assetID == "" {
		common.RespondError(w, http.StatusBadRequest, "asset_id query parameter is required")
		return
	}

	ownerType := r.URL.Query().Get("owner_type")
	ownerID := r.URL.Query().Get("owner_id")

	if ownerType == "" || ownerID == "" {
		common.RespondError(w, http.StatusBadRequest, "Owner type and ID are required")
		return
	}

	a, ok := h.assetNamed(w, r, assetID)
	if !ok {
		return
	}
	err := h.teamService.RemoveAssetOwner(r.Context(), a.ID, ownerType, ownerID)
	if errors.Is(err, team.ErrOwnerNotFound) {
		common.RespondError(w, http.StatusNotFound, "The asset does not have that owner")
		return
	}
	if err != nil {
		common.RespondError(w, http.StatusInternalServerError, "Failed to remove asset owner")
		return
	}

	common.RespondJSON(w, http.StatusOK, AssetOwnerMessageResponse{Message: "Owner removed"})
}
