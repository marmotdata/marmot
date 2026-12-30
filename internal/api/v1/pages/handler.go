// Package pages serves the pages people make from what Ask Marmot answered. Looking at one never runs a query: only making and refreshing do.
package pages

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/rs/zerolog/log"

	apiauth "github.com/marmotdata/marmot/internal/api/auth"
	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/brandread"
	"github.com/marmotdata/marmot/internal/core/datapage"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/pkg/config"
)

const maxBody = 1 << 20

// Answers gives an answer of a person's chat to make a page from. assistant.Service is one.
type Answers interface {
	PageAnswer(ctx context.Context, userID, conversationID string, messageID int64) (*assistant.PageAnswer, error)
}

// Handler serves pages to the person who made them.
type Handler struct {
	service     *datapage.Service
	answers     Answers
	userService user.Service
	authService auth.Service
	config      *config.Config
	brands      *brandread.Reader
	// reading holds a place for each web page that is read for its brand
	reading chan struct{}
}

// NewHandler returns a Handler.
func NewHandler(service *datapage.Service, answers Answers, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	return &Handler{service: service, answers: answers, userService: userService, authService: authService, config: cfg, brands: brandread.New(), reading: make(chan struct{}, 2)}
}

// PersonFrom reads accounts for pages, with the roles they have at that moment.
func PersonFrom(users user.Service) func(ctx context.Context, id string) (auth.Principal, error) {
	return func(ctx context.Context, id string) (auth.Principal, error) {
		u, err := users.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		return auth.NewUserPrincipal(u), nil
	}
}

type mw = func(http.HandlerFunc) http.HandlerFunc

// Routes returns the routes of pages. Each but that of a page's link takes the person's own sign-in: a page belongs to a person, and no assistant, API key or connected app makes, changes or refreshes one.
func (h *Handler) Routes() []common.Route {
	withAuth := common.WithAuth(h.userService, h.authService, h.config)
	view := []mw{withAuth, common.RequirePermission(h.userService, "pages", "view"), h.inPerson}
	manage := []mw{withAuth, common.RequirePermission(h.userService, "pages", "manage"), h.inPerson}
	// Each of these opens the page to tell who may see it, and answers with little
	roomed := append(slices.Clone(manage), h.withRoom)
	admin := []mw{withAuth, common.RequirePermission(h.userService, "users", "manage"), h.inPerson}
	return []common.Route{
		{Path: "/api/v1/pages", Method: http.MethodGet, Handler: h.list, Middleware: view},
		{Path: "/api/v1/pages", Method: http.MethodPost, Handler: h.make, Middleware: manage},
		{Path: "/api/v1/pages/{id}", Method: http.MethodGet, Handler: h.get, Middleware: view},
		{Path: "/api/v1/pages/{id}", Method: http.MethodPut, Handler: h.edit, Middleware: manage},
		{Path: "/api/v1/pages/{id}", Method: http.MethodDelete, Handler: h.remove, Middleware: manage},
		{Path: "/api/v1/pages/{id}/refresh", Method: http.MethodPost, Handler: h.refresh, Middleware: manage},
		{Path: "/api/v1/pages/{id}/undo", Method: http.MethodPost, Handler: h.undo, Middleware: manage},
		{Path: "/api/v1/pages/{id}/sharing", Method: http.MethodGet, Handler: h.sharing, Middleware: roomed},
		{Path: "/api/v1/pages/{id}/sharing", Method: http.MethodPost, Handler: h.share, Middleware: roomed},
		{Path: "/api/v1/pages/{id}/sharing/{kind}/{with}", Method: http.MethodDelete, Handler: h.unshare, Middleware: roomed},
		{Path: "/api/v1/pages/{id}/people", Method: http.MethodGet, Handler: h.people, Middleware: roomed},
		{Path: "/api/v1/pages/{id}/link", Method: http.MethodPost, Handler: h.makeLink, Middleware: roomed},
		{Path: "/api/v1/pages/{id}/link", Method: http.MethodDelete, Handler: h.endLink, Middleware: roomed},
		{Path: "/api/v1/page-sharing", Method: http.MethodGet, Handler: h.openPages, Middleware: admin},
		{Path: "/api/v1/page-sharing", Method: http.MethodPut, Handler: h.allowLinks, Middleware: admin},
		{Path: "/api/v1/page-sharing/{id}", Method: http.MethodDelete, Handler: h.closePage, Middleware: admin},
		{Path: "/api/v1/page-brand", Method: http.MethodGet, Handler: h.getBrand, Middleware: admin},
		{Path: "/api/v1/page-brand", Method: http.MethodPut, Handler: h.setBrand, Middleware: admin},
		{Path: "/api/v1/page-brand/read", Method: http.MethodPost, Handler: h.readBrand, Middleware: admin},
		// Public: whoever opens a link has no account. What the link holds is all it takes, and it opens one page and nothing else.
		{Path: "/api/v1/page-link", Method: http.MethodGet, Handler: h.openLink},
	}
}

// inPerson admits only the person's own sign-in to Marmot, which the anonymous user of an open instance does not have.
func (h *Handler) inPerson(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		cred, ok := common.CredentialFromContext(r.Context())
		if !ok || cred.Type != auth.CredentialSession || common.CreatedBy(r.Context()) == nil || person(r).Type() != auth.PrincipalTypeUser ||
			origin.IsAssistant(r.Context()) || apiauth.IssuedToApp(r, h.authService) {
			respond(w, http.StatusForbidden, "own_sign_in_required", "Pages are only for people signed in to Marmot themselves", "")
			return
		}
		next(w, r)
	}
}

// withRoom waits for room to open a page and gives it back once next has answered.
func (h *Handler) withRoom(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		leave, err := h.service.Room(r.Context())
		if err != nil {
			fail(w, r, err)
			return
		}
		defer leave()
		next(w, r)
	}
}

// person is who asks. Every route is behind common.WithAuth, which sets it.
func person(r *http.Request) auth.Principal {
	p, _ := common.PrincipalFromContext(r.Context())
	return p
}

// Page is a page as the person asking may see it.
type Page struct {
	ID string `json:"id"`
	// Mine is whether it is their own. Only its owner changes, refreshes or deletes a page.
	Mine bool `json:"mine"`
	// Owner is the name of whoever shares it, when it is not their own.
	Owner string `json:"owner,omitempty"`
	// Shared is whether anyone else may open it, said only to its owner.
	Shared bool   `json:"shared,omitempty"`
	Title  string `json:"title"`
	// Version is sent back with a change, which is refused when the page has changed since.
	Version int `json:"version"`
	// TakenAt is when its figures were read.
	TakenAt time.Time `json:"taken_at"`
	// CanUndo is whether its last change can be taken back.
	CanUndo bool   `json:"can_undo"`
	Parts   []Part `json:"parts"`
	// Brand is how the instance's pages look, absent when nobody chose.
	Brand *datapage.Brand `json:"brand,omitempty"`
} // @name DataPage

// Part is one block of a page: words or a result.
type Part struct {
	Kind string `json:"kind" enums:"words,result"`
	// Text is the words, in Markdown.
	Text string `json:"text,omitempty"`
	// WrittenFor is when the figures the words were written for were read, when the page's are others.
	WrittenFor *time.Time `json:"written_for,omitempty"`
	// Stale are figures in the words that the page's results no longer hold.
	Stale []string `json:"stale,omitempty"`
	// Hidden words are not shown on the page until they are edited, since figures they give are gone.
	Hidden bool `json:"hidden,omitempty"`
	// Result is a query with every row the page holds, and how it is drawn. Its statement is empty for someone who may not query the data themselves.
	Result *assistant.QueryCard `json:"result,omitempty"`
	// Format is how the answer had its result shown, given to its owner once the result has a unit of their own, which can stand in its way.
	Format *string `json:"format,omitempty"`
	// Units is the unit of each of the result's columns, where the catalogue states one.
	Units []string `json:"units,omitempty"`
	// Was is the single value or the chart's total before the last refresh, when that changed it.
	Was *datapage.Was `json:"was,omitempty"`
	// ReadAt is when the result was read, when its query did not run at the last refresh and it is older than the page's others.
	ReadAt *time.Time `json:"read_at,omitempty"`
	// Failed is why the result's query did not run at the last refresh, or when the page was made. Told only to its owner.
	Failed string `json:"failed,omitempty" enums:"not_allowed,source_gone,source_failed"`
	// Missing stands in place of a result that could not be read yet. Only its owner sees such a part.
	Missing *Missing `json:"missing,omitempty"`
} // @name DataPagePart

// Missing tells which result a page is missing.
type Missing struct {
	Source string `json:"source"`
	// Columns are what the answer's own result had.
	Columns []string `json:"columns"`
} // @name DataPageMissing

// List is the person's pages.
type List struct {
	// Pages are those opened last first, and archived ones at the end.
	Pages []datapage.Summary `json:"pages"`
	// Shared are the pages of others that they may open, those opened last first.
	Shared []datapage.SharedPage `json:"shared"`
	// Available is false on a server without an encryption key, which keeps no pages.
	Available bool `json:"available"`
} // @name DataPageList

// MakeRequest names the answer to make a page from.
type MakeRequest struct {
	ConversationID string `json:"conversation_id"`
	// MessageID is any message of the answer.
	MessageID int64 `json:"message_id"`
} // @name DataPageMakeRequest

// Made is the page an answer has.
type Made struct {
	ID string `json:"id"`
} // @name DataPageMade

// People are those a page can be shared with.
type People struct {
	People []datapage.Someone `json:"people"`
} // @name DataPagePeople

// ShareRequest names who shall be able to open a page.
type ShareRequest struct {
	Kind string `json:"kind" enums:"user,team"`
	ID   string `json:"id"`
} // @name DataPageShareRequest

// ChangeRequest names the page as the person sees it.
type ChangeRequest struct {
	Version int `json:"version"`
} // @name DataPageChangeRequest

// ErrorResponse is a refusal the page acts on by its code.
type ErrorResponse struct {
	Error string `json:"error"`
	// Code is own_sign_in_required, no_key, not_found, no_data_access, lost_data_access, cannot_show_data, no_such_person, too_many_shares, no_link, links_off, unreadable, invalid, not_a_unit, not_a_brand, not_a_logo, not_an_address, page_not_read, changed, busy, crowded, nothing_to_undo, too_often, too_many, too_much, full, row_too_big, no_results, query_too_long, not_allowed, source_gone or source_failed.
	Code string `json:"code"`
	// Source is the data source that could not be read.
	Source string `json:"source,omitempty"`
	// Refused is what stands against a link, with no_link.
	Refused *datapage.Refusal `json:"refused,omitempty"`
} // @name DataPageError

func respond(w http.ResponseWriter, status int, code, message, source string) {
	common.RespondJSON(w, status, ErrorResponse{Error: message, Code: code, Source: source})
}

// fail answers with what went wrong in plain words. What a source said of a failed query stays in the query log.
func fail(w http.ResponseWriter, r *http.Request, err error) {
	source := ""
	var failed *datapage.QueryError
	var refused *datapage.Refusal
	if errors.As(err, &failed) {
		source = failed.Source
		log.Info().Err(err).Str("path", r.URL.Path).Msg("A page's query did not run")
	}
	is := func(targets ...error) bool {
		for _, t := range targets {
			if errors.Is(err, t) {
				return true
			}
		}
		return false
	}
	switch {
	case is(datapage.ErrNotAPerson):
		respond(w, http.StatusForbidden, "own_sign_in_required", "Pages belong to a person who is signed in", "")
	case is(datapage.ErrNoKey):
		respond(w, http.StatusConflict, "no_key", "Pages need an encryption key, which an administrator sets as server.encryption_key", "")
	case is(datapage.ErrNotFound, assistant.ErrNotFound):
		respond(w, http.StatusNotFound, "not_found", "There is no such page", "")
	case is(datapage.ErrLostData):
		respond(w, http.StatusForbidden, "lost_data_access", "You no longer have access to the data on this page", "")
	case is(datapage.ErrNoData):
		respond(w, http.StatusForbidden, "no_data_access", "You don't have access to the data on this page", "")
	case is(datapage.ErrCannotShare):
		respond(w, http.StatusForbidden, "cannot_show_data", "They don't have access to the data on this page, and showing it to them takes the permission pages:share", "")
	case is(datapage.ErrNoSuchPerson):
		respond(w, http.StatusNotFound, "no_such_person", "There is no such person or team", "")
	case is(datapage.ErrTooManyShares):
		respond(w, http.StatusConflict, "too_many_shares", "A page can be shared with 100 people and teams. Share it with a team instead", "")
	case errors.As(err, &refused):
		common.RespondJSON(w, http.StatusConflict, ErrorResponse{Error: "This page can have no link for people outside Marmot", Code: "no_link", Refused: refused})
	case is(datapage.ErrLinksOff):
		respond(w, http.StatusForbidden, "links_off", "Links for people outside Marmot are off. An administrator can allow them", "")
	case is(datapage.ErrLinkDays):
		respond(w, http.StatusBadRequest, "invalid", "A link lasts 7 or 30 days", "")
	case is(datapage.ErrUnreadable):
		log.Error().Err(err).Str("path", r.URL.Path).Msg("A page cannot be read")
		respond(w, http.StatusConflict, "unreadable", "This page was kept with an encryption key the server no longer has", "")
	case is(datapage.ErrUnit):
		respond(w, http.StatusBadRequest, "not_a_unit", "A unit is a currency code such as EUR or USD, or a short measure such as kg", "")
	case is(datapage.ErrLogo):
		respond(w, http.StatusBadRequest, "not_a_logo", "A logo is a PNG, JPEG, WebP or GIF at least 32 pixels wide or high, and no larger than 6 million pixels", "")
	case is(datapage.ErrBrand):
		respond(w, http.StatusBadRequest, "not_a_brand", common.Sentence(err.Error()), "")
	case is(datapage.ErrInvalid):
		respond(w, http.StatusBadRequest, "invalid", common.Sentence(err.Error()), "")
	case is(datapage.ErrChanged):
		respond(w, http.StatusConflict, "changed", "The page changed since it was opened. Load it again", "")
	case is(datapage.ErrBusy):
		respond(w, http.StatusConflict, "busy", "The page is being refreshed already", "")
	case is(datapage.ErrNothingToUndo):
		respond(w, http.StatusConflict, "nothing_to_undo", "There is nothing to undo", "")
	case is(datapage.ErrTooOften):
		respond(w, http.StatusTooManyRequests, "too_often", "Pages can be refreshed 10 times an hour. Try again in a few minutes", "")
	case is(datapage.ErrSearchBusy):
		respond(w, http.StatusTooManyRequests, "crowded", "You searched for people too often. Try again in a minute", "")
	case is(datapage.ErrCrowded):
		w.Header().Set("Retry-After", "5")
		respond(w, http.StatusServiceUnavailable, "crowded", "Marmot is busy. Try again in a moment", "")
	case is(datapage.ErrTooManyPages):
		respond(w, http.StatusConflict, "too_many", "You have 50 pages, which is the most one person can keep. Delete one first", "")
	case is(datapage.ErrTooMuchStored):
		respond(w, http.StatusConflict, "too_much", "Your pages hold as much data as one person can keep. Delete one first", "")
	case is(datapage.ErrInstanceFull):
		respond(w, http.StatusConflict, "full", "There is no room for more pages on this server", "")
	case is(datapage.ErrTooBig):
		respond(w, http.StatusConflict, "row_too_big", "One row of the result is too large for a page", "")
	case is(assistant.ErrNoResults):
		respond(w, http.StatusConflict, "no_results", "This answer has no figures or rows to make a page from", "")
	case is(assistant.ErrStatementCut):
		respond(w, http.StatusConflict, "query_too_long", "One of the queries behind this answer is too long to run again", "")
	case is(dataquery.ErrDenied):
		respond(w, http.StatusForbidden, "not_allowed", "You may no longer read "+source, source)
	case is(dataquery.ErrSourceNotFound):
		respond(w, http.StatusConflict, "source_gone", source+" is no longer connected to Marmot", source)
	case failed != nil:
		respond(w, http.StatusBadGateway, "source_failed", source+" could not answer. It may be down for a moment, or its tables have changed", source)
	default:
		log.Error().Err(err).Str("path", r.URL.Path).Msg("A request for a page failed")
		respond(w, http.StatusInternalServerError, "failed", "Something went wrong with the page", "")
	}
}
