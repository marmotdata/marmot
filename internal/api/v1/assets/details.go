package assets

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/rs/zerolog/log"
)

// FieldAnnotationsResponse lists the annotated fields of an asset.
type FieldAnnotationsResponse struct {
	Annotations []assetdetail.FieldAnnotation `json:"annotations"`
	// PersonalColumns are the columns that Marmot treats as personal data by itself, whatever is marked.
	PersonalColumns []PersonalColumn `json:"personal_columns,omitempty"`
	// What is told of a table's columns goes by the marks as well: the values of a personal one are not.
	TableFactsResponse
} // @name FieldAnnotationsResponse

func (h *Handler) detailRoutes() []common.Route {
	withAuth := common.WithAuth(h.userService, h.authService, h.config)
	view := common.RequirePermission(h.userService, "assets", "view")
	manage := common.RequirePermission(h.userService, "assets", "manage")
	return []common.Route{
		{Path: "/api/v1/assets/counts/{id}", Method: http.MethodGet, Handler: h.getTabCounts, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, view}},
		{Path: "/api/v1/assets/field-annotations/{id}", Method: http.MethodGet, Handler: h.listFieldAnnotations, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, view}},
		{Path: "/api/v1/assets/field-annotations/{id}", Method: http.MethodPut, Handler: h.setFieldAnnotation, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, manage}},
		{Path: "/api/v1/assets/field-annotations/{id}", Method: http.MethodDelete, Handler: h.deleteFieldAnnotation, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, manage}},
		{Path: "/api/v1/assets/table-facts/{id}/{line}", Method: http.MethodDelete, Handler: h.turnOffFact, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, manage, view}},
		{Path: "/api/v1/assets/table-facts/{id}/{line}", Method: http.MethodPut, Handler: h.turnOnFact, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, manage, view}},
	}
}

// assetOr404 loads the asset named in the path, answering 404 or 500 itself when it cannot.
func (h *Handler) assetOr404(w http.ResponseWriter, r *http.Request) (*asset.Asset, bool) {
	id := r.PathValue("id")
	if id == "" {
		common.RespondError(w, http.StatusBadRequest, "Asset ID required")
		return nil, false
	}
	return h.assetNamed(w, r, id)
}

// assetNamed is the asset an id or MRN names, or an answer that there is none.
func (h *Handler) assetNamed(w http.ResponseWriter, r *http.Request, id string) (*asset.Asset, bool) {
	a, err := h.assetService.Get(r.Context(), id)
	if err != nil {
		if errors.Is(err, asset.ErrAssetNotFound) {
			common.RespondError(w, http.StatusNotFound, "Asset not found")
		} else {
			log.Error().Err(err).Str("id", id).Msg("Failed to get asset")
			common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		}
		return nil, false
	}
	return a, true
}

// @Summary Get asset tab counts
// @Description Counts shown beside the asset page's tabs: lineage neighbours one edge away, pipeline runs, agent runs and queries through Marmot in the last 14 days. queries is left out for callers who may not read the query log; callers who may query but not read the whole log only count their own queries.
// @Tags assets
// @Produce json
// @Param id path string true "Asset ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} assetdetail.TabCounts
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAssetsCountsID
// @Router /api/v1/assets/counts/{id} [get]
func (h *Handler) getTabCounts(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assetOr404(w, r)
	if !ok {
		return
	}
	mrn := ""
	if a.MRN != nil {
		mrn = *a.MRN
	}

	countQueries := false
	var scope assetdetail.QueryScope
	switch {
	case common.HasPermission(r.Context(), "access", "view"):
		countQueries = true
	case common.HasPermission(r.Context(), "assets", "query"):
		if principal, ok := common.PrincipalFromContext(r.Context()); ok {
			countQueries = true
			scope = assetdetail.QueryScope{PrincipalType: string(principal.Type()), PrincipalID: principal.ID()}
		}
	}

	counts, err := h.details.TabCounts(r.Context(), a.ID, mrn, countQueries, scope)
	if err != nil {
		log.Error().Err(err).Str("asset_id", a.ID).Msg("Failed to count asset tabs")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	common.RespondJSON(w, http.StatusOK, counts)
}

// @Summary List field annotations
// @Description Lists the markers people set on an asset's schema fields: personal data, certified, an edited description and glossary terms. With them come the columns that Marmot treats as personal data and what it counted, both of which go by the markers. The asset response carries the same, the list as field_annotations.
// @Tags assets
// @Produce json
// @Param id path string true "Asset ID"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} FieldAnnotationsResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID getAssetsFieldAnnotationsID
// @Router /api/v1/assets/field-annotations/{id} [get]
func (h *Handler) listFieldAnnotations(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assetOr404(w, r)
	if !ok {
		return
	}
	annotations, err := h.fieldAnnotations(r.Context(), a.ID)
	if err != nil {
		log.Error().Err(err).Str("asset_id", a.ID).Msg("Failed to list field annotations")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	facts, err := h.tableFacts(r, a)
	if err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Failed to get all that is known of the asset as a table")
	}
	common.RespondJSON(w, http.StatusOK, FieldAnnotationsResponse{annotations, personalColumns(a, annotations), facts})
}

// @Summary Set a field annotation
// @Description Sets the markers on one schema field, merging into what is there: omitted markers keep their value, an empty description clears an edited one and a field left with no markers is removed. Returns every annotated field of the asset.
// @Tags assets
// @Accept json
// @Produce json
// @Param id path string true "Asset ID"
// @Param annotation body assetdetail.FieldAnnotationInput true "Field markers"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} FieldAnnotationsResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID putAssetsFieldAnnotationsID
// @Router /api/v1/assets/field-annotations/{id} [put]
func (h *Handler) setFieldAnnotation(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assetOr404(w, r)
	if !ok {
		return
	}
	var in assetdetail.FieldAnnotationInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	updatedBy := ""
	if principal, ok := common.PrincipalFromContext(r.Context()); ok {
		updatedBy = principal.DisplayName()
	}
	if err := h.details.SetFieldAnnotation(r.Context(), a.ID, in, updatedBy); err != nil {
		if errors.Is(err, assetdetail.ErrInvalidInput) {
			common.RespondError(w, http.StatusBadRequest, err.Error())
			return
		}
		log.Error().Err(err).Str("asset_id", a.ID).Msg("Failed to set field annotation")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	h.listFieldAnnotations(w, r)
}

// @Summary Delete a field annotation
// @Description Removes every marker from one schema field.
// @Tags assets
// @Param id path string true "Asset ID"
// @Param schema query string false "Schema key the field belongs to"
// @Param path query string true "Dotted path of the field"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 204
// @Failure 400 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID deleteAssetsFieldAnnotationsID
// @Router /api/v1/assets/field-annotations/{id} [delete]
func (h *Handler) deleteFieldAnnotation(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assetOr404(w, r)
	if !ok {
		return
	}
	path := r.URL.Query().Get("path")
	if path == "" {
		common.RespondError(w, http.StatusBadRequest, "path is required")
		return
	}
	if err := h.details.DeleteFieldAnnotation(r.Context(), a.ID, r.URL.Query().Get("schema"), path); err != nil {
		log.Error().Err(err).Str("asset_id", a.ID).Msg("Failed to delete field annotation")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// TableFactsResponse is all that Marmot counted of a table, what tests showed and what else is known of it, as in the asset response.
type TableFactsResponse struct {
	ColumnFacts []tablefacts.Measured  `json:"column_facts"`
	Joins       []tablefacts.KnownJoin `json:"joins"`
	TestedKeys  []tablefacts.Tested    `json:"tested_keys"`
	TableFacts  *tablefacts.Known      `json:"table_facts,omitempty"`
} // @name TableFactsResponse

// @Summary Turn off what Marmot counted
// @Description Turns off one line that Marmot counted of a table or that a test showed: a column_facts, joins or tested_keys entry of the asset response, by its id. Nobody is told it any more, neither people nor agents and MCP clients, and it is not offered again unless the type of its columns changes. table_facts.turned_off then names who turned it off. Returns what is still told.
// @Tags assets
// @Produce json
// @Param id path string true "Asset ID"
// @Param line path string true "The id of the line"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} TableFactsResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID deleteAssetsTableFactsIDLine
// @Router /api/v1/assets/table-facts/{id}/{line} [delete]
func (h *Handler) turnOffFact(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assetOr404(w, r)
	if !ok {
		return
	}
	by := ""
	if principal, ok := common.PrincipalFromContext(r.Context()); ok {
		by = principal.DisplayName()
	}
	h.changedFacts(w, r, a, h.measured.TurnOff(r.Context(), a, h.sees(r), r.PathValue("line"), by))
}

// @Summary Turn on again what Marmot counted
// @Description Takes back that a line of a table was turned off, by its id in table_facts.turned_off. Returns what is told now.
// @Tags assets
// @Produce json
// @Param id path string true "Asset ID"
// @Param line path string true "The id of the line"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success 200 {object} TableFactsResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID putAssetsTableFactsIDLine
// @Router /api/v1/assets/table-facts/{id}/{line} [put]
func (h *Handler) turnOnFact(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assetOr404(w, r)
	if !ok {
		return
	}
	h.changedFacts(w, r, a, h.measured.TurnOn(r.Context(), a, h.sees(r), r.PathValue("line")))
}

func (h *Handler) sees(r *http.Request) tablefacts.Sees {
	return tablefacts.SeesAll(common.HasPermission(r.Context(), "assets", "view"))
}

// tableFacts is what whoever asks is told of a table, with whatever could be read of it beside an error.
func (h *Handler) tableFacts(r *http.Request, a *asset.Asset) (TableFactsResponse, error) {
	var out TableFactsResponse
	var counted, joined, tested, known error
	out.Joins, joined = h.measured.Joins(r.Context(), a, h.sees(r))
	out.TestedKeys, tested = h.measured.Tested(r.Context(), a)
	reader := h.measured
	// What comes from a table's rows, who changed it and the pipeline it is from are not for people without an account
	if p, _ := common.PrincipalFromContext(r.Context()); common.IsVisitor(p) {
		reader = nil
	}
	out.ColumnFacts, counted = reader.Of(r.Context(), a)
	out.TableFacts, known = reader.Page(r.Context(), a, len(out.ColumnFacts) > 0)
	return out, errors.Join(counted, joined, tested, known)
}

// changedFacts answers with what is told of a table after a change to it, or says what was wrong with that.
func (h *Handler) changedFacts(w http.ResponseWriter, r *http.Request, a *asset.Asset, err error) {
	var resp TableFactsResponse
	if err == nil {
		resp, err = h.tableFacts(r, a)
	}
	switch {
	case errors.Is(err, tablefacts.ErrNoLine):
		common.RespondError(w, http.StatusNotFound, "Marmot says no such thing of the table")
	case err != nil:
		log.Error().Err(err).Str("asset_id", a.ID).Msg("Failed to change what is told of a table")
		common.RespondError(w, http.StatusInternalServerError, "Internal server error")
	default:
		common.RespondJSON(w, http.StatusOK, resp)
	}
}

// fieldAnnotations are the markers on an asset's fields. A visitor does not see who set them.
func (h *Handler) fieldAnnotations(ctx context.Context, assetID string) ([]assetdetail.FieldAnnotation, error) {
	annotations, err := h.details.ListFieldAnnotations(ctx, assetID)
	if p, _ := common.PrincipalFromContext(ctx); common.IsVisitor(p) {
		for i := range annotations {
			annotations[i].UpdatedBy = ""
		}
	}
	return annotations, err
}
