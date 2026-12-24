package pages

import (
	"net/http"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/datapage"
)

// @Summary List your pages
// @Description The pages the signed-in person made. One that nobody opened for 90 days is archived, and deleted 30 days later unless it is opened.
// @Tags pages
// @Produce json
// @Security BearerAuth
// @Success 200 {object} List
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @ID listPages
// @Router /api/v1/pages [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	pages, err := h.service.List(r.Context(), person(r).ID())
	if err != nil {
		fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, List{Pages: pages, Available: h.service.Available()})
}

// @Summary Make a page from an answer
// @Description Runs the queries behind an answer of Ask Marmot once more, as the signed-in person, and keeps what they return as a page. An answer that has a page already answers with that one and runs nothing. When a query does not run, no page is made.
// @Tags pages
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body MakeRequest true "The answer"
// @Success 200 {object} Made
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 502 {object} ErrorResponse
// @ID makePage
// @Router /api/v1/pages [post]
func (h *Handler) make(w http.ResponseWriter, r *http.Request) {
	var in MakeRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	owner := person(r)
	a, err := h.answers.PageAnswer(r.Context(), owner.ID(), in.ConversationID, in.MessageID)
	if err != nil {
		fail(w, r, err)
		return
	}
	id, err := h.service.Make(r.Context(), owner, draftOf(a))
	if err != nil {
		fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, Made{ID: id})
}

// @Summary Get a page
// @Description A page with the stored results it shows: your own, or one shared with you. Statements are left out for someone who may not query the data themselves. No query runs.
// @Tags pages
// @Produce json
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Success 200 {object} Page
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @ID getPage
// @Router /api/v1/pages/{id} [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	h.show(w, r, nil)
}

// show answers with the page as it stands, once what was done to it went well.
func (h *Handler) show(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		fail(w, r, err)
		return
	}
	v, err := h.service.Open(r.Context(), person(r), r.PathValue("id"))
	if err != nil {
		fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	common.RespondJSON(w, http.StatusOK, drawn(v))
}

// @Summary Edit one of your pages
// @Description Changes a page's title, its words and the order of its parts, and takes off the parts it does not name. Results cannot be changed. No query runs.
// @Tags pages
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Param request body datapage.Edit true "The page as it shall be"
// @Success 200 {object} Page
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @ID editPage
// @Router /api/v1/pages/{id} [put]
func (h *Handler) edit(w http.ResponseWriter, r *http.Request) {
	var in datapage.Edit
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	h.show(w, r, h.service.Edit(r.Context(), person(r), r.PathValue("id"), in))
}

// @Summary Refresh one of your pages
// @Description Runs the page's queries once more, as the signed-in person. When one does not run, the page stays as it was. Words that give a figure the new results no longer hold are not shown until they are edited.
// @Tags pages
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Param request body ChangeRequest true "The page as it was seen"
// @Success 200 {object} Page
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 429 {object} ErrorResponse
// @Failure 502 {object} ErrorResponse
// @ID refreshPage
// @Router /api/v1/pages/{id}/refresh [post]
func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) {
	var in ChangeRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	h.show(w, r, h.service.Refresh(r.Context(), person(r), r.PathValue("id"), in.Version))
}

// @Summary Undo the last change to one of your pages
// @Description Takes back the last edit or refresh, with the figures the page had before it. It can be called again to go further back, while can_undo is true. No query runs.
// @Tags pages
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Param request body ChangeRequest true "The page as it was seen"
// @Success 200 {object} Page
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @ID undoPage
// @Router /api/v1/pages/{id}/undo [post]
func (h *Handler) undo(w http.ResponseWriter, r *http.Request) {
	var in ChangeRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	h.show(w, r, h.service.Undo(r.Context(), person(r), r.PathValue("id"), in.Version))
}

// @Summary Delete one of your pages
// @Description Deletes a page with everything it kept. It cannot be brought back.
// @Tags pages
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Success 204
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @ID deletePage
// @Router /api/v1/pages/{id} [delete]
func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	if err := h.service.Delete(r.Context(), person(r).ID(), r.PathValue("id")); err != nil {
		fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
