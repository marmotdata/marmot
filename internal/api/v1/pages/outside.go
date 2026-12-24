package pages

import (
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/datapage"
)

// LinkHeader carries what a page's link holds. It is behind the # of the link, which no browser sends, so it is in no log of addresses.
const LinkHeader = "X-Marmot-Page-Link"

// OutsidePage is a page for someone with its link. It says nothing of where in Marmot, or in what system, its data is.
type OutsidePage struct {
	Title string `json:"title"`
	// Owner is the name of whoever shares it.
	Owner string `json:"owner"`
	// TakenAt is when its figures were read.
	TakenAt time.Time `json:"taken_at"`
	Parts   []Part    `json:"parts"`
} // @name DataPageOutside

// drawnOutside names every field that leaves, so that one added to a page or a result later does not leave with them.
func drawnOutside(v *datapage.OutsideView) OutsidePage {
	in := drawn(&datapage.View{Page: v.Page, Owner: v.Owner})
	out := OutsidePage{Title: unlinked(in.Title), Owner: in.Owner, TakenAt: in.TakenAt, Parts: make([]Part, 0, len(in.Parts))}
	for _, p := range in.Parts {
		part := Part{Kind: p.Kind, Text: unlinked(p.Text), WrittenFor: p.WrittenFor, Stale: p.Stale, Units: p.Units, Was: p.Was}
		if r := p.Result; r != nil {
			part.Result = &assistant.QueryCard{
				Columns: r.Columns, Rows: r.Rows, RowCount: r.RowCount, Truncated: r.Truncated, Format: r.Format, Unit: r.Unit, Chart: r.Chart, Basis: unlinked(r.Basis),
			}
		}
		out.Parts = append(out.Parts, part)
	}
	return out
}

var (
	// markdownLink is a link or picture of Markdown, whose text may hold brackets and whose address may hold parentheses, each once.
	markdownLink = regexp.MustCompile(`!?\[((?:[^\[\]]|\[[^\[\]]*\])*)\](?:\((?:[^()]|\([^()]*\))*\)|\[[^\[\]]*\])`)
	// linkTarget is a line that says where a link further up leads.
	linkTarget = regexp.MustCompile(`(?m)^[ \t]*\[[^\]\n]+\]:[ \t]*\S.*$`)
	htmlTag    = regexp.MustCompile(`</?[A-Za-z][^<>]*>`)
	bareLink   = regexp.MustCompile(`<?(?i:\b[a-z][a-z0-9+.-]*://|\bwww\.)[^\s<>)\]"'` + "`" + `]+>?`)
)

// unlinked is a text without its links and the addresses in it, which may name what is inside: a link keeps its words, and a bare address becomes a dash of dots.
func unlinked(s string) string {
	s = linkTarget.ReplaceAllString(s, "")
	for {
		out := markdownLink.ReplaceAllString(s, "$1")
		if out == s {
			break
		}
		s = out
	}
	return htmlTag.ReplaceAllString(bareLink.ReplaceAllString(s, "…"), "")
}

// @Summary Open a page by its link
// @Description The page a link for people outside Marmot opens. It takes no sign-in, only what the link holds. A link that is wrong, has ended or was ended and one whose page may not be shown are answered alike. No query runs.
// @Tags pages
// @Produce json
// @Param X-Marmot-Page-Link header string true "What the link holds after its #"
// @Success 200 {object} OutsidePage
// @Failure 404 {object} ErrorResponse
// @Failure 429 {object} ErrorResponse
// @ID openPageLink
// @Router /api/v1/page-link [get]
func (h *Handler) openLink(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Referrer-Policy", "no-referrer")
	v, err := h.service.OpenLink(r.Context(), r.Header.Get(LinkHeader))
	switch {
	case err == nil:
		common.RespondJSON(w, http.StatusOK, drawnOutside(v))
	case errors.Is(err, datapage.ErrLinkBusy):
		respond(w, http.StatusTooManyRequests, "too_often", "This page was opened too often. Try again in a minute", "")
	case errors.Is(err, datapage.ErrNoLink):
		respond(w, http.StatusNotFound, "not_found", "This link opens no page", "")
	default:
		log.Error().Err(err).Msg("A page's link could not be opened")
		respond(w, http.StatusInternalServerError, "failed", "Something went wrong with the page", "")
	}
}

// LinkRequest says how long a link lasts.
type LinkRequest struct {
	Days int `json:"days" enums:"7,30"`
} // @name DataPageLinkRequest

// MadeLink is a new link, whose token is shown this once.
type MadeLink struct {
	// Token goes behind the # of the page's address for people outside, /p.
	Token   string            `json:"token"`
	Sharing *datapage.Sharing `json:"sharing"`
} // @name DataPageMadeLink

// @Summary Make a link for people outside Marmot
// @Description A link that opens one of your pages without signing in, for 7 or 30 days. It takes the place of the one the page has. An administrator has to allow such links, and a page that may show sensitive data gets none.
// @Tags pages
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Param request body LinkRequest true "How long it lasts"
// @Success 200 {object} MadeLink
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @ID makePageLink
// @Router /api/v1/pages/{id}/link [post]
func (h *Handler) makeLink(w http.ResponseWriter, r *http.Request) {
	var in LinkRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	token, err := h.service.MakeLink(r.Context(), person(r), r.PathValue("id"), in.Days)
	if err != nil {
		fail(w, r, err)
		return
	}
	s, err := h.service.Sharing(r.Context(), person(r), r.PathValue("id"))
	if err != nil {
		fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, MadeLink{Token: token, Sharing: s})
}

// @Summary End the link for people outside Marmot
// @Tags pages
// @Produce json
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Success 200 {object} datapage.Sharing
// @Success 204 "Done, for an owner who may no longer query the data"
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @ID endPageLink
// @Router /api/v1/pages/{id}/link [delete]
func (h *Handler) endLink(w http.ResponseWriter, r *http.Request) {
	h.tellSharing(w, r, h.service.EndLink(r.Context(), person(r).ID(), r.PathValue("id")))
}

// OpenPages is what an administrator sees of pages that others may open.
type OpenPages struct {
	// LinksAllowed is whether pages may have links for people outside Marmot.
	LinksAllowed bool                `json:"links_allowed"`
	Pages        []datapage.OpenPage `json:"pages"`
} // @name DataPageOpenPages

// LinksRequest switches links for people outside Marmot.
type LinksRequest struct {
	LinksAllowed bool `json:"links_allowed"`
} // @name DataPageLinksRequest

// @Summary List the pages that are shared
// @Description Every page of the instance that someone besides its owner may open, and whether pages may have links for people outside Marmot. Pages nobody shared are not listed.
// @Tags pages
// @Produce json
// @Security BearerAuth
// @Success 200 {object} OpenPages
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @ID listOpenPages
// @Router /api/v1/page-sharing [get]
func (h *Handler) openPages(w http.ResponseWriter, r *http.Request) {
	allowed, err := h.service.LinksAllowed(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	pages, err := h.service.OpenPages(r.Context())
	if err != nil {
		fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, OpenPages{LinksAllowed: allowed, Pages: pages})
}

// @Summary Allow links for people outside Marmot
// @Description Switched off, every link there is ends for good.
// @Tags pages
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param request body LinksRequest true "Whether links are allowed"
// @Success 200 {object} OpenPages
// @Failure 400 {object} ErrorResponse
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @ID allowPageLinks
// @Router /api/v1/page-sharing [put]
func (h *Handler) allowLinks(w http.ResponseWriter, r *http.Request) {
	var in LinksRequest
	if !common.DecodeStrict(w, r, maxBody, &in, false) {
		return
	}
	if err := h.service.AllowLinks(r.Context(), in.LinksAllowed, person(r).ID()); err != nil {
		fail(w, r, err)
		return
	}
	h.openPages(w, r)
}

// @Summary Stop the sharing of a page
// @Description Takes everyone off anyone's page and ends its link. The page stays with its owner, who can share it again.
// @Tags pages
// @Produce json
// @Security BearerAuth
// @Param id path string true "Page ID"
// @Success 200 {object} OpenPages
// @Failure 401 {object} common.ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @ID stopPageSharing
// @Router /api/v1/page-sharing/{id} [delete]
func (h *Handler) closePage(w http.ResponseWriter, r *http.Request) {
	if err := h.service.Close(r.Context(), r.PathValue("id"), person(r).ID()); err != nil {
		fail(w, r, err)
		return
	}
	h.openPages(w, r)
}
