// Package assistant serves Marmot, the assistant, to the person signed in: their conversations, a turn streamed as server-sent events, and their decisions on the changes it asks for.
package assistant

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	core "github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/pkg/config"
)

const maxBodyBytes = 64 << 10

// heartbeat keeps a quiet stream open through proxies that close idle connections, while the model thinks or a tool runs.
const heartbeat = 15 * time.Second

// Handler serves the assistant. Every route needs assistant:use and a person's own web sign-in: the assistant acts with that sign-in, so an API key, a service account or a token issued to another app cannot drive it.
type Handler struct {
	service     *core.Service
	userService user.Service
	authService auth.Service
	config      *config.Config
	now         func() time.Time
}

// NewHandler returns a Handler.
func NewHandler(service *core.Service, userService user.Service, authService auth.Service, cfg *config.Config) *Handler {
	return &Handler{service: service, userService: userService, authService: authService, config: cfg, now: time.Now}
}

// ErrorResponse is a refusal the panel acts on by its code.
type ErrorResponse struct {
	Error string `json:"error"`
	// Code is no_model, no_default, secret_refused, context_too_small, busy, limit_reached, rate_limited, reauth_required, action_closed, undo_closed, undo_changed, undo_failed, not_found, invalid, unavailable or own_sign_in_required. Deciding or undoing a change through a plugin's tool can also answer with any code /api/v1/actions does, such as plan_changed, plan_again or confirm_name.
	Code string `json:"code"`
} // @name AssistantErrorResponse

// SendRequest is a message to the assistant.
type SendRequest struct {
	// ConversationID continues a conversation; empty starts one.
	ConversationID string            `json:"conversation_id,omitempty"`
	Text           string            `json:"text"`
	Page           *core.PageContext `json:"page,omitempty"`
	// TimeZone is the browser's IANA time zone, such as Europe/London, which a time of day in the message is read in. Left out or unknown, times are UTC.
	TimeZone string `json:"time_zone,omitempty"`
} // @name AssistantSendRequest

// DecisionRequest is what the card showed the person who decides, for a change through a plugin's tool. It may be left out for any other change.
type DecisionRequest struct {
	// Version is the version of the change as it was shown, details.version, without which one through a plugin's tool is not approved.
	Version string `json:"version,omitempty"`
	// Typed is the target's name as they typed it, where the change asks for that.
	Typed string `json:"typed,omitempty"`
	// Reason is why they approve it, needed when details.can.approve needs reason.
	Reason string `json:"reason,omitempty"`
	// DontAskAgain also lets Marmot make this kind of change to this target by itself for 30 days. Send it only when details.can.dont_ask_again allows it.
	DontAskAgain bool `json:"dont_ask_again,omitempty"`
} // @name AssistantDecisionRequest

// RenameRequest retitles a conversation.
type RenameRequest struct {
	Title string `json:"title"`
} // @name AssistantRenameRequest

// ConversationList is a page of the person's conversations.
type ConversationList struct {
	Conversations []*core.Conversation `json:"conversations"`
	Total         int                  `json:"total"`
} // @name AssistantConversationList

type mw = func(http.HandlerFunc) http.HandlerFunc

// Routes returns the assistant's routes.
func (h *Handler) Routes() []common.Route {
	gates := []mw{common.WithAuth(h.userService, h.authService, h.config), common.RequirePermission(h.userService, "assistant", "use"), h.ownSignIn}
	route := func(method, path string, fn http.HandlerFunc) common.Route {
		return common.Route{Path: path, Method: method, Handler: fn, Middleware: gates}
	}
	manage := []mw{common.WithAuth(h.userService, h.authService, h.config), common.RequirePermission(h.userService, "assistant", "manage")}
	return []common.Route{
		route(http.MethodGet, "/api/v1/assistant/status", h.status),
		route(http.MethodGet, "/api/v1/assistant/conversations", h.list),
		route(http.MethodDelete, "/api/v1/assistant/conversations", h.removeAll),
		route(http.MethodGet, "/api/v1/assistant/conversations/{id}", h.get),
		route(http.MethodPatch, "/api/v1/assistant/conversations/{id}", h.rename),
		route(http.MethodDelete, "/api/v1/assistant/conversations/{id}", h.remove),
		route(http.MethodPost, "/api/v1/assistant/messages", h.send),
		route(http.MethodPost, "/api/v1/assistant/actions/{id}/approve", h.approve),
		route(http.MethodPost, "/api/v1/assistant/actions/{id}/reject", h.reject),
		route(http.MethodPost, "/api/v1/assistant/actions/{id}/undo", h.undo),
		{Path: "/api/v1/assistant/settings", Method: http.MethodGet, Handler: h.getSettings, Middleware: manage},
		{Path: "/api/v1/assistant/settings", Method: http.MethodPut, Handler: h.putSettings, Middleware: manage},
	}
}

// ownSignIn admits only a person's own web session, never the assistant itself: that sign-in is what every call of the turn is made with.
func (h *Handler) ownSignIn(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := h.caller(r); !ok {
			respondError(w, http.StatusForbidden, "own_sign_in_required", "Marmot can only be used from your own sign-in to Marmot")
			return
		}
		next(w, r)
	}
}

// caller is the person a request is from, with the sign-in it carried.
func (h *Handler) caller(r *http.Request) (core.Caller, bool) {
	if origin.IsAssistant(r.Context()) {
		return core.Caller{}, false
	}
	p, ok := common.PrincipalFromContext(r.Context())
	if !ok || p == nil || p.Type() != auth.PrincipalTypeUser || p.AsUser() == nil {
		return core.Caller{}, false
	}
	cred, ok := common.CredentialFromContext(r.Context())
	if !ok || cred.Type != auth.CredentialSession {
		return core.Caller{}, false
	}
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	token = strings.TrimSpace(token)
	if !ok || token == "" {
		return core.Caller{}, false
	}
	u := p.AsUser()
	claims, err := h.authService.ValidateToken(r.Context(), token)
	if err != nil || claims.Subject != u.ID || claims.ClientID != "" || claims.GrantID != "" {
		return core.Caller{}, false
	}
	signedInAt := claims.SignInTime()
	return core.Caller{
		UserID:           u.ID,
		Username:         u.Username,
		Name:             u.Name,
		Locale:           locale(r.Header.Get("Accept-Language")),
		Token:            token,
		SignedInRecently: auth.SignedInRecently(signedInAt, h.now()),
		AuthenticatedAt:  signedInAt,
		Principal:        p,
		Credential:       cred,
		Via:              core.Via{Surface: core.SurfaceWeb},
	}, true
}

// locale is the first language the browser asks for.
func locale(header string) string {
	first, _, _ := strings.Cut(header, ",")
	first, _, _ = strings.Cut(first, ";")
	first = strings.TrimSpace(first)
	if len(first) > 20 {
		return ""
	}
	return first
}

// @Summary Marmot's status
// @Description Whether the assistant can answer, on which model, and how much of the instance's limit is used. With no language model connected, available is false and reason is no_model. With several connected and none chosen for chat, reason is no_default.
// @Tags assistant
// @Produce json
// @Security BearerAuth
// @Success 200 {object} core.Status
// @Failure 403 {object} ErrorResponse
// @ID getAssistantStatus
// @Router /api/v1/assistant/status [get]
func (h *Handler) status(w http.ResponseWriter, r *http.Request) {
	st, err := h.service.Status(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, st)
}

// @Summary List your conversations with Marmot
// @Tags assistant
// @Produce json
// @Security BearerAuth
// @Param limit query int false "At most this many, up to 100"
// @Param offset query int false "Skip this many"
// @Success 200 {object} ConversationList
// @Failure 403 {object} ErrorResponse
// @ID listAssistantConversations
// @Router /api/v1/assistant/conversations [get]
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	c, _ := h.caller(r)
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))   //nolint:errcheck // a bad number reads as the default
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset")) //nolint:errcheck // a bad number reads as zero
	list, total, err := h.service.Conversations(r.Context(), c.UserID, limit, offset)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, ConversationList{Conversations: list, Total: total})
}

// @Summary Read one of your conversations with Marmot
// @Tags assistant
// @Produce json
// @Security BearerAuth
// @Param id path string true "Conversation ID"
// @Success 200 {object} core.ConversationDetail
// @Failure 404 {object} ErrorResponse
// @ID getAssistantConversation
// @Router /api/v1/assistant/conversations/{id} [get]
func (h *Handler) get(w http.ResponseWriter, r *http.Request) {
	c, _ := h.caller(r)
	d, err := h.service.View(r.Context(), c, r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, d)
}

// @Summary Rename one of your conversations with Marmot
// @Tags assistant
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param id path string true "Conversation ID"
// @Param body body RenameRequest true "The new title"
// @Success 204
// @Failure 400 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @ID renameAssistantConversation
// @Router /api/v1/assistant/conversations/{id} [patch]
func (h *Handler) rename(w http.ResponseWriter, r *http.Request) {
	c, _ := h.caller(r)
	var req RenameRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid", "Invalid request body")
		return
	}
	if err := h.service.Rename(r.Context(), c.UserID, r.PathValue("id"), req.Title); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// @Summary Delete one of your conversations with Marmot
// @Description The record of what Marmot did in it is kept.
// @Tags assistant
// @Security BearerAuth
// @Param id path string true "Conversation ID"
// @Success 204
// @Failure 404 {object} ErrorResponse
// @ID deleteAssistantConversation
// @Router /api/v1/assistant/conversations/{id} [delete]
func (h *Handler) remove(w http.ResponseWriter, r *http.Request) {
	c, _ := h.caller(r)
	if err := h.service.Delete(r.Context(), c.UserID, r.PathValue("id")); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ClearResult says how many conversations were deleted.
type ClearResult struct {
	Deleted int64 `json:"deleted"`
} // @name AssistantClearResult

// @Summary Delete all your conversations with Marmot
// @Description Deletes every one of your conversations, except one Marmot is answering in at that moment. The record of what Marmot did in them is kept.
// @Tags assistant
// @Produce json
// @Security BearerAuth
// @Success 200 {object} ClearResult
// @Failure 403 {object} ErrorResponse
// @ID deleteAllAssistantConversations
// @Router /api/v1/assistant/conversations [delete]
func (h *Handler) removeAll(w http.ResponseWriter, r *http.Request) {
	c, _ := h.caller(r)
	n, err := h.service.DeleteAll(r.Context(), c.UserID)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, ClearResult{Deleted: n})
}

// @Summary Marmot's settings
// @Description How long conversations with Marmot are kept. Needs assistant:manage.
// @Tags assistant
// @Produce json
// @Security BearerAuth
// @Success 200 {object} core.Settings
// @Failure 403 {object} ErrorResponse
// @ID getAssistantSettings
// @Router /api/v1/assistant/settings [get]
func (h *Handler) getSettings(w http.ResponseWriter, r *http.Request) {
	st, err := h.service.Settings(r.Context())
	if err != nil {
		h.fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, st)
}

// @Summary Change Marmot's settings
// @Description Sets how many days a conversation is kept after it was last written in, from 1 to 365. Needs assistant:manage.
// @Tags assistant
// @Accept json
// @Produce json
// @Security BearerAuth
// @Param body body core.Settings true "The settings"
// @Success 200 {object} core.Settings
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @ID putAssistantSettings
// @Router /api/v1/assistant/settings [put]
func (h *Handler) putSettings(w http.ResponseWriter, r *http.Request) {
	var req core.Settings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid", "Invalid request body")
		return
	}
	by := ""
	if u, ok := common.GetAuthenticatedUser(r.Context()); ok {
		by = u.ID
	}
	st, err := h.service.SaveSettings(r.Context(), req, by)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, st)
}

// @Summary Ask Marmot
// @Description Sends a message, starting a conversation when none is named, and streams Marmot's turn as server-sent events: conversation, message, turn (its id, model and connection), text, retract (drop the text streamed so far: it was written beside a lookup and is not part of the reply), action and done, or error. A message that looks like it holds a credential is sent like any other, and its body then has credential set, for the client to say so. A message that is refused is answered with an error instead and is not stored: no_model when no language model is connected, no_default when some are but none is chosen for chat, context_too_small when the model's context window cannot hold the assistant's instructions.
// @Tags assistant
// @Accept json
// @Produce text/event-stream
// @Security BearerAuth
// @Param body body SendRequest true "The message"
// @Success 200 {string} string "An event stream"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 429 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @ID sendAssistantMessage
// @Router /api/v1/assistant/messages [post]
func (h *Handler) send(w http.ResponseWriter, r *http.Request) {
	c, _ := h.caller(r)
	var req SendRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&req); err != nil {
		respondError(w, http.StatusBadRequest, "invalid", "Invalid request body")
		return
	}
	s := newStream(w)
	defer s.close()
	if _, err := time.LoadLocation(req.TimeZone); err == nil {
		c.TimeZone = req.TimeZone
	}
	if err := answered(r, func() error { return h.service.Send(r.Context(), c, req.ConversationID, req.Text, req.Page, s) }); err != nil {
		s.fail(w, r, h, err)
	}
}

// @Summary Approve a change Marmot asked for
// @Description Runs the change exactly as it was shown, as you, and streams the rest of Marmot's turn. A removal needs a recent sign-in. A change through a plugin's tool needs the version that was shown, and when it takes someone else's approval too, it waits for theirs and Marmot goes on without it.
// @Tags assistant
// @Accept json
// @Produce text/event-stream
// @Security BearerAuth
// @Param id path string true "Action ID"
// @Param body body DecisionRequest false "What was shown, for a change through a plugin's tool"
// @Success 200 {string} string "An event stream"
// @Failure 400 {object} ErrorResponse
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @Failure 422 {object} ErrorResponse
// @Failure 503 {object} ErrorResponse
// @ID approveAssistantAction
// @Router /api/v1/assistant/actions/{id}/approve [post]
func (h *Handler) approve(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, true)
}

// @Summary Decline a change Marmot asked for
// @Tags assistant
// @Produce text/event-stream
// @Security BearerAuth
// @Param id path string true "Action ID"
// @Success 200 {string} string "An event stream"
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @ID rejectAssistantAction
// @Router /api/v1/assistant/actions/{id}/reject [post]
func (h *Handler) reject(w http.ResponseWriter, r *http.Request) {
	h.decide(w, r, false)
}

// answered runs a turn. One that panics ends with an error, so that the panel hears of it even when part of the answer is out.
func answered(r *http.Request, turn func() error) error {
	return fault.Try(fault.About{"route": r.Pattern}, "Answering in the console failed", turn)
}

func (h *Handler) decide(w http.ResponseWriter, r *http.Request, approve bool) {
	c, _ := h.caller(r)
	var req DecisionRequest
	if approve {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			respondError(w, http.StatusBadRequest, "invalid", "Invalid request body")
			return
		}
	}
	s := newStream(w)
	defer s.close()
	decision := core.Decision{Approve: approve, Version: req.Version, Typed: req.Typed, Reason: req.Reason, DontAskAgain: req.DontAskAgain}
	if err := answered(r, func() error { return h.service.DecideOn(r.Context(), c, r.PathValue("id"), decision, s) }); err != nil {
		s.fail(w, r, h, err)
	}
}

// @Summary Undo a change Marmot made
// @Description Puts back a change you approved, by the one request that reverses it, as you. Only a change that offers an undo, within an hour of running and once. It is refused with the code undo_changed, and can be tried again, when what the change wrote has been changed since. Undoing it with a removal needs a recent sign-in. Undoing a change through a plugin's tool is a change of its own that may wait for approval too: it is added to the conversation as a card, so read the conversation again.
// @Tags assistant
// @Produce json
// @Security BearerAuth
// @Param id path string true "Action ID"
// @Success 200 {object} core.Action
// @Failure 403 {object} ErrorResponse
// @Failure 404 {object} ErrorResponse
// @Failure 409 {object} ErrorResponse
// @ID undoAssistantAction
// @Router /api/v1/assistant/actions/{id}/undo [post]
func (h *Handler) undo(w http.ResponseWriter, r *http.Request) {
	c, _ := h.caller(r)
	a, err := h.service.Undo(r.Context(), c, r.PathValue("id"))
	if err != nil {
		h.fail(w, r, err)
		return
	}
	common.RespondJSON(w, http.StatusOK, a)
}

// fail answers an error with its status and code.
func (h *Handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	status, code, msg := classify(err)
	if status >= 500 {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("Assistant request failed")
	}
	respondError(w, status, code, msg)
}

func classify(err error) (int, string, string) {
	var refusal *core.Refusal
	if errors.As(err, &refusal) {
		return refusal.Status, refusal.Code, refusal.Message
	}
	switch {
	case errors.Is(err, core.ErrNoModel):
		return http.StatusConflict, "no_model", "Marmot cannot answer yet: no language model is connected"
	case errors.Is(err, core.ErrNoDefault):
		return http.StatusConflict, "no_default", "Marmot cannot answer yet: no language model is chosen for chat"
	case errors.Is(err, core.ErrSecretRefused):
		return http.StatusUnprocessableEntity, "secret_refused", "That looks like it holds a password, key or token, so it was not saved. Take it out and try again."
	case errors.Is(err, core.ErrContextTooSmall):
		return http.StatusConflict, "context_too_small", err.Error()
	case errors.Is(err, core.ErrNotFound):
		return http.StatusNotFound, "not_found", "Not found"
	case errors.Is(err, core.ErrBusy):
		return http.StatusConflict, "busy", err.Error()
	case errors.Is(err, core.ErrActionClosed):
		return http.StatusConflict, "action_closed", err.Error()
	case errors.Is(err, core.ErrUndoClosed):
		return http.StatusConflict, "undo_closed", err.Error()
	case errors.Is(err, core.ErrUndoChanged):
		return http.StatusConflict, "undo_changed", "This has been changed since, so it was not undone."
	case errors.Is(err, core.ErrUndoFailed):
		return http.StatusConflict, "undo_failed", err.Error()
	case errors.Is(err, core.ErrLimitExceeded):
		return http.StatusTooManyRequests, "limit_reached", err.Error()
	case errors.Is(err, core.ErrRateLimited):
		return http.StatusTooManyRequests, "rate_limited", err.Error()
	case errors.Is(err, core.ErrReauthRequired):
		return http.StatusForbidden, "reauth_required", err.Error()
	case errors.Is(err, core.ErrInvalid):
		return http.StatusBadRequest, "invalid", err.Error()
	case errors.Is(err, core.ErrUnavailable):
		return http.StatusServiceUnavailable, "unavailable", err.Error()
	}
	return http.StatusInternalServerError, "failed", "Marmot could not answer"
}

func respondError(w http.ResponseWriter, status int, code, msg string) {
	common.RespondJSON(w, status, ErrorResponse{Error: msg, Code: code})
}

// stream writes a turn's events as server-sent events. Nothing is written until the first event, so an error before the turn starts is an ordinary JSON response with its status.
type stream struct {
	mu      sync.Mutex
	w       http.ResponseWriter
	rc      *http.ResponseController
	started bool
	closed  bool
	stop    chan struct{}
}

func newStream(w http.ResponseWriter) *stream {
	return &stream{w: w, rc: http.NewResponseController(w), stop: make(chan struct{})}
}

func (s *stream) start() {
	if s.started {
		return
	}
	s.started = true
	h := s.w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Accel-Buffering", "no")
	s.w.WriteHeader(http.StatusOK)
	go func() {
		t := time.NewTicker(heartbeat)
		defer t.Stop()
		for {
			select {
			case <-s.stop:
				return
			case <-t.C:
				s.ping()
			}
		}
	}()
}

func (s *stream) ping() {
	defer fault.Caught(nil, "Keeping an answer's connection open failed")
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		_, _ = fmt.Fprint(s.w, ": ping\n\n")
		_ = s.rc.Flush() //nolint:errcheck // a closed connection ends the turn through its context
	}
}

// Event implements core.Sink.
func (s *stream) Event(name string, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		log.Error().Err(err).Str("event", name).Msg("Could not write an assistant event")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.start()
	_, _ = fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", name, raw)
	_ = s.rc.Flush() //nolint:errcheck // a closed connection ends the turn through its context
}

// fail reports err: as a JSON error before the stream started, as an error event after.
func (s *stream) fail(w http.ResponseWriter, r *http.Request, h *Handler, err error) {
	s.mu.Lock()
	started := s.started
	s.mu.Unlock()
	if !started {
		h.fail(w, r, err)
		return
	}
	status, code, msg := classify(err)
	if status >= 500 {
		log.Error().Err(err).Str("path", r.URL.Path).Msg("Assistant turn failed")
	}
	s.Event("error", ErrorResponse{Error: msg, Code: code})
}

func (s *stream) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.stop)
	}
}
