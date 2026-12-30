package assets

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/sight"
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
	return append(append(h.notPeopleRoutes(withAuth, view), h.replacedRoutes(withAuth, view, manage)...), []common.Route{
		{Path: "/api/v1/assets/counts/{id}", Method: http.MethodGet, Handler: h.getTabCounts, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, view}},
		{Path: "/api/v1/assets/field-annotations/{id}", Method: http.MethodGet, Handler: h.listFieldAnnotations, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, view}},
		{Path: "/api/v1/assets/field-annotations/{id}", Method: http.MethodPut, Handler: h.setFieldAnnotation, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, manage, view}},
		{Path: "/api/v1/assets/field-annotations/{id}", Method: http.MethodDelete, Handler: h.deleteFieldAnnotation, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, manage}},
		{Path: "/api/v1/assets/table-facts/{id}/{line}", Method: http.MethodDelete, Handler: h.turnOffFact, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, manage, view}},
		{Path: "/api/v1/assets/table-facts/{id}/{line}", Method: http.MethodPut, Handler: h.turnOnFact, Middleware: []func(http.HandlerFunc) http.HandlerFunc{withAuth, manage, view}},
		{Path: "/api/v1/assets/table-facts/{id}/{line}/right", Method: http.MethodPut, Handler: h.confirmFact, Middleware: h.byPerson(withAuth, view, manage)},
	}...)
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
	ColumnFacts []tablefacts.Measured    `json:"column_facts"`
	Joins       []tablefacts.KnownJoin   `json:"joins"`
	TestedKeys  []tablefacts.Tested      `json:"tested_keys"`
	TableFacts  *tablefacts.Known        `json:"table_facts,omitempty"`
	PointedFrom []tablefacts.PointedFrom `json:"pointed_from,omitempty"`
	HeldBy      *HeldBy                  `json:"held_by,omitempty"`
	Replaced    *asset.Replaced          `json:"replaced,omitempty"`
} // @name TableFactsResponse

// @Summary Turn off what Marmot counted
// @Description Turns off one line that Marmot counted of a table or that a test showed: a column_facts, joins, tested_keys or table_facts.references entry of the asset response, by its id. Nobody is told it any more, neither people nor agents and MCP clients, and it is not offered again unless the type of its columns changes. table_facts.turned_off then names who turned it off. Returns what is still told.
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
	h.changedFacts(w, r, a, h.factsFor(r).TurnOff(r.Context(), a, h.sees(r), r.PathValue("line"), by))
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
	h.changedFacts(w, r, a, h.factsFor(r).TurnOn(r.Context(), a, h.sees(r), r.PathValue("line")))
}

func (h *Handler) sees(r *http.Request) tablefacts.Sees {
	p, _ := common.PrincipalFromContext(r.Context())
	if h.sight != nil && h.db != nil {
		return sight.ByMRN(h.db, h.sight, p)
	}
	// Who gets this far may view assets, which a visitor's role does not say here
	return tablefacts.SeesAll(common.IsVisitor(p) || common.HasPermission(r.Context(), "assets", "view"))
}

// @Summary Say that a guess is right
// @Description Says that a guess about a table is right: a joins or column_facts.repeats entry of the asset response with guess set, by its id. Of a join the caller has to be able to view both tables. Marmot shows a guess only to a person, on the table's page and on Home, and tells it to agents and MCP clients once somebody said that it is right. Takes a person's own sign-in: no API key, app or agent may do it. Turning the line off takes it back. Returns what is told of the table now.
// @Tags assets
// @Produce json
// @Param id path string true "Asset ID"
// @Param line path string true "The id of the line"
// @Security BearerAuth
// @Success 200 {object} TableFactsResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID putAssetsTableFactsIDLineRight
// @Router /api/v1/assets/table-facts/{id}/{line}/right [put]
func (h *Handler) confirmFact(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assetOr404(w, r)
	if !ok {
		return
	}
	by := ""
	if principal, ok := common.PrincipalFromContext(r.Context()); ok {
		by = principal.DisplayName()
	}
	h.changedFacts(w, r, a, h.measured.Confirm(r.Context(), a, h.sees(r), r.PathValue("line"), by))
}

// factsFor is the reader for whoever asks: with guesses for a person who is signed in themselves, and without for keys, apps and Ask Marmot, whose answers a model reads.
func (h *Handler) factsFor(r *http.Request) *tablefacts.Reader {
	cred, ok := common.CredentialFromContext(r.Context())
	if !ok || cred.Type != auth.CredentialSession || origin.IsAssistant(r.Context()) || h.authService == nil || apiauth.IssuedToApp(r, h.authService) {
		return h.measured
	}
	return h.measured.ForPerson()
}

// tableFacts is what whoever asks is told of a table, with whatever could be read of it beside an error.
func (h *Handler) tableFacts(r *http.Request, a *asset.Asset) (TableFactsResponse, error) {
	var out TableFactsResponse
	var counted, joined, tested, known, pointed error
	out.Joins, joined = h.factsFor(r).Joins(r.Context(), a, h.sees(r))
	out.TestedKeys, tested = h.measured.Tested(r.Context(), a)
	reader, of, visitor := h.factsFor(r), a, false
	// What comes from a table's rows, who changed it and the pipeline it is from are not for people without an account
	if p, _ := common.PrincipalFromContext(r.Context()); common.IsVisitor(p) {
		reader, visitor, out.Joins = nil, true, nil
		// Nor is what was turned off for them
		told, err := h.measured.Told(r.Context(), a)
		if err != nil {
			joined = errors.Join(joined, err)
		}
		of = told[0]
	}
	out.PointedFrom, pointed = h.measured.PointedFrom(r.Context(), a, h.sees(r), !visitor)
	out.ColumnFacts, counted = reader.Of(r.Context(), a)
	out.TableFacts, known = reader.Page(r.Context(), of, h.sees(r), slices.ContainsFunc(out.ColumnFacts, func(m tablefacts.Measured) bool { return m.Rows > 0 }))
	if h.details != nil {
		out.HeldBy = h.heldBy(r, a)
	}
	var replaced error
	if !visitor {
		out.Replaced, replaced = h.replaced(r, a)
	}
	return out, errors.Join(counted, joined, tested, known, pointed, replaced)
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

// HeldBy is the tag, the glossary term or the description that has Marmot treat a whole table as personal data, whichever of its columns.
type HeldBy struct {
	By string `json:"by" enums:"tag,term,description,name"`
	// What is the tag or the term.
	What string `json:"what,omitempty"`
} // @name AssetHeldBy

// heldBy is what has the whole of an asset held, or nil.
func (h *Handler) heldBy(r *http.Request, a *asset.Asset) *HeldBy {
	terms, err := h.assetService.GetTerms(r.Context(), a.ID)
	if err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Failed to get the terms that may mark the whole asset")
	}
	about, err := sensitivity.DescribeAsSaid(r.Context(), h.details, a, terms, nil)
	if err != nil {
		log.Warn().Err(err).Str("asset_id", a.ID).Msg("Failed to read whether the asset is said not to be about people")
	}
	if by, what := about.MarkedBy(); by != "" {
		return &HeldBy{By: by, What: what}
	}
	return nil
}

// changedSince is told whoever pressed a button that the table no longer has.
const changedSince = "The table has changed since you opened this page. Reload it and look again."

// byPerson lets a person on the page through who may do something, and no API key, app or agent.
func (h *Handler) byPerson(withAuth, view, may func(http.HandlerFunc) http.HandlerFunc) []func(http.HandlerFunc) http.HandlerFunc {
	// Ask Marmot calls the API with the session of whoever it talks to
	notAsked := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if origin.IsAssistant(r.Context()) {
				common.RespondError(w, http.StatusForbidden, "Only a person can say this, on the table's page")
				return
			}
			next(w, r)
		}
	}
	return []func(http.HandlerFunc) http.HandlerFunc{
		withAuth, common.RequireJWTSession(""), notAsked, may, view, apiauth.RefuseAppTokens(h.authService),
	}
}

// notPeopleRoutes are for whoever decides which models may get personal data, since what they lift is what keeps a table's rows from the others.
func (h *Handler) notPeopleRoutes(withAuth, view func(http.HandlerFunc) http.HandlerFunc) []common.Route {
	may := h.byPerson(withAuth, view, common.RequirePermission(h.userService, "models", "manage"))
	return []common.Route{
		{Path: "/api/v1/assets/not-about-people/{id}", Method: http.MethodPut, Handler: h.sayNotPeople, Middleware: may},
		{Path: "/api/v1/assets/not-about-people/{id}", Method: http.MethodDelete, Handler: h.takeBackNotPeople, Middleware: may},
	}
}

// NotPeopleRequest is the table as whoever says that it isn't about people saw it.
type NotPeopleRequest struct {
	Name string `json:"name"`
	// Signs are the columns that speak of people, as the table's facts name them.
	Signs []string `json:"signs"`
} // @name NotPeopleRequest

// @Summary Say that a table isn't about people
// @Description Says that a table isn't about people, which its name or its columns had Marmot think. Its columns are then counted, and models, agents and public pages may get its rows as they may those of any other table. Tags, glossary terms and descriptions that mark it, columns marked as personal data and those whose own name says so, such as email, hold as before. It lasts until the table has another name or a new column that speaks of people. Takes the permission to manage models and a person's own sign-in: no API key, app or agent may do it. The request names the table and those of its columns that speak of people, as they were seen, and is refused where the table has another name or more of them since. Returns what is told of the table now.
// @Tags assets
// @Accept json
// @Produce json
// @Param id path string true "Asset ID"
// @Param seen body NotPeopleRequest true "The table as it was seen"
// @Security BearerAuth
// @Success 200 {object} TableFactsResponse
// @Failure 400 {object} common.ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 409 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID putAssetsNotAboutPeopleID
// @Router /api/v1/assets/not-about-people/{id} [put]
func (h *Handler) sayNotPeople(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assetOr404(w, r)
	if !ok {
		return
	}
	var seen NotPeopleRequest
	if err := json.NewDecoder(r.Body).Decode(&seen); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	by := ""
	if principal, ok := common.PrincipalFromContext(r.Context()); ok {
		by = principal.DisplayName()
	}
	said, thought, err := h.measured.NotPeople(r.Context(), a, by)
	if err == nil && !thought {
		// Somebody else may have been quicker, whose name stays
		facts, err := h.tableFacts(r, a)
		if err == nil && facts.TableFacts != nil && facts.TableFacts.People != nil {
			common.RespondJSON(w, http.StatusOK, facts)
			return
		}
		common.RespondError(w, http.StatusConflict, changedSince)
		return
	}
	if err == nil && (seen.Name != said.Name || slices.ContainsFunc(said.Signs, func(c string) bool { return !slices.Contains(seen.Signs, c) })) {
		common.RespondError(w, http.StatusConflict, changedSince)
		return
	}
	if err == nil {
		err = h.details.SayNotPeople(r.Context(), a.ID, said)
	}
	if err == nil {
		log.Info().Str("asset_id", a.ID).Str("by", by).Msg("Somebody said that a table is not about people")
	}
	h.changedFacts(w, r, a, err)
}

// @Summary Take back that a table isn't about people
// @Description Has Marmot go by the name and the columns of a table again. What it counted for no other reason is deleted. Takes the same rights as saying it. Returns what is told of the table now.
// @Tags assets
// @Produce json
// @Param id path string true "Asset ID"
// @Security BearerAuth
// @Success 200 {object} TableFactsResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} common.ErrorResponse
// @Failure 404 {object} common.ErrorResponse
// @Failure 500 {object} common.ErrorResponse
// @ID deleteAssetsNotAboutPeopleID
// @Router /api/v1/assets/not-about-people/{id} [delete]
func (h *Handler) takeBackNotPeople(w http.ResponseWriter, r *http.Request) {
	a, ok := h.assetOr404(w, r)
	if !ok {
		return
	}
	err := h.details.TakeBackNotPeople(r.Context(), a.ID)
	if err == nil {
		by := ""
		if principal, ok := common.PrincipalFromContext(r.Context()); ok {
			by = principal.DisplayName()
		}
		log.Info().Str("asset_id", a.ID).Str("by", by).Msg("Somebody took back that a table is not about people")
	}
	h.changedFacts(w, r, a, err)
}
