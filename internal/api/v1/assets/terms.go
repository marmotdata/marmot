package assets

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/rs/zerolog/log"
)

type AddTermsRequest struct {
	TermIDs []string `json:"term_ids" validate:"required,min=1"`
} // @name AddTermsRequest

type RemoveTermRequest struct {
	TermID string `json:"term_id" validate:"required"`
} // @name RemoveTermRequest

// @Summary Add glossary terms to asset
// @Description Associate one or more glossary terms with an asset
// @Tags assets
// @Accept json
// @Produce json
// @Param id path string true "Asset ID"
// @Param terms body AddTermsRequest true "Term IDs to add"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {array} asset.AssetTerm
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @ID postAssetsTermsID
// @Router /api/v1/assets/terms/{id} [post]
func (h *Handler) addTerms(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Asset ID is required")
		return
	}

	var input AddTermsRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if len(input.TermIDs) == 0 {
		common.RespondError(w, http.StatusBadRequest, "At least one term ID is required")
		return
	}

	// Get user from context
	principal, ok := common.PrincipalFromContext(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}
	// created_by is a foreign key into users, so only a person belongs there and
	// passing a service account id fails the insert. Machine identities are named
	// in source instead, and created_by is left NULL.
	source := "user"
	author := ""
	if usr := principal.AsUser(); usr != nil {
		author = usr.ID
	} else {
		source = string(principal.Type())
	}

	if err := h.assetService.AddTerms(r.Context(), id, input.TermIDs, source, author); err != nil {
		switch {
		case errors.Is(err, asset.ErrAssetNotFound):
			common.RespondError(w, http.StatusNotFound, "Asset not found")
		case errors.Is(err, asset.ErrTermNotFound):
			common.RespondError(w, http.StatusNotFound, "Glossary term not found")
		default:
			log.Error().Err(err).Str("id", id).Msg("Failed to add terms to asset")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	// Return updated list of terms
	terms, err := h.assetService.GetTerms(r.Context(), id)
	if err != nil {
		log.Error().Err(err).Str("id", id).Msg("Failed to get asset terms")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	respondTerms(w, r, terms)
}

// @Summary Remove glossary term from asset
// @Description Remove a glossary term association from an asset
// @Tags assets
// @Accept json
// @Produce json
// @Param id path string true "Asset ID"
// @Param term body RemoveTermRequest true "Term ID to remove"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {array} asset.AssetTerm
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @ID deleteAssetsTermsID
// @Router /api/v1/assets/terms/{id} [delete]
func (h *Handler) removeTerm(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Asset ID is required")
		return
	}

	var input RemoveTermRequest
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if input.TermID == "" {
		common.RespondError(w, http.StatusBadRequest, "Term ID is required")
		return
	}

	if err := h.assetService.RemoveTerm(r.Context(), id, input.TermID); err != nil {
		switch {
		case errors.Is(err, asset.ErrAssetNotFound):
			common.RespondError(w, http.StatusNotFound, "Asset or term association not found")
		default:
			log.Error().Err(err).Str("id", id).Str("term_id", input.TermID).Msg("Failed to remove term from asset")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	// Return updated list of terms
	terms, err := h.assetService.GetTerms(r.Context(), id)
	if err != nil {
		log.Error().Err(err).Str("id", id).Msg("Failed to get asset terms")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	respondTerms(w, r, terms)
}

// @Summary Get asset's glossary terms
// @Description Retrieve all glossary terms associated with an asset
// @Tags assets
// @Produce json
// @Param id path string true "Asset ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {array} asset.AssetTerm
// @Failure 404 {object} common.ErrorResponse
// @ID getAssetsTermsID
// @Router /api/v1/assets/terms/{id} [get]
func (h *Handler) getAssetTerms(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Asset ID is required")
		return
	}

	terms, err := h.assetService.GetTerms(r.Context(), id)
	if err != nil {
		log.Error().Err(err).Str("id", id).Msg("Failed to get asset terms")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	respondTerms(w, r, terms)
}

// AssetsByTermResponse is a page of a term's linked assets, with how each was linked and how many came each way.
type AssetsByTermResponse struct {
	Assets []*asset.Asset        `json:"assets"`
	Total  int                   `json:"total"`
	Links  []asset.TermLink      `json:"links"`
	Groups []asset.TermLinkGroup `json:"groups"`
} // @name AssetsByTermResponse

// @Summary Get assets by glossary term
// @Description Retrieve the assets linked to a glossary term. Assets whose schema fields carry the term count as linked. links says how each asset on the page was linked (manually, by which asset rule or through which fields, with one entry per way) and groups counts all of the term's assets by how they were linked. Pass link=manual, link=field or link=rule:<rule id> to page through one group.
// @Tags assets
// @Produce json
// @Param term_id path string true "Glossary Term ID"
// @Param link query string false "Only assets linked this way: manual, field, or rule:<asset rule id>"
// @Param limit query int false "Maximum number of assets" default(20)
// @Param offset query int false "Pagination offset" default(0)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} AssetsByTermResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAssetsByGlossaryTermTermID
// @Router /api/v1/assets/by-glossary-term/{term_id} [get]
func (h *Handler) getAssetsByTerm(w http.ResponseWriter, r *http.Request) {
	termID := r.PathValue("term_id")
	if termID == "" {
		common.RespondError(w, http.StatusBadRequest, "Missing term_id")
		return
	}

	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))

	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}

	link := r.URL.Query().Get("link")
	if !asset.ValidTermLinkFilter(link) {
		common.RespondError(w, http.StatusBadRequest, "link must be manual, field or rule:<asset rule id>")
		return
	}

	assets, total, err := h.assetService.GetAssetsByTermLink(r.Context(), termID, link, limit, offset)
	if err != nil {
		log.Error().Err(err).Str("term_id", termID).Msg("Failed to get assets by term")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	common.HideCreators(r.Context(), assets...)
	ids := make([]string, len(assets))
	for i, a := range assets {
		ids[i] = a.ID
	}
	links, err := h.assetService.GetTermLinks(r.Context(), termID, ids)
	if err != nil {
		log.Error().Err(err).Str("term_id", termID).Msg("Failed to get term links")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	groups, err := h.assetService.GetTermLinkGroups(r.Context(), termID)
	if err != nil {
		log.Error().Err(err).Str("term_id", termID).Msg("Failed to group term links")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	common.RespondJSON(w, http.StatusOK, AssetsByTermResponse{
		Assets: h.measured.ForAssistant(r.Context(), assets...),
		Total:  total,
		Links:  links,
		Groups: groups,
	})
}

// respondTerms answers with an asset's glossary terms. A visitor does not see who linked them.
func respondTerms(w http.ResponseWriter, r *http.Request, terms []asset.AssetTerm) {
	if p, _ := common.PrincipalFromContext(r.Context()); common.IsVisitor(p) {
		for i := range terms {
			terms[i].CreatedBy, terms[i].CreatedByUsername = nil, nil
		}
	}
	common.RespondJSON(w, http.StatusOK, terms)
}
