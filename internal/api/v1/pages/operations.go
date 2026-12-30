package pages

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/datapage"
	"github.com/marmotdata/marmot/internal/core/user"
)

// @Summary List pages
// @Description The pages the signed-in person made, and those shared with them. One that nobody opened for 90 days is archived, and deleted 30 days later unless it is opened.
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
	shared, err := h.service.Shared(r.Context(), person(r))
	if err != nil {
		fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, List{Pages: pages, Shared: shared, Available: h.service.Available()})
}

// @Summary Make a page from an answer
// @Description Runs the queries behind an answer of Ask Marmot once more, as the signed-in person, and keeps what they return as a page. An answer that has a page already answers with that one and runs nothing. When a query does not run, no page is made. Only one that the chat folds and the answer takes a figure from may fail: the page is made without it and says that it is missing.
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
// @Failure 503 {object} ErrorResponse
// @ID getPage
// @Router /api/v1/pages/{id} [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	h.show(w, r, nil)
}

// show does something to the page and answers with it as it then stands. It waits for room first, so that whoever is told to try again changed nothing.
func (h *Handler) show(w http.ResponseWriter, r *http.Request, do func() error) {
	leave, err := h.service.Room(r.Context())
	h.showIn(w, r, leave, err, do)
}

// showIn is show in the room it is given, or without any when err says why there is none.
func (h *Handler) showIn(w http.ResponseWriter, r *http.Request, leave func(), err error, do func() error) {
	if err != nil {
		fail(w, r, err)
		return
	}
	page, err := func() ([]byte, error) {
		defer leave()
		if do != nil {
			if err := do(); err != nil {
				return nil, err
			}
		}
		v, err := h.service.Open(r.Context(), person(r), r.PathValue("id"))
		if err != nil {
			return nil, err
		}
		page := drawn(v)
		page.Brand = h.brand(r.Context())
		return json.Marshal(page)
	}()
	if err != nil {
		fail(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	send(w, page)
}

// send answers with a page that is written out already.
func send(w http.ResponseWriter, page []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(page)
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
// @Failure 503 {object} ErrorResponse
// @ID editPage
// @Router /api/v1/pages/{id} [put]
func (h *Handler) edit(w http.ResponseWriter, r *http.Request) {
	var in datapage.Edit
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	h.show(w, r, func() error { return h.service.Edit(r.Context(), person(r), r.PathValue("id"), in) })
}

// @Summary Refresh one of your pages
// @Description Runs the page's queries once more, as the signed-in person. A result whose query does not run stays as it was, with when it was read. When none of them runs, so does the page. Words that give a figure the new results no longer hold are not shown until they are edited.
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
// @Failure 503 {object} ErrorResponse
// @ID refreshPage
// @Router /api/v1/pages/{id}/refresh [post]
func (h *Handler) refresh(w http.ResponseWriter, r *http.Request) {
	var in ChangeRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	// Without room yet, which it would keep from others for as long as a source takes
	if err := h.service.Refresh(r.Context(), person(r), r.PathValue("id"), in.Version); err != nil {
		fail(w, r, err)
		return
	}
	leave, err := h.service.Room(r.Context())
	for errors.Is(err, datapage.ErrCrowded) && r.Context().Err() == nil {
		// The page has changed, so there is nothing to try again
		leave, err = h.service.Room(r.Context())
	}
	h.showIn(w, r, leave, err, nil)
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
// @Failure 503 {object} ErrorResponse
// @ID undoPage
// @Router /api/v1/pages/{id}/undo [post]
func (h *Handler) undo(w http.ResponseWriter, r *http.Request) {
	var in ChangeRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	h.show(w, r, func() error { return h.service.Undo(r.Context(), person(r), r.PathValue("id"), in.Version) })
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

// @Summary See who may open one of your pages
// @Description The people and teams a page is shared with, and what Marmot found of its data that may be sensitive.
// @Tags pages
// @Produce json
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Success 200 {object} datapage.Sharing
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @ID getPageSharing
// @Router /api/v1/pages/{id}/sharing [get]
func (h *Handler) sharing(w http.ResponseWriter, r *http.Request) {
	h.tellSharing(w, r, nil)
}

// tellSharing answers with who may open the page now, once a change to that went well.
func (h *Handler) tellSharing(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		fail(w, r, err)
		return
	}
	s, err := h.service.Sharing(r.Context(), person(r), r.PathValue("id"))
	if errors.Is(err, datapage.ErrLostData) && r.Method == http.MethodDelete {
		// They took someone off a page they may no longer see themselves
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, s)
}

// @Summary Find someone to share a page with
// @Description Up to 8 people and teams whose name holds the text, for the owner of the page. No email addresses. A username is given only where two people have the same name.
// @Tags pages
// @Produce json
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Param q query string true "Part of a name, at least 2 characters"
// @Success 200 {object} People
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 429 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @ID findPagePeople
// @Router /api/v1/pages/{id}/people [get]
func (h *Handler) people(w http.ResponseWriter, r *http.Request) {
	found, err := h.service.Find(r.Context(), person(r), r.PathValue("id"), r.URL.Query().Get("q"))
	if err != nil {
		fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, People{People: found})
}

// @Summary Share one of your pages
// @Description Lets a person or a team open a page, always as it stands. They can change nothing. Someone who may not query the data on it sees the page only when whoever shares it has pages:share.
// @Tags pages
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Param request body ShareRequest true "The person or team"
// @Success 200 {object} datapage.Sharing
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @ID sharePage
// @Router /api/v1/pages/{id}/sharing [post]
func (h *Handler) share(w http.ResponseWriter, r *http.Request) {
	var in ShareRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	var with datapage.ShareWith
	switch in.Kind {
	case datapage.SharedWithTeam:
		with.TeamID = in.ID
	case datapage.SharedWithPerson:
		if uuid.Validate(in.ID) != nil {
			fail(w, r, datapage.ErrNoSuchPerson)
			return
		}
		u, err := h.userService.Get(r.Context(), in.ID)
		if errors.Is(err, user.ErrUserNotFound) {
			err = datapage.ErrNoSuchPerson
		}
		if err != nil {
			fail(w, r, err)
			return
		}
		with.Person = auth.NewUserPrincipal(u)
	default:
		respond(w, http.StatusBadRequest, "invalid", "kind is user or team", "")
		return
	}
	beyond, err := h.maySharePast(r)
	if err != nil {
		fail(w, r, err)
		return
	}
	h.tellSharing(w, r, h.service.Share(r.Context(), person(r), r.PathValue("id"), with, beyond))
}

// maySharePast reports whether the person may show data to people who cannot query it.
func (h *Handler) maySharePast(r *http.Request) (bool, error) {
	return h.userService.HasPermission(r.Context(), person(r).ID(), "pages", "share")
}

// @Summary Stop sharing one of your pages
// @Description Takes a person or a team off a page. It no longer opens for them.
// @Tags pages
// @Produce json
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Param kind path string true "What it is shared with" Enums(user, team)
// @Param with path string true "The person's or team's ID"
// @Success 200 {object} datapage.Sharing
// @Success 204 "Done, for an owner who may no longer query the data"
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @ID unsharePage
// @Router /api/v1/pages/{id}/sharing/{kind}/{with} [delete]
func (h *Handler) unshare(w http.ResponseWriter, r *http.Request) {
	h.tellSharing(w, r, h.service.Unshare(r.Context(), person(r).ID(), r.PathValue("id"), r.PathValue("kind"), r.PathValue("with")))
}
