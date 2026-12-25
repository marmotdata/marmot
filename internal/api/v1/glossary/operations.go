package glossary

import (
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/glossary"
	"github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
	"github.com/rs/zerolog/log"
)

type OwnerRequest struct {
	ID   string `json:"id" validate:"required"`
	Type string `json:"type" validate:"required,oneof=user team"`
} // @name OwnerRequest

type CreateTermRequest struct {
	Name         string                 `json:"name" validate:"required"`
	Definition   string                 `json:"definition" validate:"required"`
	Description  *string                `json:"description,omitempty"`
	ParentTermID *string                `json:"parent_term_id,omitempty"`
	Owners       []OwnerRequest         `json:"owners,omitempty"`
	Metadata     map[string]interface{} `json:"metadata,omitempty"`
	Tags         []string               `json:"tags,omitempty"`
	// RelatedTermIDs links the new term to existing terms, in both directions.
	RelatedTermIDs []string `json:"related_term_ids,omitempty"`
} // @name CreateTermRequest

type UpdateTermRequest struct {
	Name         *string                `json:"name,omitempty" extensions:"x-isnullable"`
	Definition   *string                `json:"definition,omitempty" extensions:"x-isnullable"`
	Description  *string                `json:"description,omitempty" extensions:"x-isnullable"`
	ParentTermID *string                `json:"parent_term_id,omitempty" extensions:"x-isnullable"`
	Owners       []OwnerRequest         `json:"owners,omitempty"`
	Metadata     map[string]interface{} `json:"metadata,omitempty"`
	Tags         []string               `json:"tags,omitempty"`
	// RelatedTermIDs replaces the term's related terms when present; an empty list clears them.
	RelatedTermIDs []string `json:"related_term_ids,omitempty"`
} // @name UpdateTermRequest

type AddRelatedTermRequest struct {
	TermID string `json:"term_id" validate:"required"`
} // @name AddRelatedTermRequest

// CreateTerm creates a new glossary term
// @Summary Create glossary term
// @Description Create a new glossary term with name, definition, and optional metadata
// @Tags glossary
// @Accept json
// @Produce json
// @Param term body CreateTermRequest true "Glossary term to create"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 201 {object} glossary.GlossaryTerm
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID postGlossary
// @Router /api/v1/glossary/ [post]
func (h *Handler) createTerm(w http.ResponseWriter, r *http.Request) {
	var req CreateTermRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	principal, ok := common.PrincipalFromContext(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}

	owners := make([]glossary.OwnerInput, len(req.Owners))
	for i, owner := range req.Owners {
		owners[i] = glossary.OwnerInput{
			ID:   owner.ID,
			Type: owner.Type,
		}
	}

	if len(owners) == 0 {
		if usr := principal.AsUser(); usr != nil {
			owners = []glossary.OwnerInput{{ID: usr.ID, Type: "user"}}
		}
	}

	input := glossary.CreateTermInput{
		Name:           req.Name,
		Definition:     req.Definition,
		Description:    req.Description,
		ParentTermID:   req.ParentTermID,
		Owners:         owners,
		Metadata:       req.Metadata,
		Tags:           req.Tags,
		RelatedTermIDs: req.RelatedTermIDs,
	}
	// created_by refers to users, so a machine identity or a synthetic user leaves it empty.
	input.CreatedBy = common.CreatedBy(r.Context())

	term, err := h.glossaryService.Create(r.Context(), input)
	if err != nil {
		if limitErr, ok := limits.AsLimitExceeded(err); ok {
			common.RespondLimitExceeded(w, limitErr)
			return
		}
		switch {
		case errors.Is(err, glossary.ErrInvalidInput):
			log.Error().Err(err).Interface("request", req).Msg("Invalid input")
			common.RespondError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, glossary.ErrTermExists):
			log.Error().Err(err).Str("name", req.Name).Msg("Term already exists")
			common.RespondError(w, http.StatusConflict, "Term already exists")
		default:
			log.Error().Err(err).Interface("input", input).Msg("Failed to create glossary term")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	hideCreators(r.Context(), term)
	common.RespondJSON(w, http.StatusCreated, term)
}

// GetTerm retrieves a glossary term by ID
// @Summary Get glossary term
// @Description Retrieve a glossary term by its ID
// @Tags glossary
// @Produce json
// @Param id path string true "Glossary Term ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} glossary.GlossaryTerm
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getGlossaryID
// @Router /api/v1/glossary/{id} [get]
func (h *Handler) getTerm(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/glossary/")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Term ID required")
		return
	}

	term, err := h.glossaryService.Get(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, glossary.ErrTermNotFound):
			common.RespondError(w, http.StatusNotFound, "Glossary term not found")
		default:
			log.Error().Err(err).Str("id", id).Msg("Failed to get glossary term")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	h.lookups.Record(r.Context(), lookups.CategoryGlossaryTerm)

	hideCreators(r.Context(), term)
	common.RespondJSON(w, http.StatusOK, term)
}

// UpdateTerm updates an existing glossary term
// @Summary Update glossary term
// @Description Update an existing glossary term by its ID
// @Tags glossary
// @Accept json
// @Produce json
// @Param id path string true "Glossary Term ID"
// @Param term body UpdateTermRequest true "Glossary term update data"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} glossary.GlossaryTerm
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID putGlossaryID
// @Router /api/v1/glossary/{id} [put]
func (h *Handler) updateTerm(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/glossary/")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Term ID required")
		return
	}

	var req UpdateTermRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	var owners []glossary.OwnerInput
	if req.Owners != nil {
		owners = make([]glossary.OwnerInput, len(req.Owners))
		for i, owner := range req.Owners {
			owners[i] = glossary.OwnerInput{
				ID:   owner.ID,
				Type: owner.Type,
			}
		}
	}

	input := glossary.UpdateTermInput{
		Name:           req.Name,
		Definition:     req.Definition,
		Description:    req.Description,
		ParentTermID:   req.ParentTermID,
		Owners:         owners,
		Metadata:       req.Metadata,
		Tags:           req.Tags,
		RelatedTermIDs: req.RelatedTermIDs,
	}

	term, err := h.glossaryService.Update(r.Context(), id, input)
	if err != nil {
		switch {
		case errors.Is(err, glossary.ErrInvalidInput):
			log.Error().Err(err).Interface("request", req).Msg("Invalid input")
			common.RespondError(w, http.StatusBadRequest, err.Error())
		case errors.Is(err, glossary.ErrTermNotFound):
			common.RespondError(w, http.StatusNotFound, "Glossary term not found")
		case errors.Is(err, glossary.ErrCircularRef):
			log.Error().Err(err).Str("id", id).Msg("Circular reference detected")
			common.RespondError(w, http.StatusBadRequest, "Circular reference detected in term hierarchy")
		default:
			log.Error().Err(err).Str("id", id).Msg("Failed to update glossary term")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	hideCreators(r.Context(), term)
	common.RespondJSON(w, http.StatusOK, term)
}

// DeleteTerm deletes a glossary term
// @Summary Delete glossary term
// @Description Delete a glossary term by its ID
// @Tags glossary
// @Produce json
// @Param id path string true "Glossary Term ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} map[string]string
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID deleteGlossaryID
// @Router /api/v1/glossary/{id} [delete]
func (h *Handler) deleteTerm(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/glossary/")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Term ID required")
		return
	}

	err := h.glossaryService.Delete(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, glossary.ErrTermNotFound):
			common.RespondError(w, http.StatusNotFound, "Glossary term not found")
		default:
			log.Error().Err(err).Str("id", id).Msg("Failed to delete glossary term")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	common.RespondJSON(w, http.StatusOK, map[string]string{"message": "Term deleted successfully"})
}

// ListTerms lists all glossary terms
// @Summary List glossary terms
// @Description Retrieve a paginated list of all glossary terms
// @Tags glossary
// @Produce json
// @Param limit query int false "Maximum number of terms to return" default(20)
// @Param offset query int false "Number of terms to skip" default(0)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} glossary.ListResult
// @Failure 500 {object} common.ErrorResponse
// @ID getGlossaryList
// @Router /api/v1/glossary/list [get]
func (h *Handler) listTerms(w http.ResponseWriter, r *http.Request) {
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))

	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}

	result, err := h.glossaryService.List(r.Context(), offset, limit)
	if err != nil {
		log.Error().Err(err).Msg("Failed to list glossary terms")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}

	hideCreators(r.Context(), result.Terms...)
	common.RespondJSON(w, http.StatusOK, result)
}

// SearchTerms searches glossary terms
// @Summary Search glossary terms
// @Description Search for glossary terms by query string and filters
// @Tags glossary
// @Produce json
// @Param q query string false "Search query"
// @Param parent_term_id query string false "Filter by parent term ID"
// @Param limit query int false "Maximum number of terms to return" default(20)
// @Param offset query int false "Number of terms to skip" default(0)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} glossary.ListResult
// @Failure 400 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getGlossarySearch
// @Router /api/v1/glossary/search [get]
func (h *Handler) searchTerms(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	parentTermID := r.URL.Query().Get("parent_term_id")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))

	filter := glossary.SearchFilter{
		Query:  query,
		Limit:  limit,
		Offset: offset,
	}

	if parentTermID != "" {
		filter.ParentTermID = &parentTermID
	}

	result, err := h.glossaryService.Search(r.Context(), filter)
	if err != nil {
		switch {
		case errors.Is(err, glossary.ErrInvalidInput):
			common.RespondError(w, http.StatusBadRequest, err.Error())
		default:
			log.Error().Err(err).Interface("filter", filter).Msg("Failed to search glossary terms")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	hideCreators(r.Context(), result.Terms...)
	common.RespondJSON(w, http.StatusOK, result)
}

// GetChildren retrieves child terms of a glossary term
// @Summary Get child terms
// @Description Retrieve all child terms of a glossary term
// @Tags glossary
// @Produce json
// @Param id path string true "Parent Term ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getGlossaryChildrenID
// @Router /api/v1/glossary/children/{id} [get]
func (h *Handler) getChildren(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/glossary/children/")
	id = strings.TrimSuffix(id, "/")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Term ID required")
		return
	}

	children, err := h.glossaryService.GetChildren(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, glossary.ErrTermNotFound):
			common.RespondError(w, http.StatusNotFound, "Glossary term not found")
		default:
			log.Error().Err(err).Str("id", id).Msg("Failed to get children")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	hideCreators(r.Context(), children...)
	common.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"children": children,
		"total":    len(children),
	})
}

// GetAncestors retrieves ancestor terms of a glossary term
// @Summary Get ancestor terms
// @Description Retrieve all ancestor terms of a glossary term (parent chain)
// @Tags glossary
// @Produce json
// @Param id path string true "Term ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} map[string]interface{}
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getGlossaryAncestorsID
// @Router /api/v1/glossary/ancestors/{id} [get]
func (h *Handler) getAncestors(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimPrefix(r.URL.Path, "/api/v1/glossary/ancestors/")
	id = strings.TrimSuffix(id, "/")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Term ID required")
		return
	}

	ancestors, err := h.glossaryService.GetAncestors(r.Context(), id)
	if err != nil {
		switch {
		case errors.Is(err, glossary.ErrTermNotFound):
			common.RespondError(w, http.StatusNotFound, "Glossary term not found")
		default:
			log.Error().Err(err).Str("id", id).Msg("Failed to get ancestors")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return
	}

	hideCreators(r.Context(), ancestors...)
	common.RespondJSON(w, http.StatusOK, map[string]interface{}{
		"ancestors": ancestors,
		"total":     len(ancestors),
	})
}
