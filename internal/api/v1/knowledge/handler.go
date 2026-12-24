package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/knowledge/notes"
	"github.com/marmotdata/marmot/internal/core/limits"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
	"github.com/rs/zerolog/log"
)

// Notes makes an entry with its asset and text, or nothing.
type Notes interface {
	Create(ctx context.Context, who auth.Principal, in notes.CreateInput) (*knowledge.Entry, error)
}

type Handler struct {
	service     knowledge.Service
	notes       Notes
	userService user.Service
	authService auth.Service
	config      *config.Config
}

func NewHandler(service knowledge.Service, notes Notes, userService user.Service, authService auth.Service, config *config.Config) *Handler {
	return &Handler{service: service, notes: notes, userService: userService, authService: authService, config: config}
}

func (h *Handler) Routes() []common.Route {
	view := []func(http.HandlerFunc) http.HandlerFunc{
		common.WithAuth(h.userService, h.authService, h.config),
		common.RequirePermission(h.userService, "assets", "view"),
	}
	manage := []func(http.HandlerFunc) http.HandlerFunc{
		common.WithAuth(h.userService, h.authService, h.config),
		common.RequirePermission(h.userService, "assets", "manage"),
	}
	return []common.Route{
		{Path: "/api/v1/knowledge/kinds", Method: http.MethodGet, Handler: h.listKinds, Middleware: view},
		{Path: "/api/v1/knowledge/counts", Method: http.MethodGet, Handler: h.counts, Middleware: view},
		{Path: "/api/v1/knowledge/entries", Method: http.MethodGet, Handler: h.listEntries, Middleware: view},
		{Path: "/api/v1/knowledge/entries", Method: http.MethodPost, Handler: h.createEntry, Middleware: manage},
		{Path: "/api/v1/knowledge/entries/{asset_id}", Method: http.MethodGet, Handler: h.getEntry, Middleware: view},
		{Path: "/api/v1/knowledge/entries/{asset_id}", Method: http.MethodPut, Handler: h.saveEntry, Middleware: manage},
		{Path: "/api/v1/knowledge/entries/{asset_id}/reviewed", Method: http.MethodPost, Handler: h.markReviewed, Middleware: manage},
		{Path: "/api/v1/knowledge/entries/{asset_id}/status", Method: http.MethodPost, Handler: h.changeStatus, Middleware: manage},
		{Path: "/api/v1/knowledge/entries/{asset_id}/answer", Method: http.MethodPost, Handler: h.answer, Middleware: view},
		{Path: "/api/v1/knowledge/entries/{asset_id}/checks", Method: http.MethodPost, Handler: h.addCheck, Middleware: manage},
		{Path: "/api/v1/knowledge/entries/{asset_id}/checks/{id}", Method: http.MethodDelete, Handler: h.removeCheck, Middleware: manage},
		{Path: "/api/v1/knowledge/entries/{asset_id}/links", Method: http.MethodGet, Handler: h.listLinks, Middleware: view},
		{Path: "/api/v1/knowledge/about/{asset_id}", Method: http.MethodGet, Handler: h.about, Middleware: view},
	}
}

// isPerson reports whether someone signed in to Marmot themselves makes the request, and not the assistant, an app or a key that acts for them. Only they are shown what nobody has confirmed, and only they confirm it.
func (h *Handler) isPerson(r *http.Request) bool {
	p, ok := common.PrincipalFromContext(r.Context())
	credential, _ := common.CredentialFromContext(r.Context())
	return ok && p.Type() == auth.PrincipalTypeUser && p.AsUser() != nil && credential.Type == auth.CredentialSession &&
		!origin.IsAssistant(r.Context()) && !apiauth.IssuedToApp(r, h.authService)
}

// actor is who makes the request, as an entry's history names them.
func (h *Handler) actor(r *http.Request) knowledge.Actor {
	p, ok := common.PrincipalFromContext(r.Context())
	if !ok {
		return knowledge.Actor{}
	}
	return knowledge.Actor{ID: p.ID(), Name: p.DisplayName(), Subject: p.AuditSubject(), Person: h.isPerson(r), MayEdit: p.HasPermission("assets", "manage")}
}

// asksForSuggested reads the suggested parameter and returns who asks for them, or nil. It answers the request when no person does.
func (h *Handler) asksForSuggested(w http.ResponseWriter, r *http.Request) (reader *knowledge.Actor, refused bool) {
	if r.URL.Query().Get("suggested") != "true" {
		return nil, false
	}
	if !h.isPerson(r) {
		common.RespondError(w, http.StatusForbidden, "Only a person signed in to Marmot can see what nobody has confirmed yet")
		return nil, true
	}
	a := h.actor(r)
	return &a, false
}

type KindsResponse struct {
	Kinds     []knowledge.Kind     `json:"kinds"`
	Relations []knowledge.Relation `json:"relations"`
} // @name KnowledgeKindsResponse

type EntriesResponse struct {
	Entries []knowledge.Summary `json:"entries"`
	Total   int                 `json:"total"`
} // @name KnowledgeEntriesResponse

// listKinds returns the kinds of knowledge entry, with their statuses, typed fields and starting outline, and the relations an entry can have to other assets.
//
// @Summary  List knowledge kinds
// @Tags     knowledge
// @Produce  json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  200 {object} KindsResponse
// @ID getKnowledgeKinds
// @Router   /api/v1/knowledge/kinds [get]
func (h *Handler) listKinds(w http.ResponseWriter, _ *http.Request) {
	common.RespondJSON(w, http.StatusOK, KindsResponse{Kinds: knowledge.Kinds(), Relations: knowledge.Relations()})
}

// counts sums knowledge entries by kind and state, and counts those due for review.
//
// @Summary  Count knowledge entries
// @Tags     knowledge
// @Produce  json
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  200 {object} knowledge.Counts
// @ID getKnowledgeCounts
// @Router   /api/v1/knowledge/counts [get]
func (h *Handler) counts(w http.ResponseWriter, r *http.Request) {
	c, err := h.service.Counts(r.Context())
	if err != nil {
		common.RespondError(w, http.StatusInternalServerError, "Failed to count knowledge entries")
		return
	}
	common.RespondJSON(w, http.StatusOK, c)
}

// listEntries lists knowledge entries, most recently changed first.
//
// @Summary  List knowledge entries
// @Description Lists knowledge entries. What Marmot suggested and nobody has confirmed is left out, unless a person signed in to Marmot asks for it with suggested. They get what came from themselves, and what others kept if they may edit the catalog.
// @Tags     knowledge
// @Produce  json
// @Param    kind       query string false "Comma-separated kind keys, such as policy,decision"
// @Param    status     query string false "Comma-separated statuses, such as in_force,accepted"
// @Param    q          query string false "Text to find in the title, summary, fields or pages"
// @Param    review_due query bool   false "Only entries whose review date has passed"
// @Param    suggested  query bool   false "Only entries Marmot suggested that wait to be confirmed. With status, those in it, such as retired for the ones turned down"
// @Param    readable   query bool   false "Only entries in force with no reason to look at them again and no failing check, which is what may be given to a model"
// @Param    mine       query bool   false "Only entries owned by the caller or a team they are in"
// @Param    team       query string false "Comma-separated team IDs; only entries those teams own"
// @Param    sort       query string false "updated (default, or relevance when searching), name, review or relevance"
// @Param    limit      query int    false "Entries per page, at most 100" default(25)
// @Param    offset     query int    false "Entries to skip"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  200 {object} EntriesResponse
// @Failure  403 {object} common.ErrorResponse
// @ID getKnowledgeEntries
// @Router   /api/v1/knowledge/entries [get]
func (h *Handler) listEntries(w http.ResponseWriter, r *http.Request) {
	reader, refused := h.asksForSuggested(w, r)
	if refused {
		return
	}
	q := r.URL.Query()
	f := knowledge.ListFilter{
		Kinds:     splitList(q.Get("kind")),
		Statuses:  splitList(q.Get("status")),
		Query:     q.Get("q"),
		ReviewDue: q.Get("review_due") == "true",
		Suggested: reader != nil,
		Reader:    reader,
		Readable:  q.Get("readable") == "true",
		Sort:      q.Get("sort"),
		TeamIDs:   splitList(q.Get("team")),
	}
	if q.Get("mine") == "true" {
		if p, ok := common.PrincipalFromContext(r.Context()); ok {
			f.OwnerID = p.ID()
		}
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	f.Offset, _ = strconv.Atoi(q.Get("offset"))
	entries, total, err := h.service.List(r.Context(), f)
	if err != nil {
		common.RespondError(w, http.StatusInternalServerError, "Failed to list knowledge entries")
		return
	}
	common.RespondJSON(w, http.StatusOK, EntriesResponse{Entries: entries, Total: total})
}

type EntryExistsResponse struct {
	Error string `json:"error"`
	// ExistingID is the asset ID of the entry that has the title.
	ExistingID string `json:"existing_id,omitempty"`
} // @name KnowledgeEntryExistsResponse

// createEntry makes a knowledge entry with its text, or nothing.
//
// @Summary  Create a knowledge entry
// @Description Makes an entry of a kind with its title, text, status, fields, links and owners, or nothing when any of it cannot be saved. It starts as a draft and the caller owns it, unless the request says otherwise. The response's asset_id is the entry's ID.
// @Tags     knowledge
// @Accept   json
// @Produce  json
// @Param    entry body notes.CreateInput true "The entry"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  201 {object} knowledge.Entry
// @Failure  400 {object} common.ErrorResponse
// @Failure  403 {object} common.LimitErrorResponse
// @Failure  409 {object} EntryExistsResponse
// @Failure  500 {object} common.ErrorResponse
// @ID postKnowledgeEntry
// @Router   /api/v1/knowledge/entries [post]
func (h *Handler) createEntry(w http.ResponseWriter, r *http.Request) {
	var in notes.CreateInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	p, ok := common.PrincipalFromContext(r.Context())
	if !ok {
		common.RespondError(w, http.StatusUnauthorized, "Authentication required")
		return
	}
	in.Via = "api"
	e, err := h.notes.Create(r.Context(), p, in)
	var exists *asset.ExistsError
	limit, limited := limits.AsLimitExceeded(err)
	switch {
	case err == nil:
		common.RespondJSON(w, http.StatusCreated, e)
	case limited:
		common.RespondLimitExceeded(w, limit)
	case errors.Is(err, asset.ErrAlreadyExists):
		out := EntryExistsResponse{Error: "An entry of this kind already has this title"}
		if errors.As(err, &exists) && exists.Asset != nil {
			out.ExistingID = exists.Asset.ID
		}
		common.RespondJSON(w, http.StatusConflict, out)
	case errors.Is(err, knowledge.ErrInvalid):
		h.respondEntry(w, r, nil, err)
	default:
		log.Error().Err(err).Msg("Failed to create a knowledge entry")
		common.RespondError(w, http.StatusInternalServerError, "Failed to create the knowledge entry")
	}
}

// getEntry returns an asset's knowledge entry.
//
// @Summary  Get a knowledge entry
// @Tags     knowledge
// @Produce  json
// @Param    asset_id  path  string true  "Asset ID of the entry"
// @Param    suggested query bool   false "Also return an entry Marmot suggested that nobody has confirmed, to the person it came from or, once they kept it, to those who may edit the catalog"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  200 {object} knowledge.Entry
// @Failure  403 {object} common.ErrorResponse
// @Failure  404 {object} common.ErrorResponse
// @ID getKnowledgeEntry
// @Router   /api/v1/knowledge/entries/{asset_id} [get]
func (h *Handler) getEntry(w http.ResponseWriter, r *http.Request) {
	reader, refused := h.asksForSuggested(w, r)
	if refused {
		return
	}
	var e *knowledge.Entry
	var err error
	if reader != nil {
		e, err = h.service.GetSuggested(r.Context(), r.PathValue("asset_id"), *reader)
	} else {
		e, err = h.service.Get(r.Context(), r.PathValue("asset_id"))
	}
	if errors.Is(err, knowledge.ErrNotFound) {
		common.RespondError(w, http.StatusNotFound, "No knowledge entry has that asset ID")
		return
	}
	if err != nil {
		common.RespondError(w, http.StatusInternalServerError, "Failed to read the knowledge entry")
		return
	}
	h.respondEntry(w, r, e, nil)
}

// saveEntry sets an entry's status, typed fields, review date and links, replacing what was there.
//
// @Summary  Save a knowledge entry
// @Tags     knowledge
// @Accept   json
// @Produce  json
// @Param    asset_id path string                       true "Asset ID of the entry"
// @Param    entry    body knowledge.SaveInput true "The entry"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  200 {object} knowledge.Entry
// @Failure  400 {object} common.ErrorResponse
// @Failure  403 {object} common.ErrorResponse
// @Failure  404 {object} common.ErrorResponse
// @ID putKnowledgeEntry
// @Router   /api/v1/knowledge/entries/{asset_id} [put]
func (h *Handler) saveEntry(w http.ResponseWriter, r *http.Request) {
	var in knowledge.SaveInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	by := ""
	if p, ok := common.PrincipalFromContext(r.Context()); ok {
		by = p.DisplayName()
	}
	in.Person = h.isPerson(r)
	e, err := h.service.Save(r.Context(), r.PathValue("asset_id"), in, by)
	h.respondEntry(w, r, e, err)
}

type ReviewedRequest struct {
	// ReviewBy is the next review date, as YYYY-MM-DD. Leave it out to keep the current one.
	ReviewBy *string `json:"review_by,omitempty"`
} // @name KnowledgeReviewedRequest

// markReviewed records that an owner checked the entry is still true, and can set the next review date.
//
// @Summary  Mark a knowledge entry reviewed
// @Tags     knowledge
// @Accept   json
// @Produce  json
// @Param    asset_id path string          true  "Asset ID of the entry"
// @Param    request  body ReviewedRequest false "The next review date"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  200 {object} knowledge.Entry
// @Failure  400 {object} common.ErrorResponse
// @Failure  403 {object} common.ErrorResponse
// @Failure  404 {object} common.ErrorResponse
// @ID postKnowledgeEntryReviewed
// @Router   /api/v1/knowledge/entries/{asset_id}/reviewed [post]
func (h *Handler) markReviewed(w http.ResponseWriter, r *http.Request) {
	var req ReviewedRequest
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			common.RespondError(w, http.StatusBadRequest, "Invalid request body")
			return
		}
	}
	e, err := h.service.MarkReviewed(r.Context(), r.PathValue("asset_id"), req.ReviewBy, h.actor(r))
	h.respondEntry(w, r, e, err)
}

// changeStatus moves an entry to another status and changes nothing else: Publish, Approve, Request changes and Reject. A field the new status requires that has a default, such as a decision's date, is filled with the caller's today; any other missing one must be given in fields. Each change is recorded with who made it and the note.
//
// @Summary  Change a knowledge entry's status
// @Tags     knowledge
// @Accept   json
// @Produce  json
// @Param    asset_id path string                     true "Asset ID of the entry"
// @Param    request  body knowledge.TransitionInput  true "The new status"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  200 {object} knowledge.Entry
// @Failure  400 {object} common.ErrorResponse
// @Failure  403 {object} common.ErrorResponse
// @Failure  404 {object} common.ErrorResponse
// @Failure  409 {object} common.ErrorResponse
// @ID postKnowledgeEntryStatus
// @Router   /api/v1/knowledge/entries/{asset_id}/status [post]
func (h *Handler) changeStatus(w http.ResponseWriter, r *http.Request) {
	var in knowledge.TransitionInput
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	p, ok := common.PrincipalFromContext(r.Context())
	if !ok {
		// The change is recorded against who made it, so one nobody can be named for is refused.
		common.RespondError(w, http.StatusForbidden, "Permission denied")
		return
	}
	e, err := h.service.Transition(r.Context(), r.PathValue("asset_id"), in, h.actor(r))
	if errors.Is(err, knowledge.ErrStale) {
		common.RespondError(w, http.StatusConflict, "Someone changed this entry since you opened it. Reload it and try again.")
		return
	}
	if err == nil {
		log.Info().Str("asset_id", e.AssetID).Str("to", e.Status).Str("by", p.AuditSubject()).Msg("Knowledge entry status changed")
	}
	h.respondEntry(w, r, e, err)
}

type AnswerRequest struct {
	// Keep is true to keep the fact and false to turn it down.
	Keep bool `json:"keep"`
	// Note says why, for the person's own record and whoever decides.
	Note string `json:"note,omitempty"`
} // @name KnowledgeAnswerRequest

// answer keeps or turns down a fact Marmot suggested, for the person whose words it was made of.
//
// @Summary  Answer a suggested fact
// @Description Keeps or turns down a fact Marmot suggested from what the caller said. Kept, it is in force when they may edit the catalog. Otherwise it waits, with passed_on set, for someone who may, and until then nobody else sees it. Anyone else's suggestion is not found.
// @Tags     knowledge
// @Accept   json
// @Produce  json
// @Param    asset_id path string        true "Asset ID of the entry"
// @Param    request  body AnswerRequest true "The answer"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  200 {object} knowledge.Entry
// @Failure  400 {object} common.ErrorResponse
// @Failure  403 {object} common.ErrorResponse
// @Failure  404 {object} common.ErrorResponse
// @Failure  409 {object} common.ErrorResponse
// @ID postKnowledgeEntryAnswer
// @Router   /api/v1/knowledge/entries/{asset_id}/answer [post]
func (h *Handler) answer(w http.ResponseWriter, r *http.Request) {
	var in AnswerRequest
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	e, err := h.service.Answer(r.Context(), r.PathValue("asset_id"), in.Keep, in.Note, h.actor(r))
	if errors.Is(err, knowledge.ErrStale) {
		common.RespondError(w, http.StatusConflict, "This was answered already. Reload it to see how.")
		return
	}
	h.respondEntry(w, r, e, err)
}

// addCheck adds a check to an entry: something about the catalog that has to be so for the entry to hold. It is looked at at once and then every five minutes, and an entry with one that is false is due for review and not among the readable ones.
//
// @Summary  Add a check to a knowledge entry
// @Tags     knowledge
// @Accept   json
// @Produce  json
// @Param    asset_id path string                true "Asset ID of the entry"
// @Param    request  body knowledge.NewCheck  true "The check"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  201 {object} knowledge.Check
// @Failure  400 {object} common.ErrorResponse
// @Failure  403 {object} common.ErrorResponse
// @Failure  404 {object} common.ErrorResponse
// @ID postKnowledgeEntryChecks
// @Router   /api/v1/knowledge/entries/{asset_id}/checks [post]
func (h *Handler) addCheck(w http.ResponseWriter, r *http.Request) {
	var in knowledge.NewCheck
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		common.RespondError(w, http.StatusBadRequest, "Invalid request body")
		return
	}
	c, err := h.service.AddCheck(r.Context(), r.PathValue("asset_id"), in, h.actor(r))
	if err != nil {
		h.respondEntry(w, r, nil, err)
		return
	}
	common.RespondJSON(w, http.StatusCreated, c)
}

// removeCheck removes a check from an entry, and leaves a line in the entry's history.
//
// @Summary  Remove a check from a knowledge entry
// @Tags     knowledge
// @Produce  json
// @Param    asset_id path string true "Asset ID of the entry"
// @Param    id       path string true "ID of the check"
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  204 "Removed"
// @Failure  403 {object} common.ErrorResponse
// @Failure  404 {object} common.ErrorResponse
// @ID deleteKnowledgeEntryCheck
// @Router   /api/v1/knowledge/entries/{asset_id}/checks/{id} [delete]
func (h *Handler) removeCheck(w http.ResponseWriter, r *http.Request) {
	switch err := h.service.RemoveCheck(r.Context(), r.PathValue("asset_id"), r.PathValue("id"), h.actor(r)); {
	case errors.Is(err, knowledge.ErrNoCheck):
		common.RespondError(w, http.StatusNotFound, "The entry has no such check")
	case err != nil:
		h.respondEntry(w, r, nil, err)
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

func (h *Handler) respondEntry(w http.ResponseWriter, r *http.Request, e *knowledge.Entry, err error) {
	switch {
	case errors.Is(err, knowledge.ErrNotFound):
		common.RespondError(w, http.StatusNotFound, "No knowledge entry has that asset ID")
	case errors.Is(err, knowledge.ErrInvalid):
		common.RespondError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), knowledge.ErrInvalid.Error()+": "))
	case errors.Is(err, knowledge.ErrNeedsPerson):
		common.RespondError(w, http.StatusForbidden, "Only a person signed in to Marmot can decide this")
	case err != nil:
		common.RespondError(w, http.StatusInternalServerError, "Failed to save the knowledge entry")
	default:
		reader := ""
		if p, ok := common.PrincipalFromContext(r.Context()); ok && h.isPerson(r) {
			reader = p.ID()
		}
		e.HidePrivate(reader)
		common.RespondJSON(w, http.StatusOK, e)
	}
}

// listLinks pages through an entry's links, by target name.
//
// @Summary  List a knowledge entry's links
// @Tags     knowledge
// @Produce  json
// @Param    asset_id path  string true  "Asset ID of the entry"
// @Param    relation query string false "Only links of this relation"
// @Param    cursor   query string false "The next value of the previous page"
// @Param    limit    query int    false "Links per page, at most 100" default(25)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  200 {object} knowledge.LinkPage
// @Failure  400 {object} common.ErrorResponse
// @Failure  404 {object} common.ErrorResponse
// @ID getKnowledgeEntryLinks
// @Router   /api/v1/knowledge/entries/{asset_id}/links [get]
func (h *Handler) listLinks(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	page, err := h.service.Links(r.Context(), r.PathValue("asset_id"), q.Get("relation"), q.Get("cursor"), limit)
	respond(w, page, err)
}

// about lists the knowledge entries about any asset: linked to it, matched to it by a rule on its tags, type or provider, or linked to something that contains it, such as its schema. Entries in use come first, then those not yet in use, then those no longer in use, each by name.
//
// @Summary  List knowledge about an asset
// @Tags     knowledge
// @Produce  json
// @Param    asset_id path  string true  "Asset ID"
// @Param    kind     query string false "Comma-separated kind keys"
// @Param    state    query string false "Comma-separated states: current, pending, historical"
// @Param    source   query string false "Comma-separated sources: direct, rule, inherited"
// @Param    relation query string false "Only entries linked by this relation"
// @Param    suggested query bool  false "Only entries Marmot suggested that wait to be confirmed, for a person signed in to Marmot"
// @Param    readable query bool   false "Only entries in force with no reason to look at them again and no failing check, which is what may be given to a model"
// @Param    cursor   query string false "The next value of the previous page"
// @Param    limit    query int    false "Entries per page, at most 100" default(25)
// @Security ApiKeyAuth
// @Security BearerAuth
// @Success  200 {object} knowledge.AboutPage
// @Failure  400 {object} common.ErrorResponse
// @Failure  403 {object} common.ErrorResponse
// @Failure  404 {object} common.ErrorResponse
// @ID getKnowledgeAbout
// @Router   /api/v1/knowledge/about/{asset_id} [get]
func (h *Handler) about(w http.ResponseWriter, r *http.Request) {
	reader, refused := h.asksForSuggested(w, r)
	if refused {
		return
	}
	q := r.URL.Query()
	f := knowledge.AboutFilter{
		Suggested: reader != nil,
		Reader:    reader,
		Readable:  q.Get("readable") == "true",
		Kinds:     splitList(q.Get("kind")),
		Sources:   splitList(q.Get("source")),
		Relation:  q.Get("relation"),
		Cursor:    q.Get("cursor"),
	}
	for _, s := range splitList(q.Get("state")) {
		f.States = append(f.States, knowledge.State(s))
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	page, err := h.service.About(r.Context(), r.PathValue("asset_id"), f)
	respond(w, page, err)
}

func respond[T any](w http.ResponseWriter, v *T, err error) {
	switch {
	case errors.Is(err, knowledge.ErrNotFound):
		common.RespondError(w, http.StatusNotFound, "No asset has that ID")
	case errors.Is(err, knowledge.ErrInvalid):
		common.RespondError(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), knowledge.ErrInvalid.Error()+": "))
	case err != nil:
		common.RespondError(w, http.StatusInternalServerError, "Failed to read knowledge")
	default:
		common.RespondJSON(w, http.StatusOK, v)
	}
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
