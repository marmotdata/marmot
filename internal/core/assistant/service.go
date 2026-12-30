// Package assistant is Marmot, the assistant each person can ask from any page. It answers questions and does things in Marmot for its person, acting only as them: every read and every change is a call to Marmot's own API with their sign-in, through the same checks as their browser, and every change waits for them to approve it.
//
// A turn lives only as long as the person's request. The sign-in it acts with is that request's, used for that request and never stored, so the assistant never acts when its person is not there.
package assistant

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
	"math"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/background"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/learned"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/marmotdocs"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/ratelimit"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/settings"
	"github.com/marmotdata/marmot/internal/core/sqlguard"
)

// Errors a caller tells apart.
var (
	ErrNotFound       = errors.New("not found")
	ErrBusy           = errors.New("Marmot is still answering in this conversation")
	ErrLimitExceeded  = errors.New("the assistant's limit for this instance has been reached")
	ErrRateLimited    = errors.New("too many messages: wait a moment")
	ErrReauthRequired = errors.New("confirm it's you to approve a removal")
	ErrActionClosed   = errors.New("this change was already decided or has expired")
	ErrUndoClosed     = errors.New("this change can no longer be undone")
	ErrUndoFailed     = errors.New("the change could not be undone")
	ErrUndoChanged    = errors.New("this has been changed since, so it was not undone")
	ErrInvalid        = errors.New("invalid request")
	ErrUnavailable    = errors.New("the assistant is not available")
	// ErrNoModel means no language model is connected, so nothing was sent or stored.
	ErrNoModel = errors.New("no language model is connected")
	// ErrNoDefault means language models are connected but none is chosen for chat, so nothing was sent or stored.
	ErrNoDefault = errors.New("no language model is chosen for chat")
	// ErrSecretRefused means a title looks like it holds a credential, so it was not stored.
	ErrSecretRefused = errors.New("that looks like it holds a password, key or token, so it was not saved: take it out and try again")
	// ErrContextTooSmall means the connected model's context window cannot hold the assistant's instructions and tools. The error that matches it says what to change.
	ErrContextTooSmall = errors.New("the connected model's context window is too small for the assistant")
)

// Defaults for Config's zero values.
const (
	DefaultMaxSteps       = 25
	DefaultMaxTurnTokens  = 400_000
	DefaultMaxToolCalls   = 20
	DefaultTurnTimeout    = 5 * time.Minute
	DefaultActionTTL      = 15 * time.Minute
	maxMessageRunes       = 8000
	maxResultRunes        = 16000
	maxTitleRunes         = 80
	personBurst           = 10
	personPerMinute       = 6
	maxConversationsLimit = 100
	executeTimeout        = time.Minute
	// maxDocsHits is how many pages search_docs returns.
	maxDocsHits = 8
	// maxDocsPageRunes bounds one docs page in the context; the longest pages are references, read well enough from their start.
	maxDocsPageRunes = 12000
)

// PlanLimits caps the instance's use of the assistant. Zero is unlimited.
type PlanLimits struct {
	TurnsPerDay    int64
	TokensPerMonth int64
}

// Config configures the assistant.
type Config struct {
	MaxSteps      int
	MaxTurnTokens int64
	// MaxToolCalls bounds the lookups and changes one answer makes. Offering a page or showing rows does not count.
	MaxToolCalls int
	TurnTimeout  time.Duration
	ActionTTL    time.Duration
	Plan         PlanLimits
	// BaseURL is the address people reach this Marmot at, server.root_url, which answers give in place of the documentation's placeholders
	BaseURL string
	// DocsEdition is which edition of Marmot's documentation answers come from first where two cover the same thing: DocsSelfHosted, the default, or DocsCloud.
	DocsEdition string
}

// Editions of Marmot the documentation covers.
const (
	DocsSelfHosted = ""
	DocsCloud      = "cloud"
)

// Caller is the person a turn acts for. Token is the sign-in their request carried, used for this request's calls only.
type Caller struct {
	UserID   string
	Username string
	Name     string
	Locale   string
	// TimeZone is the IANA time zone their browser gave with a message. Empty when it gave none, and on every other request.
	TimeZone string
	Token    string
	// SignedInRecently is whether that sign-in is recent enough to approve a removal.
	SignedInRecently bool
	// AuthenticatedAt is when they signed in, for ExtraTools that ask how recent that is themselves.
	AuthenticatedAt time.Time
	// Principal and Credential are what their request authenticated as, for ExtraTools with permissions and sign-in checks of their own.
	Principal  auth.Principal
	Credential auth.Credential
	// OwnToken is set for a turn held to a channel's team, whose Token is too: it is the person's own, and only tells whether they may make a change, which they alone then approve. Nothing is read with it.
	OwnToken string
	// Via is where the turn came from and who else reads its answer.
	Via Via
	// ConversationID is the conversation ExtraTools are asked about. The assistant sets it on what it passes them, and reads it from nobody.
	ConversationID string
	// Holds is what the conversation holds when one of ExtraTools' tools is called, which is what the model wrote its input from. The assistant sets it.
	Holds sensitivity.Held
}

// SurfaceWeb is the surface of a turn from Marmot's own pages. A chat platform's is its provider's name, such as slack.
const SurfaceWeb = "web"

// Via says where a turn came from.
type Via struct {
	// Surface is SurfaceWeb or a chat platform's name. Empty means it was not said, which is read as the web.
	Surface string
	// AudienceTeamID is the team whose members read the answer, for a turn asked in a channel, and empty when only the person asking does. It only says so: what the turn may read is up to Caller.Principal and Caller.Token, which must be narrowed to that team already.
	AudienceTeamID string
	// Direct is set by a chat platform for a direct message, which only the person asking reads. Unset means it is not one or that nobody said.
	Direct bool
}

type surfaceKey struct{}

// from marks ctx with where c's request came from, for the record of what is done under it.
func from(ctx context.Context, c Caller) context.Context {
	if c.Via.Surface == "" {
		return ctx
	}
	return context.WithValue(ctx, surfaceKey{}, c.Via.Surface)
}

// Sink receives a turn's events as they happen, to stream to the person.
type Sink interface {
	Event(name string, data any)
}

// Service holds conversations and runs their turns.
type Service struct {
	store   *store
	models  Models
	cfg     Config
	limiter *ratelimit.Limiter
	now     func() time.Time
	// settings keeps what an administrator chose, such as how long conversations are kept; nil uses the defaults.
	settings settings.Store
	sweeper  *background.SingletonTask
	closer   *background.SingletonTask
	// readBack signs in as a person to see what a change of theirs left, see WithReadBack.
	readBack func(ctx context.Context, userID string) (string, error)
	// refusal hears of data a model was refused, see WithRefusals.
	refusal func(ctx context.Context, d modelconn.Decision)
	// docs is Marmot's own documentation, bundled into the binary; nil when it could not be read, and then the docs tools say so.
	docs *marmotdocs.Docs
	// catalogue is what SetCatalog gave.
	catalogue sensitivity.Lookup
	// address is the instance's own address, from Config.BaseURL; empty when it is not known.
	address string
	// extras are tools from beside Marmot's API; nil offers none.
	extras ExtraTools
	// sources is what a connection is prepared from; nil leaves prepare_connection out.
	sources *Sources

	mu sync.RWMutex
	// queries is where what a query read is looked up; nil leaves every result untraced.
	queries QueryLog
	api     http.Handler
	// access runs the checks of the server's routes and nothing behind them
	access http.Handler
	// chatApprovals is whether the instance lets changes be approved from chat; nil lets none be.
	chatApprovals func(ctx context.Context) (bool, error)
}

// New returns the assistant, which asks models for the model of each turn and says so when there is none. The API it calls is set later with SetAPI, once the server's routes exist.
func New(db *pgxpool.Pool, models Models, cfg Config) *Service {
	if cfg.MaxSteps <= 0 {
		cfg.MaxSteps = DefaultMaxSteps
	}
	if cfg.MaxTurnTokens <= 0 {
		cfg.MaxTurnTokens = DefaultMaxTurnTokens
	}
	if cfg.MaxToolCalls <= 0 {
		cfg.MaxToolCalls = DefaultMaxToolCalls
	}
	if cfg.TurnTimeout <= 0 {
		cfg.TurnTimeout = DefaultTurnTimeout
	}
	if cfg.ActionTTL <= 0 {
		cfg.ActionTTL = DefaultActionTTL
	}
	docs, err := marmotdocs.Bundled()
	if err != nil {
		log.Error().Err(err).Msg("Marmot's documentation could not be read: the assistant answers without it")
		docs = nil
	}
	return &Service{
		store:   &store{db: db},
		models:  models,
		cfg:     cfg,
		limiter: ratelimit.New(personBurst, personPerMinute),
		now:     time.Now,
		docs:    docs,
		address: instanceAddress(cfg.BaseURL),
	}
}

// SetAPI gives the assistant the server's handler, which every call it makes goes through.
func (s *Service) SetAPI(h http.Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.api = h
}

// SetAccess gives the assistant a handler with the server's routes and their checks but nothing behind them, which answers whether a person may make a call. A change they may not make is never put to them. It is a handler of its own so that asking can never make the change.
func (s *Service) SetAccess(h http.Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.access = h
}

func (s *Service) transport(c Caller) *transport {
	s.mu.RLock()
	defer s.mu.RUnlock()
	own := c.OwnToken
	if own == "" {
		own = c.Token
	}
	return &transport{api: s.api, access: s.access, token: c.Token, own: own}
}

// Status is what the person's panel needs to know before they write.
type Status struct {
	// Available is false when no message can be answered, and Reason says why: no_model when no language model is connected, no_default when some are but none is chosen for chat, otherwise unavailable.
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// Model and Connection name the model that answers and the connection it comes from, empty when there is none.
	Model      string `json:"model"`
	Connection string `json:"connection"`
	// ToolResultsHeld is set when the model that answers may not be sent what tools return, and no other takes over, so an answer that needs it stops.
	ToolResultsHeld bool `json:"tool_results_held,omitempty"`
	// ToolResultsFixed is set when Marmot's configuration says which models may be sent that, so nobody can allow it here.
	ToolResultsFixed bool `json:"tool_results_fixed,omitempty"`
	// ToolResultsHeldFrom are the ids of all model connections that may not be sent it, for an agent that runs on one of them.
	ToolResultsHeldFrom []string `json:"tool_results_held_from,omitempty"`
	// AgentsHeld is the model agents run on by default, when it is one of them.
	AgentsHeld *HeldModel `json:"agents_held,omitempty"`
	// Location is where the model that answers runs, as someone declared it, and empty when nobody has.
	Location modelconn.Location `json:"location,omitempty" swaggertype:"string" enums:"local,private,external"`
	// Withheld is set when somebody chose that this model is not sent private data.
	Withheld       bool  `json:"withheld,omitempty"`
	LimitReached   bool  `json:"limit_reached"`
	TurnsPerDay    int64 `json:"turns_per_day,omitempty"`
	TokensPerMonth int64 `json:"tokens_per_month,omitempty"`
	Usage
} // @name AssistantStatus

// HeldModel is a model that may not be sent what tools return.
type HeldModel struct {
	Name string `json:"name"`
	// Location is where it runs, as someone declared it, and empty when nobody has.
	Location modelconn.Location `json:"location,omitempty" swaggertype:"string" enums:"local,private,external"`
	// Withheld is set when somebody chose that this model is not sent private data.
	Withheld bool `json:"withheld,omitempty"`
} // @name AssistantHeldModel

// Status reports whether the assistant can answer, on which model, and the instance's use against its limits.
func (s *Service) Status(ctx context.Context) (*Status, error) {
	u, err := s.store.usage(ctx, s.now())
	if err != nil {
		return nil, err
	}
	st := &Status{LimitReached: s.overLimit(u), TurnsPerDay: s.cfg.Plan.TurnsPerDay, TokensPerMonth: s.cfg.Plan.TokensPerMonth, Usage: u}
	res, err := s.resolve(ctx)
	switch {
	case err == nil:
		st.Available, st.Model, st.Connection, st.Location = true, res.Model.Name(), res.Connection.Name, res.Connection.Location
		st.Withheld = res.Connection.PrivateData == modelconn.PrivateDataWithheld
		st.ToolResultsHeld = !s.models.MayGoOn(ctx, res.Connection.ID, withoutLookup.Classify(ctx, FromTool))
	case errors.Is(err, ErrNoModel):
		st.Reason = ReasonNoModel
	case errors.Is(err, ErrNoDefault):
		st.Reason = ReasonNoDefault
	case errors.Is(err, ErrUnavailable):
		st.Reason = ReasonUnavailable
	default:
		return nil, err
	}
	if s.models == nil {
		return st, nil
	}
	// Agents may have a model where chat has none
	held, err := s.models.WithheldFrom(ctx, withoutLookup.Classify(ctx, FromTool))
	if err != nil {
		log.Warn().Err(err).Msg("Could not read which models may be sent what tools return, so nobody is told before an answer stops")
		return st, nil
	}
	st.ToolResultsFixed, st.ToolResultsHeldFrom = held.Fixed, held.IDs
	if held.Agents != nil {
		st.AgentsHeld = &HeldModel{Name: cmp.Or(held.Agents.Name, held.Agents.Model), Location: held.Agents.Location, Withheld: held.Agents.PrivateData == modelconn.PrivateDataWithheld}
	}
	return st, nil
}

func (s *Service) overLimit(u Usage) bool {
	p := s.cfg.Plan
	return (p.TurnsPerDay > 0 && u.TurnsToday >= p.TurnsPerDay) || (p.TokensPerMonth > 0 && u.TokensThisMonth >= p.TokensPerMonth)
}

// Conversations lists the person's conversations, newest first.
func (s *Service) Conversations(ctx context.Context, userID string, limit, offset int) ([]*Conversation, int, error) {
	if limit <= 0 || limit > maxConversationsLimit {
		limit = 25
	}
	return s.store.listConversations(ctx, userID, limit, max(offset, 0))
}

// ConversationDetail is a conversation with everything shown in it.
type ConversationDetail struct {
	Conversation
	Messages []*Message `json:"messages"`
	Actions  []*Action  `json:"actions"`
} // @name AssistantConversationDetail

// View is Conversation with the actions of ExtraTools as they stand now where they are kept, which someone else may have decided since.
func (s *Service) View(ctx context.Context, c Caller, id string) (*ConversationDetail, error) {
	d, err := s.Conversation(ctx, c.UserID, id)
	if err != nil {
		return nil, err
	}
	states := s.states(ctx, c, d.Actions)
	for _, a := range d.Actions {
		a.follow(states[a.Ref])
	}
	return d, nil
}

// Conversation returns one of the person's conversations in full. Actions whose time ran out read as expired.
func (s *Service) Conversation(ctx context.Context, userID, id string) (*ConversationDetail, error) {
	c, err := s.store.conversation(ctx, userID, id)
	if err != nil {
		return nil, err
	}
	msgs, err := s.store.messages(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	actions, err := s.store.actions(ctx, c.ID)
	if err != nil {
		return nil, err
	}
	now := s.now()
	for _, a := range actions {
		if a.Status == ActionPending && !a.ExpiresAt.After(now) {
			a.Status = ActionExpired
		}
	}
	return &ConversationDetail{Conversation: *c, Messages: msgs, Actions: actions}, nil
}

// Rename retitles one of the person's conversations.
func (s *Service) Rename(ctx context.Context, userID, id, title string) error {
	title = truncate(oneLine(title), maxTitleRunes)
	if title == "" {
		return fmt.Errorf("%w: a title is required", ErrInvalid)
	}
	if llm.CheckNoSecrets(title) != nil {
		return ErrSecretRefused
	}
	return s.store.renameConversation(ctx, userID, id, title)
}

// Delete removes one of the person's conversations. What the assistant did in it stays in the audit log.
func (s *Service) Delete(ctx context.Context, userID, id string) error {
	if err := s.store.deleteConversation(ctx, userID, id); err != nil {
		return err
	}
	s.audit(ctx, userID, "", "", "conversation_deleted", map[string]any{"conversation": id})
	return nil
}

// Send adds the person's message to a conversation, starting one when id is empty, and runs the turn it starts, streaming it to sink. Changes the person has not decided on are dismissed: they wrote instead. Those that Stay go on waiting where they are kept, and the model is told so. A message no model can answer is refused before anything is stored or sent. One that looks like it holds a credential is sent like any other, and marked for the person to be told so.
func (s *Service) Send(ctx context.Context, c Caller, id, text string, page *PageContext, sink Sink) error {
	return s.SendPieces(ctx, c, id, say(text, byPerson), page, sink)
}

// SendPieces is Send for a message that came with text of others, such as from a chat platform. What the person themselves said to Marmot is a Person piece, and only that is their message: it is what they are shown to have asked and what may ask for a tool. Every other piece reaches the model as data beside it, under its own origin.
func (s *Service) SendPieces(ctx context.Context, c Caller, id string, said []modelconn.Piece, page *PageContext, sink Sink) error {
	ctx = from(ctx, c)
	text := strings.TrimSpace(theirs(said))
	if text == "" {
		return fmt.Errorf("%w: write a message", ErrInvalid)
	}
	if utf8.RuneCountInString(text) > maxMessageRunes {
		return fmt.Errorf("%w: a message is at most %d characters", ErrInvalid, maxMessageRunes)
	}
	// Taken out before anything is stored or sent. What is left may still hold a key or a password on its own
	pasted := text
	text = llm.WithoutPasswords(text)
	said = append(beside(said), modelconn.Piece{Text: text, From: byPerson})
	if err := s.admit(ctx, c); err != nil {
		return err
	}
	sess, err := s.open(ctx, c)
	if err != nil {
		return err
	}
	defer sess.cat.close()
	now := s.now()
	if id == "" {
		nonce, err := newSecret()
		if err != nil {
			return err
		}
		conv, err := s.store.createConversation(ctx, c.UserID, truncate(oneLine(llm.RedactMessage(text)), maxTitleRunes), nonce, c.Via.Surface, now)
		if err != nil {
			return err
		}
		id = conv.ID
		sink.Event("conversation", conv)
	}
	state, err := s.store.claim(ctx, c.UserID, id, now, now.Add(s.cfg.TurnTimeout+time.Minute))
	if err != nil {
		if errors.Is(err, errBusy) {
			return ErrBusy
		}
		return err
	}
	defer s.freeIfHeld(ctx, id, state)
	page = page.clean()
	body := map[string]any{"text": text}
	if page != nil && page.shows() {
		body["page"] = map[string]string{"path": page.Path, "title": page.Title}
	}
	credential := text != pasted || llm.MayHoldSecret(text)
	if credential {
		body["credential"] = true
	}
	inThread := page != nil && page.Thread != nil && (page.Thread.Failed || page.Thread.Text != "")
	if page != nil && page.Thread != nil && !page.Thread.Failed {
		t := page.Thread
		body["thread"] = threadRead{Read: t.Read, LeftOut: t.LeftOut, Secrets: t.Secrets, Until: t.Until}
	}
	q := &question{text: text, page: page, credential: credential}
	if m, err := s.store.addMessage(ctx, id, "user", body, now); err == nil {
		q.messageID = m.ID
		sink.Event("message", m)
	}

	// Whatever the model is still owed from its last reply goes first: the results it is waiting on, and for each undecided change, that the person wrote instead of deciding.
	s.ended(ctx, id, state, "")
	var results []modelconn.Result
	undone, undid := s.undoneNote(ctx, id, state)
	staying, stayNote, named := s.stayed(ctx, c, id, state)
	dismissed, cardNote := s.dismissExtras(ctx, c, id, state, now)
	for _, h := range state.held {
		if told, ok := staying[h.ActionID]; ok && h.Pending {
			h.Content, h.IsError, h.From = told.Content, told.IsError, told.From
		} else if told, ok := dismissed[h.ActionID]; ok && h.Pending {
			h.Content, h.IsError, h.From = told.Content, told.IsError, told.From
		} else if h.Pending {
			h.Content, h.IsError, h.From = notDecided, true, label(byMarmot)
		}
		if h.CallID == "" {
			cardNote = append(cardNote, modelconn.Piece{Text: h.Content, From: sensitivity.Origin(h.From)})
			continue
		}
		results = append(results, h.result())
	}
	if err := s.store.closePending(ctx, id, ActionDismissed, now); err != nil {
		log.Warn().Err(err).Str("conversation", id).Msg("Could not dismiss the assistant's undecided changes")
	}
	q.named = slices.Concat(undid, named)
	if page != nil && page.Thread != nil {
		q.named = append(q.named, page.Thread.named(state.nonce))
	}
	var access []modelconn.Piece
	if sess.mayNotQuery {
		access = note(readsOnlyCatalogue)
	}
	turn := modelconn.Turn{Results: results, Text: slices.Concat(undone, stayNote, cardNote, access, userTurn(ctx, state.nonce, c, said, page, now.UTC().Format("Monday 2 January 2006")))}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.TurnTimeout)
	defer cancel()
	// A tool a message plainly asks for gets the message alone, and one in a thread may mean what the thread says
	if !inThread && s.meant(ctx, c, id, state, turn, q, sess, sink) {
		return nil
	}
	return s.run(ctx, c, id, state, turn, q, sess, sink)
}

// beside is what others said of what was said, without anything that looks like a credential.
func beside(said []modelconn.Piece) []modelconn.Piece {
	var out []modelconn.Piece
	for _, p := range said {
		if p.From.Kind != sensitivity.Person && strings.TrimSpace(p.Text) != "" {
			out = append(out, modelconn.Piece{Text: truncate(withoutCredentials(p.Text), maxThread), From: p.From})
		}
	}
	return out
}

// Decide approves or rejects a change the assistant asked for. Approving runs the stored request, once, as the person deciding. When it was the last change its reply waited on, the turn continues and streams to sink.
func (s *Service) Decide(ctx context.Context, c Caller, actionID string, approve bool, sink Sink) error {
	return s.DecideOn(ctx, c, actionID, Decision{Approve: approve}, sink)
}

// DecideOn is Decide with what the card showed the person and what they typed on it, which a change from ExtraTools may need.
func (s *Service) DecideOn(ctx context.Context, c Caller, actionID string, d Decision, sink Sink) error {
	ctx = from(ctx, c)
	a, err := s.store.action(ctx, c.UserID, actionID)
	if err != nil {
		return err
	}
	if c.inChat() {
		if err := s.mayDecideFromChat(ctx, c, a, d); err != nil {
			return err
		}
	}
	if a.Stays {
		return s.decideStaying(ctx, c, a, d, sink)
	}
	approve := d.Approve
	if approve && a.Ref == "" && c.inChat() {
		if err := s.mayMakeFromChat(ctx, a); err != nil {
			return err
		}
	}
	bound := executeTimeout
	if a.Ref != "" {
		bound = extraTimeout
	}
	now := s.now()
	if a.Status != ActionPending || !a.ExpiresAt.After(now) {
		return ErrActionClosed
	}
	if approve && a.Destructive && !c.SignedInRecently {
		return ErrReauthRequired
	}
	if approve {
		if err := s.admit(ctx, c); err != nil {
			return err
		}
	}
	state, err := s.store.claim(ctx, c.UserID, a.ConversationID, now, now.Add(bound+s.cfg.TurnTimeout+time.Minute))
	if err != nil {
		if errors.Is(err, errBusy) {
			return ErrBusy
		}
		return err
	}
	defer s.freeIfHeld(ctx, a.ConversationID, state)
	status := ActionRejected
	if approve {
		status = ActionRunning
	}
	ok, err := s.store.decide(ctx, a.ID, status, now)
	if err != nil || !ok {
		s.releaseQuietly(ctx, a.ConversationID, state)
		if err != nil {
			return err
		}
		return ErrActionClosed
	}
	// The panel offers Undo from when the change was decided, so the card it is sent carries that too
	a.DecidedAt = &now

	var content string
	contentFrom, isErr := byMarmot, false
	if a.Ref != "" {
		content, contentFrom, isErr, err = s.decideExtra(ctx, c, a, d, state.nonce)
		if err != nil {
			// Nothing was decided where the action is kept, so its card stays open
			if rerr := s.store.reopen(context.WithoutCancel(ctx), a.ID); rerr != nil {
				log.Warn().Err(rerr).Str("action", a.ID).Msg("Could not reopen an undecided change")
			}
			s.releaseQuietly(context.WithoutCancel(ctx), a.ConversationID, state)
			return err
		}
	}
	switch {
	case approve && a.Ref != "":
	case approve:
		s.audit(ctx, c.UserID, a.ConversationID, a.ID, "action_approved", map[string]any{"operation": a.Operation, "digest": a.digest})
		by := c
		if d.By != nil {
			by = *d.By
		}
		content, contentFrom, isErr = s.execute(ctx, by, a, state.nonce)
		if d.By != nil {
			content, contentFrom = madeApart(a), byMarmot
		}
	default:
		s.audit(ctx, c.UserID, a.ConversationID, a.ID, "action_rejected", map[string]any{"operation": a.Operation})
		if content == "" {
			a.Status = ActionRejected
			content, contentFrom, isErr = declined, byMarmot, true
		}
	}
	return s.carryOn(ctx, c, a, state, content, contentFrom, isErr, approve, sink)
}

// declined is what the model hears of a change the person turned down.
const declined = "The person declined this change. It was not made. Do not ask for it again unless they do."

// carryOn shows the person how a change they decided on ended and hands the model what it was owed for it, content, which continues the turn once no other change of the same reply waits.
func (s *Service) carryOn(ctx context.Context, c Caller, a *Action, state *claimed, content string, contentFrom sensitivity.Origin, isErr, approve bool, sink Sink) error {
	sink.Event("action", a)

	if !state.waitsOn(a.ID) {
		// The model went on while this waited, so it is owed no result and hears of it in words
		state.held = append(state.held, held{ActionID: a.ID, Content: aboutCard(a, content, state.nonce), IsError: isErr, From: label(together(ctx, titleOrigin(a, state.holds), contentFrom))})
	}
	s.ended(ctx, a.ConversationID, state, a.ID)
	waiting := false
	for i := range state.held {
		h := &state.held[i]
		if h.ActionID == a.ID && h.Pending {
			h.Content, h.IsError, h.From, h.Pending = content, isErr, label(contentFrom), false
			h.Decided = true
		}
		if h.Pending {
			waiting = true
		}
	}
	if waiting {
		if err := s.store.release(ctx, a.ConversationID, state, state.history, state.held, s.now()); err != nil {
			return err
		}
		sink.Event("done", map[string]string{"status": "waiting"})
		return nil
	}
	results := make([]modelconn.Result, 0, len(state.held))
	var said []modelconn.Piece
	for _, h := range state.held {
		if h.CallID == "" {
			said = append(said, modelconn.Piece{Text: h.Content, From: sensitivity.Origin(h.From)})
			continue
		}
		results = append(results, h.result())
		if h.Decided {
			state.decided = append(state.decided, h.CallID)
		}
	}
	if !approve {
		// A rejection stands without a model call of its own. When there is no room for one, the model hears of it with the next message.
		if err := s.admit(ctx, c); err != nil {
			s.releaseQuietly(ctx, a.ConversationID, state)
			sink.Event("done", map[string]string{"status": "done"})
			return nil //nolint:nilerr // the rejection was recorded; only the model's reply waits
		}
	}
	sess, err := s.open(ctx, c)
	if err != nil {
		// The decision stands and what came of it is kept for the model, which hears of it with the next message there is a model to answer
		saveCtx := context.WithoutCancel(ctx)
		s.releaseQuietly(saveCtx, a.ConversationID, state)
		code, detail := errModelFailed, ""
		switch {
		case errors.Is(err, ErrNoModel):
			code = errNoModel
		case errors.Is(err, ErrNoDefault):
			code = errNoDefault
		case errors.Is(err, ErrContextTooSmall):
			code, detail = errContextTooSmall, err.Error()
		}
		s.errorMessage(saveCtx, a.ConversationID, code, sink, detail)
		sink.Event("done", map[string]string{"status": "failed"})
		return nil //nolint:nilerr // the decision was made and recorded; only the model's reply waits
	}
	defer sess.cat.close()
	return s.run(ctx, c, a.ConversationID, state, modelconn.Turn{Results: results, Text: said}, nil, sess, sink)
}

// undoWindow is how long after a change runs it can be undone. Past it, what the undo would put back may well have changed since.
const undoWindow = time.Hour

// Undo puts back a change that ran, by the request stored with it when it was asked for, checked against the allow list again and run as the person undoing it. It runs once; a removal needs a recent sign-in, as approving one does.
func (s *Service) Undo(ctx context.Context, c Caller, actionID string) (*Action, error) {
	ctx = from(ctx, c)
	a, err := s.store.action(ctx, c.UserID, actionID)
	if err != nil {
		return nil, err
	}
	if a.Stays {
		return s.undoStaying(ctx, c, a)
	}
	now := s.now()
	if a.Status != ActionDone || a.Undo == nil || a.UndoneAt != nil || a.DecidedAt == nil || now.Sub(*a.DecidedAt) > undoWindow {
		return nil, ErrUndoClosed
	}
	if a.Ref != "" {
		return s.undoExtra(ctx, c, a, now)
	}
	if c.inChat() {
		return nil, decideInMarmot("a change is only undone there")
	}
	p, err := prepare(apiCall{Operation: a.Undo.Operation, PathParams: a.Undo.PathParams, Query: a.Undo.Query, Body: a.Undo.Body})
	if err != nil || p.op.Effect == EffectRead {
		return nil, ErrUndoClosed
	}
	if p.op.Effect == EffectRemove && !c.SignedInRecently {
		return nil, ErrReauthRequired
	}
	if err := s.admit(ctx, c); err != nil {
		return nil, err
	}
	change, params, err := restore(a)
	if err != nil {
		return nil, ErrUndoClosed
	}
	ok, err := s.store.beginUndo(ctx, a.ID, now)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrUndoClosed
	}
	saveCtx := context.WithoutCancel(ctx)
	runCtx, cancel := context.WithTimeout(saveCtx, executeTimeout)
	defer cancel()
	tr := s.transport(c)
	if stands, known := changeStands(runCtx, tr, change, params); !stands || !known {
		if cerr := s.store.clearUndo(saveCtx, a.ID); cerr != nil {
			log.Warn().Err(cerr).Str("action", a.ID).Msg("Could not clear a refused undo")
		}
		s.audit(runCtx, c.UserID, a.ConversationID, a.ID, "action_undo_refused", map[string]any{"operation": p.op.Name, "changed_since": known})
		if !known {
			return nil, ErrUndoFailed
		}
		return nil, ErrUndoChanged
	}
	res, err := tr.do(runCtx, p.method, p.target, p.body)
	code := 0
	if res != nil {
		code = res.Status
	}
	if err != nil || code >= 500 {
		// It may have been made all the same. What cannot be told now the sweep looks at again
		lookCtx, stop := context.WithTimeout(saveCtx, executeTimeout)
		defer stop()
		switch howUndoEnded(lookCtx, tr, a, a.Undo) {
		case undoMade:
			err, code = nil, http.StatusOK
		case undoUnknown:
			return nil, ErrUndoFailed
		case undoNotMade:
		}
	}
	if err != nil || code >= 400 {
		if cerr := s.store.clearUndo(saveCtx, a.ID); cerr != nil {
			log.Warn().Err(cerr).Str("action", a.ID).Msg("Could not clear a failed undo")
		}
		s.audit(runCtx, c.UserID, a.ConversationID, a.ID, "action_undo_failed", map[string]any{"operation": p.op.Name, "status": code})
		return nil, ErrUndoFailed
	}
	s.audit(runCtx, c.UserID, a.ConversationID, a.ID, "action_undone", map[string]any{"operation": p.op.Name, "method": p.method, "path": p.target, "status": code})
	return s.undone(saveCtx, a), nil
}

// undone is a change whose undo was made. When that cannot be recorded, the sweep of what a killed process left finds it later.
func (s *Service) undone(ctx context.Context, a *Action) *Action {
	now := s.now()
	if err := s.store.endUndo(ctx, a.ID, now); err != nil {
		log.Warn().Err(err).Str("action", a.ID).Msg("Could not record that a change was undone")
	}
	a.UndoneAt = &now
	return a
}

// refreshUndo works out a change's undo again just before the change runs, so undoing it puts back what was there then and not what was there when its card was shown. A change that no longer changes anything, such as a tag someone else has added since, keeps no undo.
func (s *Service) refreshUndo(ctx context.Context, tr *transport, a *Action) {
	if a.Undo == nil {
		return
	}
	a.Undo = nil
	if p, params, err := restore(a); err == nil {
		if _, undo := describeChange(ctx, tr, p, params); undo != nil {
			if _, err := prepare(*undo); err == nil {
				a.Undo = &UndoRequest{Operation: undo.Operation, PathParams: undo.PathParams, Query: undo.Query, Body: undo.Body}
			}
		}
	}
	if err := s.store.setUndo(ctx, a.ID, a.Undo); err != nil {
		log.Warn().Err(err).Str("action", a.ID).Msg("Could not record a change's undo")
		a.Undo = nil
	}
}

// undoneNote tells the model which of its changes the person undid since it last answered, which its history does not show: gpt-oss went on saying a tag was there after its undo.
func (s *Service) undoneNote(ctx context.Context, convID string, state *claimed) (said []modelconn.Piece, named []recap) {
	all, err := s.store.undoneSince(ctx, convID)
	if err != nil {
		log.Warn().Err(err).Str("conversation", convID).Msg("Could not read the assistant's undone changes")
		return nil, nil
	}
	tell := func(why fixedWords, changes []*Action) {
		if len(changes) == 0 {
			return
		}
		lines, plain := make([]string, 0, len(changes)), make([]string, 0, len(changes))
		for _, a := range changes {
			title := a.Summary
			if a.Display != nil && a.Display.DoneTitle != "" {
				title = a.Display.DoneTitle
			}
			lines, plain = append(lines, title), append(plain, unnamed)
		}
		r := recap{text: strings.Join(lines, "\n"), from: titles(ctx, changes, state.holds), plain: strings.Join(plain, "\n")}.wrapped(state.nonce)
		said, named = slices.Concat(said, note(why+"\n"), say(r.text, r.from), note("\n\n")), append(named, r)
	}
	var undone, unknown []*Action
	for _, a := range all {
		if a.UndoUnknown {
			unknown = append(unknown, a)
		} else {
			undone = append(undone, a)
		}
	}
	tell("(Since your last reply the person undid these changes, so they no longer hold:)", undone)
	tell("(Marmot stopped while the person was undoing these changes, so they may or may not hold: look before you speak of them.)", unknown)
	return said, named
}

// admit checks the person's rate and the instance's limits.
func (s *Service) admit(ctx context.Context, c Caller) error {
	if !s.limiter.Allow("person:"+c.UserID, s.now()) {
		return ErrRateLimited
	}
	if s.cfg.Plan.TurnsPerDay > 0 || s.cfg.Plan.TokensPerMonth > 0 {
		u, err := s.store.usage(ctx, s.now())
		if err != nil {
			return err
		}
		if s.overLimit(u) {
			return ErrLimitExceeded
		}
	}
	return nil
}

// execute runs an approved change exactly as it was stored and shown. What the API answered reaches the model wrapped as data under nonce, as every read does, and only Marmot's own notes stay outside the wrapper.
func (s *Service) execute(ctx context.Context, c Caller, a *Action, nonce string) (string, sensitivity.Origin, bool) {
	if digest(a.Method, a.Path, a.Body) != a.digest {
		_ = s.store.finishAction(ctx, a.ID, ActionFailed, 0) //nolint:errcheck // the refusal below is what matters
		a.Status = ActionFailed
		s.audit(ctx, c.UserID, a.ConversationID, a.ID, "action_refused", map[string]any{"reason": "digest mismatch"})
		return "The change could not be made: it no longer matches what the person approved.", byMarmot, true
	}
	var body []byte
	if len(a.Body) > 0 {
		body = a.Body
	}
	// Once approved, the change finishes and is recorded even if the person closes the panel, within a bound of its own.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), executeTimeout)
	defer cancel()
	tr := s.transport(c)
	s.refreshUndo(ctx, tr, a)
	res, err := tr.do(ctx, a.Method, a.Path, body)
	status, code := ActionDone, 0
	if err != nil {
		status = ActionFailed
	} else {
		code = res.Status
		if res.Status >= 400 {
			status = ActionFailed
		}
	}
	if ferr := s.store.finishAction(ctx, a.ID, status, code); ferr != nil {
		log.Warn().Err(ferr).Str("action", a.ID).Msg("Could not record the result of an assistant change")
	}
	a.Status, a.ResponseStatus = status, &code
	s.audit(ctx, c.UserID, a.ConversationID, a.ID, "action_"+status, map[string]any{"operation": a.Operation, "method": a.Method, "path": a.Path, "status": code})
	if err != nil {
		return "The change failed:\n" + llm.WrapData(nonce, err.Error()), byMarmot, true
	}
	res = s.ownersToAsk(ctx, res)
	from := untracedOrigin
	if ops, _, err := Operations(); err == nil && ops[a.Operation] != nil {
		from = s.apiOrigin(ctx, tr, ops[a.Operation], a.Path, res)
	}
	if note, ok := shownInPlace[a.Operation]; ok && status == ActionDone {
		return llm.WrapData(nonce, describeAnswer(ctx, tr, a.Path, res)) + "\n" + note, from, false
	}
	return llm.WrapData(nonce, describeAnswer(ctx, tr, a.Path, res)), from, res.Status >= 400
}

// noAccess is what the model hears when it asks for a change the person's role does not allow.
func noAccess(op *Operation) spoken {
	return told("The person's role does not allow them to do this (%s), so they were not asked and nothing changed. Tell them plainly that their role does not allow it and that an administrator can do it for them or give them the right. Do not ask for it again.", op.Summary)
}

// shownInPlace are the changes the app shows the moment they run (web/marmot/src/lib/assistant/applied.ts), with what the model is told so it never asks the person to reload.
var shownInPlace = map[string]string{
	"putUsersPreferences": "The app has already switched to the new setting on screen. Do not tell the person to reload or refresh.",
}

// question is what the person wrote, for the turn it starts.
type question struct {
	text string
	page *PageContext
	// credential is set when it looks like it held one, which may have been taken out
	credential bool
	// messageID is the stored message it was written in.
	messageID int64
	// named are the parts of its turn that name changes.
	named []recap
}

// retag has named follow its turn to a conversation with another data tag, or lighter would not find it there.
func (q *question) retag(old, now string) {
	for i, r := range q.named {
		q.named[i].text, q.named[i].plain = strings.ReplaceAll(r.text, old, now), strings.ReplaceAll(r.plain, old, now)
	}
}

// run drives the model through one turn: replies, tool calls and their results, until it answers, asks for changes, or a limit ends it. A turn the person started with q names what may fit their message, and when its first answer comes without a tool call although the message is about Marmot, the model is asked once to look first. That answer is held back until then, so a retried answer is never shown twice.
func (s *Service) run(ctx context.Context, c Caller, convID string, state *claimed, turn modelconn.Turn, q *question, sess *session, sink Sink) error {
	return s.runOn(ctx, c, convID, state, turn, q, sess, uuid.NewString(), nil, sink)
}

// runOn is run for the turn turnID. moved is why the turn begins again on another connection, and nil the first time.
func (s *Service) runOn(ctx context.Context, c Caller, convID string, state *claimed, turn modelconn.Turn, q *question, sess *session, turnID string, moved *modelconn.MoveError, sink Sink) error {
	ctx, cancel := context.WithTimeout(ctx, s.cfg.TurnTimeout)
	defer cancel()
	// Saving must outlive a person closing the panel mid-turn.
	saveCtx := context.WithoutCancel(ctx)

	cat, tr, byName, tools := sess.cat, sess.tr, sess.byName, sess.tools
	// began and kept are what a turn that is not answered goes back to
	began, kept := turn, *state
	var (
		check   *selfCheck
		matches []*candidate
	)
	if q != nil {
		var lexical bool
		matches, lexical = match(q.text, q.page, func(name string) bool {
			return cat.has(name) || ownTool(name) && (name != toolPrepare || sess.prepares) || sess.extra[name]
		})
		hints := hintText(matches, q.page) + sizeNote(q.text) + averageNote(q.text) + liveNote(q.text, sess.extra[toolFindActions]) + credentialNote(q.credential)
		if s.docs != nil {
			hints += howToNote(q.text, s.cfg.DocsEdition)
		}
		turn.Text = slices.Concat(turn.Text, say(hints, byMarmot))
		check = newSelfCheck(q.text, matches, lexical)
	}
	// A question that asks for a figure from the data is answered by a query: a model that gives up after finding nothing is asked once to look again
	dataTurn := q != nil && cat.has("query_data") && asksForData(q.text, matches)
	checker := newCallChecker(tools)
	var before recap
	carried := false
	if string(bytes.TrimSpace(state.history)) == "[]" {
		// A conversation starts with an empty history, which is no other model's
		state.history = nil
	}
	decided := &decisions{svc: s, caller: c, convID: convID}
	opening := modelconn.Opening{
		Use: modelconn.UseChat, Run: sess.res.Connection.ID, Subject: modelconn.Subject{UserID: c.UserID, ConversationID: convID, TurnID: turnID},
		System: say(sess.system, byMarmot), Tools: tools, Scope: cacheScope(state.nonce), History: state.history, Holds: state.holds, Log: decided,
	}
	// giveUp leaves the conversation as it was for the next message
	giveUp := func(err error) error {
		*state = kept
		s.releaseQuietly(saveCtx, convID, state)
		if moved != nil {
			if ferr := s.store.finishTurn(saveCtx, turnID, "failed", s.now()); ferr != nil {
				log.Warn().Err(ferr).Msg("Could not finish the assistant's turn")
			}
		}
		if !errors.Is(err, modelconn.ErrSensitiveData) {
			return err
		}
		decided.settle(saveCtx)
		s.refused(ctx, saveCtx, c, convID, sess, explainRefusal(err, c, kept.holds), false, sink)
		s.forgetThread(saveCtx, q)
		sink.Event("done", map[string]string{"status": "failed"})
		return nil
	}
	chat, err := s.models.Open(saveCtx, opening)
	// foreign is a history that the model does not go on from: another protocol's, or one with something in it that the model may no longer have and that can't be left out by itself
	foreign := errors.Is(err, llm.ErrForeignHistory)
	stays := sensitivity.Held{Class: sensitivity.Clean}
	judgedOut := false
	// read goes into state together with the history it is of
	read := state.read
	if err == nil {
		var ok bool
		if read, stays, ok = s.judgeAgain(saveCtx, chat, read); !ok {
			chat.Close(saveCtx)
			foreign, judgedOut = true, true
		}
	}
	if foreign {
		tag := llm.DataTag(state.nonce)
		chat, turn, err = s.startAnew(saveCtx, opening, state, turn)
		carried, read = true, nil
		if q != nil {
			q.retag(tag, llm.DataTag(state.nonce))
		}
	}
	if err != nil {
		return giveUp(err)
	}
	defer chat.Close(saveCtx)
	decided.settle(saveCtx)
	sess.chat = chat
	model, conn := sess.model(), sess.conn()
	elsewhere, err := s.store.movedConnection(saveCtx, convID, conn)
	if err != nil {
		// Without knowing where the conversation ran last, it is not sent anywhere
		return giveUp(err)
	}
	turn.Results = s.owed(saveCtx, chat, turn.Results, state.decided)
	if elsewhere {
		s.notice(saveCtx, convID, movedNotice(conn.Name, foreign, s.hasGaps(saveCtx, convID, chat, turn.Results))+decided.moved(moved), sink)
	}
	if foreign {
		if turn, before, err = s.carryOver(saveCtx, convID, state, turn, q, elsewhere || judgedOut, sink); err != nil {
			return giveUp(err)
		}
	}
	if !foreign && stays.Class != sensitivity.Clean {
		// What stays may hold more now than when it was sent, and goes out with the first call
		turn.Text = append(slices.Clip(turn.Text), modelconn.Piece{From: derived(stays)})
	}
	if q != nil && !carried {
		// A turn that was stopped or failed is not in the history its model kept
		missed, uerr := s.unanswered(saveCtx, convID, q.messageID, state.holds)
		if uerr != nil {
			log.Warn().Err(uerr).Str("conversation", convID).Msg("Could not read what went unanswered")
		} else if missed.text != "" {
			before = missed.wrapped(state.nonce)
			turn.Text = slices.Concat(note(unansweredNote), say(before.text, before.from), note("\n\n"), turn.Text)
		}
	}
	// Another model of the same protocol reads the history as it is. A server that will not take what another model wrote in it is tried once more from what the person can see
	untried := !carried && s.store.movedModel(saveCtx, convID, conn, model)
	if err := s.store.startTurn(saveCtx, turnID, convID, c.UserID, model, conn, s.now()); err != nil {
		return giveUp(err)
	}
	where := map[string]string{"model": model, "connection": conn.Name}
	if conn.Location != "" {
		where["location"] = string(conn.Location)
	}
	started := maps.Clone(where)
	started["id"] = turnID
	sink.Event("turn", started)

	var (
		used    int64
		pending []held
		status  = "done"
		called  bool
		nudged  bool
		// pressed is set once the model was asked for the answer it ended without, until it makes another lookup, garbled while it was asked again for a call its server could not read, and cutOff once it was asked again for a reply its output limit cut off
		pressed bool
		garbled bool
		cutOff  bool
		// toolCalls counts the lookups and changes made; capped is set once the model has been told to stop
		toolCalls int
		capped    bool
		// rows is what the turn's list reads found, shown under the answer when the model does not show it
		rows     = &turnRows{stays: moved != nil}
		answered bool
		// replied is set once the model has answered at all
		replied bool
		// looked is set once any read other than a catalogue search answered, and dataAsked once the model was asked to look again for a figure
		looked, dataAsked bool
		// tried is set once a query was run or refused by its source
		tried bool
		// answer is what the model wrote to the person this turn, which decides the rows of things it only read in full
		answer []string
		// narration is the last text the model wrote beside a lookup, kept only for a turn that ends with no other answer
		narration string
		// regrounded is set once a docs answer that named a place its pages do not was asked for again
		regrounded bool
		// last is the tool called last, and ran how many calls written out as text were run
		last string
		ran  int
		// first is the answer that was sent back for the query behind it
		first stoodBy
		// again is what is wrong with an answer that came beside a call, which the model hears with the call's result
		again spoken
		// draws is set while what the model hears next says something of the results it read
		draws bool
		// sent is how many of the turn's queries the model has the result of, and asked for a change once a tool that may make one was called
		sent  int
		acted bool
	)
	rv, err := s.reviewOf(saveCtx, convID, q, chat, turn, before.text)
	if err != nil {
		log.Warn().Err(err).Str("conversation", convID).Msg("Could not read what the conversation has said")
	}
	rv.aboutData = rv.aboutData || q != nil && asksForData(q.text, matches)
	rv.canQuery, rv.mayNotQuery, rv.mayChange, rv.address = cat.has("query_data"), sess.mayNotQuery, mayChange(matches, byName), s.address
	rv.cards = func() []*QueryCard { return rows.cards }
	rows.asked, rows.read, rows.now = rv.asked, rv.read, s.now()
	rv.nonce, rv.unread = state.nonce, sync.OnceValue(func() string { return rows.everyTable(ctx, tr) })
	if rv.withheldBefore {
		turn.Text = slices.Concat(note(answerWithheld), turn.Text)
	}
	// said is a reply as it is shown and stored, with the model that wrote it and what to know of its figures
	said := func(text string, itsOwn bool) map[string]string {
		body := maps.Clone(where)
		body["text"] = text
		if figures := rv.invented(text); itsOwn && len(figures) > 0 {
			body["text"], body[untracedKey] = text+"\n\n"+untraced(figures), strings.Join(figures, "\n")
		}
		return body
	}
	// ours is what Marmot says to the model of its own reply or of what the conversation holds, so it adds nothing to that
	ours := func(text spoken) modelconn.Turn {
		return modelconn.Turn{Text: say(strings.TrimSpace(text.under(state.nonce)), derived(chat.Holds()))}
	}
	// overhead is what every call sends and leaves room for beside the conversation
	overhead := llm.EstimateTokens(sess.system, tools) + modelconn.ReplyTokens(conn)
	for step := 0; ; step++ {
		if step >= s.cfg.MaxSteps || used >= s.cfg.MaxTurnTokens {
			// The history ends with the calls these results answer, so they go with the next message
			status, pending = "failed", heldFrom(turn.Results)
			if carried && !replied {
				// Nothing was answered, so the history the last model kept stays for the next message to carry over
				chat, state.nonce, pending = nil, kept.nonce, heldFrom(began.Results)
			}
			s.errorMessage(saveCtx, convID, errTooLong, sink)
			break
		}
		rv.last = step+3 > s.cfg.MaxSteps || toolCalls+1 > s.cfg.MaxToolCalls || used+int64(overhead) >= s.cfg.MaxTurnTokens
		// Until a tool has been called, the answer may yet be asked for again
		// Nor is what comes after an answer shown before it is known whether it only says the same again
		hold := check != nil && !called && !nudged || first.text != "" || len(answer) > 0
		fitResults(chat, state.nonce, overhead+turnTokens(turn), conn.ContextTokens)
		var written strings.Builder
		shown, g := "", gate{review: rv}
		show := func(text string) {
			if strings.HasPrefix(shown, text) {
				return
			}
			if !strings.HasPrefix(text, shown) {
				// Its start turned out to be the model's reasoning, whose opening tag never came
				sink.Event("retract", map[string]string{})
				shown = ""
			}
			sink.Event("text", map[string]string{"text": text[len(shown):]})
			shown = text
		}
		// What the person read of a reply that broke off is taken back when the reply is asked for again
		takeBack := func() {
			if shown != "" {
				sink.Event("retract", map[string]string{})
			}
			written.Reset()
			shown, g = "", gate{review: rv}
		}
		reply, err := chat.Send(llm.WithTakeBack(ctx, takeBack), turn, func(t string) {
			written.WriteString(t)
			if !hold {
				show(rv.showable(written.String()[:g.clear(written.String())]))
			}
		})
		if spent := (llm.TokenUsage{}).Plus(llm.Broken(err)...); spent != (llm.TokenUsage{}) {
			used += s.count(saveCtx, turnID, spent)
		}
		if err != nil {
			state.holds = state.holds.With(chat.Holds())
		}
		var (
			move    *modelconn.MoveError
			refusal *modelconn.RefusedError
		)
		if move, refusal := errors.As(err, &move), errors.As(err, &refusal); move || refusal {
			recaps := []recap{before}
			if q != nil {
				recaps = append(recaps, q.named...)
			}
			if less, ok := lighter(ctx, turn, recaps, move); ok {
				turn, decided.open = less, nil
				continue
			}
			decided.settle(saveCtx)
		}
		if move != nil {
			state.holds = state.holds.With(decided.held(move.Why))
			res, rerr := s.models.Resolve(saveCtx, modelconn.PurposeChat, move.To.ID)
			if !acted && moved == nil && rerr == nil {
				// The person's message is asked again there, and that model looks things up for itself
				holds := state.holds
				*state = kept
				state.holds, sess.res, sess.chat = holds, res, nil
				return s.runOn(ctx, c, convID, state, began, q, sess, turnID, move, sink)
			}
			status, pending = "failed", heldFrom(turn.Results)
			s.refused(ctx, saveCtx, c, convID, sess, movesOn(conn, move), false, sink)
			break
		}
		if refusal != nil {
			status = "failed"
			byTool := heldTool(refusal, turn.Results)
			text := explainRefusal(err, c, kept.holds)
			if byTool {
				text = s.toolHeldWords(saveCtx, refusal, c)
			}
			for _, card := range rows.cards[sent:] {
				card.Withheld = true
			}
			if sent < len(rows.cards) {
				text = ranAnyway + text
			}
			s.refused(ctx, saveCtx, c, convID, sess, text, byTool, sink)
			s.forgetThread(saveCtx, q)
			// Nothing of the turn stays, so the conversation is as clean as it was before it
			chat, state.nonce, pending = nil, kept.nonce, withheldFrom(saveCtx, sess.chat, began.Results)
			break
		}
		if err != nil && untried && refusesRequest(err) {
			untried = false
			log.Info().Err(err).Str("conversation", convID).Msg("The assistant's new model did not take the conversation's history")
			tag := llm.DataTag(state.nonce)
			next, first, cerr := s.startAnew(saveCtx, opening, state, turn)
			if cerr == nil {
				if q != nil {
					q.retag(tag, llm.DataTag(state.nonce))
				}
				defer next.Close(saveCtx)
				chat, sess.chat, carried, read, rv.nonce = next, next, true, nil, state.nonce
				if turn, before, cerr = s.carryOver(saveCtx, convID, state, first, q, elsewhere, sink); cerr == nil {
					rv.read.answered(before.text)
					continue
				}
			}
			log.Warn().Err(cerr).Str("conversation", convID).Msg("Could not carry the conversation over")
		}
		if err != nil && !garbled && ctx.Err() == nil && llm.UnreadableCall(err) {
			// Sent the same again it writes the same, so it is told
			garbled = true
			if !hold && shown != "" {
				sink.Event("retract", map[string]string{})
			}
			turn.Text = slices.Concat(note(llm.CallAgain), turn.Text)
			continue
		}
		if err != nil {
			status = "failed"
			if ctx.Err() != nil {
				status = "cancelled"
			}
			log.Warn().Err(err).Str("conversation", convID).Msg("Assistant turn failed")
			if shown != "" && !errors.Is(ctx.Err(), context.Canceled) {
				// The start of an answer that never came is not kept, so it does not stay on screen either
				shown = ""
				sink.Event("retract", map[string]string{})
			}
			// The turn the model did not answer is not in its history, so what it owed goes back to being held for the next message.
			pending = heldFrom(turn.Results)
			if carried && !replied {
				// Nothing was answered, so the history the last model kept stays for the next message to carry over
				chat, state.nonce, pending = nil, kept.nonce, heldFrom(began.Results)
			}
			switch {
			case errors.Is(ctx.Err(), context.Canceled):
				// The person stopped it, so what they had read of it stays and nothing went wrong
				if text := strings.TrimSpace(withAddress(sanitize(ownLinks(shown, s.address)), s.address)); text != "" {
					if _, serr := s.store.addMessage(saveCtx, convID, "assistant", said(text, true), s.now()); serr != nil {
						log.Warn().Err(serr).Str("conversation", convID).Msg("Could not keep a stopped answer")
					}
				}
				s.errorMessage(saveCtx, convID, errStopped, sink)
			case errors.Is(err, llm.ErrRateLimited) && ctx.Err() == nil:
				s.busyMessage(saveCtx, convID, err, sink)
			case llm.UnreadableCall(err) && ctx.Err() == nil:
				// It answers other requests, so its connection is not at fault
				s.errorMessage(saveCtx, convID, errModelFailed, sink, unreadableTwice)
			default:
				s.modelFailed(ctx, saveCtx, c, convID, sess, err, sink)
			}
			break
		}
		untried, replied, garbled, sent = false, true, false, len(rows.cards)
		read = slices.Clip(read)
		if draws {
			read = append(read, readFrom{Draws: true, From: label(rows.told())})
			draws = false
		}
		read = append(read, readIn(turn)...)
		used += s.count(saveCtx, turnID, reply.Usage.Plus(reply.Broken...))
		if reply.Stop == llm.StopMaxTokens {
			// Nothing it asked for has run, so it can be asked again
			unrun := notRun(reply.Calls)
			if !hold {
				sink.Event("retract", map[string]string{})
			}
			if !cutOff {
				cutOff = true
				turn = modelconn.Turn{Results: unrun, Text: note(shorter)}
				continue
			}
			if len(unrun) > 0 || strings.TrimSpace(reply.Text) == "" {
				status, pending = "failed", heldFrom(unrun)
				s.errorMessage(saveCtx, convID, errCutOff, sink)
				break
			}
			// What it wrote of its answer is shown, with why it stops
		}
		leaked := leakedToolCall(reply.Text)
		// gpt-oss ends a reply with "navigate to API reference" instead of calling navigate: the line becomes the button or docs link it meant, or goes
		body, worded := reply.Text, wordedPage{}
		if rest, label, dest, ok := trailingNavigate(body); ok {
			body = rest
			worded, _ = resolveWorded(s.docs, label, dest, rows.docsRead)
		}
		// What the model wrote before a tool call it wrote out as text is still its answer. The docs write https://<your-marmot-server> for Marmot's address, and models copy it: the person gets their own
		text := strings.TrimSpace(withAddress(rv.withoutLastTools(sanitize(ownLinks(body, s.address))), s.address))
		if worded.docs != nil && !strings.Contains(text, worded.docs.URL) {
			text = strings.TrimSpace(text + "\n\n[" + strings.Trim(worded.docs.Title, "[]") + "](" + worded.docs.URL + ")")
		}
		// A lookup written out as text runs when it is clearly one, and is never the answer
		if len(reply.Calls) == 0 && reply.Stop == llm.StopEnd {
			wrote, valid, written := checker.writtenCall(reply.Text, last)
			if written && !hold {
				sink.Event("retract", map[string]string{})
			}
			if valid && ran < maxWrittenCalls && toolCalls < s.cfg.MaxToolCalls {
				ran++
				toolCalls++
				called, last = true, wrote.Name
				r, _ := s.tool(ctx, saveCtx, c, convID, state.nonce, turnID, sess, wrote, rows, sink)
				rv.ran(wrote, r.ToolResult)
				r.Content += besidePage(wrote, r.ToolResult).under(state.nonce)
				looked = looked || !r.IsError && wrote.Name != "search"
				turn = modelconn.Turn{Text: say(ranWritten(wrote, r.Content), r.From)}
				acted = acted || sess.extra[wrote.Name] && !readsOnly(wrote.Name)
				rows.stays = rows.stays || acted
				continue
			}
			if written && nudged {
				status = "failed"
				s.errorMessage(saveCtx, convID, errModelFailed, sink, wroteACall)
				break
			}
			leaked = leaked || written
		}
		if len(reply.Calls) > 0 {
			called, pressed, nudged = true, false, false
		} else if check != nil && !called && !nudged && reply.Stop == llm.StopEnd && (leaked || check.about) {
			nudged = true
			turn = ours(check.nudge(leaked))
			continue
		}
		// gpt-oss ended a turn it had looked things up in with {"query":"postAssetsTagsID"}, the input of the call it meant to make: it is asked once to make the call
		if len(reply.Calls) == 0 && reply.Stop == llm.StopEnd && (bareInput(reply.Text) || leaked && called && text == "" && !offersPage(reply.Text)) {
			if nudged {
				status = "failed"
				s.errorMessage(saveCtx, convID, errModelFailed, sink, wroteACall)
				break
			}
			nudged = true
			if !hold {
				sink.Event("retract", map[string]string{})
			}
			again := check
			if again == nil {
				again = &selfCheck{}
			}
			turn = ours(again.nudge(true))
			continue
		}
		// Text beside a lookup was written before the model saw what it found, such as "Now I'll query the costs": it is not the answer, and the panel drops what it streamed of it
		if text != "" && (narrates(reply.Calls, byName) || len(reply.Calls) > 0 && namesAnID(text, rv.asked)) {
			narration = text
			if !hold {
				sink.Event("retract", map[string]string{})
			}
			text = ""
		}
		// A docs answer that names a place the pages it read do not, such as a menu path, is asked for again once, and what streamed of it goes
		if text != "" && !leaked && len(reply.Calls) == 0 && reply.Stop == llm.StopEnd && !regrounded {
			if paths := ungroundedPaths(text, pagesRead(s.docs, rows.docsRead)); len(paths) > 0 {
				regrounded = true
				if !hold {
					sink.Event("retract", map[string]string{})
				}
				turn = ours(groundAgain(paths))
				continue
			}
		}
		// A statement for the person to run is no answer to a question about the data
		if text != "" && !leaked && len(reply.Calls) == 0 && reply.Stop == llm.StopEnd && !dataAsked && rv.canQuery && !tried && unrunSQL(text) && fitsQuery(matches) && !asksForSQL.MatchString(q.text) {
			dataAsked = true
			if !hold {
				sink.Event("retract", map[string]string{})
			}
			turn = ours(told(runIt))
			continue
		}
		// An answer nothing read holds up is asked for again once (review.go)
		// unshown is set when the person reads why instead, and withheld when that ends the turn
		withheld, unshown := false, false
		if text != "" && !leaked && len(reply.Calls) == 0 {
			text = first.over(text, rv.cards())
		}
		if text != "" {
			check := rv.fault
			if leaked {
				check = rv.besideMarkup
			}
			if f, problem := check(text); f != noFault {
				if !hold {
					sink.Event("retract", map[string]string{})
				}
				if f == faultClaim {
					// It is the answer still if the model has no more to say
					narration = text
				}
				switch {
				case rv.told[f] && f == faultAddress:
					text = withoutLines(text, rv.read.unknownAddresses(text, rv.address))
				case rv.told[f] && f == faultFigures && slices.ContainsFunc(reply.Calls, func(c llm.ToolCall) bool { return !presentational(c.Name) }):
					// The answer may yet come from what it looks up now
					text = ""
				case rv.told[f] && f == faultFigures:
					log.Info().Str("conversation", convID).Str("model", model).Bool("query_failed", rv.failure != "").Msg("An answer was not shown, because no query worked and nothing holds its figure")
					text, unshown, withheld = rv.noFigure(), true, len(reply.Calls) == 0
				case len(reply.Calls) == 0:
					if f == faultQuery {
						first.keep(text, rv.cards())
					}
					rv.tell(f, text)
					turn, draws = ours(problem), true
					continue
				default:
					rv.tell(f, text)
					again, text, draws = problem, "", true
				}
				hold = true
			}
		}
		if plain := rv.plainMoney(text); plain != text {
			if !hold {
				sink.Event("retract", map[string]string{})
			}
			text, hold = plain, true
		}
		if !unshown {
			text = newlySaid(answer, text)
		}
		if text != "" {
			body := said(text, !unshown)
			if hold {
				sink.Event("text", map[string]string{"text": body["text"]})
			} else {
				show(rv.withoutLastTools(withoutLeaks(written.String())))
				if line := strings.TrimPrefix(body["text"], text); line != "" {
					sink.Event("text", map[string]string{"text": line})
				}
			}
			if unshown {
				body[withheldKey] = "true"
			}
			if m, err := s.store.addMessage(saveCtx, convID, "assistant", body, s.now()); err == nil {
				sink.Event("message", m)
			}
			answer = append(answer, text)
		}
		if withheld {
			break
		}
		if worded.path != "" && !slices.Contains(rows.navigated, worded.path) {
			rows.navigated = append(rows.navigated, worded.path)
			s.offerPage(ctx, saveCtx, convID, tr, worded.path, worded.label, sink)
		}
		if leaked && len(reply.Calls) == 0 {
			// A page the model offered in words instead of with navigate is offered as navigate would; other markup is nothing to show
			if path, label, ok := leakedNavigate(reply.Text); ok {
				rows.navigated = append(rows.navigated, path)
				s.offerPage(ctx, saveCtx, convID, tr, path, label, sink)
			} else if text == "" {
				s.errorMessage(saveCtx, convID, errModelFailed, sink)
			}
		}
		if reply.Stop == llm.StopRefusal {
			s.errorMessage(saveCtx, convID, errRefused, sink)
			break
		}
		if reply.Stop != llm.StopToolUse || len(reply.Calls) == 0 {
			// A model can end a turn it spent looking things up with nothing for the person, its reasoning alone, as gpt-oss does; it is asked once for the answer. Claude writes its answer beside show_items and then ends with nothing to add, which is a finished answer
			if reply.Stop == llm.StopEnd && text == "" && !leaked && called && !pressed && len(answer) == 0 {
				pressed = true
				turn = ours(told(answerNow))
				continue
			}
			// Both models gave up on a figure after searches that found nothing, though a table held it. Their reply stays shown; a reply that asks the person something is left alone
			if dataTurn && !dataAsked && reply.Stop == llm.StopEnd && text != "" && !leaked && rows.searches > 0 && !rows.found && !looked && !asksBack(text) {
				dataAsked = true
				turn = ours(told(queryFirst))
				continue
			}
			if reply.Stop == llm.StopMaxTokens {
				s.errorMessage(saveCtx, convID, errCutOff, sink)
			}
			// A turn never ends in silence: what the model wrote beside its last lookup is the answer when it wrote no other, and a turn with no words for the person after being asked says it could not finish
			if reply.Stop != llm.StopMaxTokens && text == "" && !leaked && len(answer) == 0 {
				if f, _ := rv.fault(narration); narration != "" && f == noFault {
					body := said(narration, true)
					sink.Event("text", map[string]string{"text": body["text"]})
					if m, err := s.store.addMessage(saveCtx, convID, "assistant", body, s.now()); err == nil {
						sink.Event("message", m)
					}
					answer = append(answer, narration)
				} else {
					s.errorMessage(saveCtx, convID, errModelFailed, sink)
				}
			}
			answered = reply.Stop == llm.StopEnd && (text != "" || !leaked)
			break
		}

		var results []modelconn.Result
		var asked []held
		// A result goes back with those of the calls after it, so one that may make a change keeps the turn on this model from the first of them on
		rows.stays = rows.stays || slices.ContainsFunc(reply.Calls, func(c llm.ToolCall) bool { return sess.extra[c.Name] && !readsOnly(c.Name) })
		for _, call := range reply.Calls {
			// Qwen sent some calls with no input at all: nothing runs, and the model hears what the call left out
			if missing := missingInput(tools, call); len(missing) > 0 {
				results = append(results, toolResult(call, state.nonce, lacking(call.Name, missing, checker.shapes(call)), true, byMarmot))
				continue
			}
			call, note := checker.fitted(call)
			if problems := checker.problems(call); len(problems) > 0 {
				results = append(results, toolResult(call, state.nonce, misfit(call.Name, problems, checker.shapes(call)), true, byMarmot))
				continue
			}
			if repeatsLeftOut(call) {
				results = append(results, toolResult(call, state.nonce, told(realNeeded), true, byMarmot))
				continue
			}
			if key := rv.read.madeUpKey(call); key != "" {
				results = append(results, toolResult(call, state.nonce, madeUpNote(key), true, byMarmot))
				continue
			}
			last = call.Name
			// Past the cap, a lookup is not run and the model is told to answer with what it has; offering a page or showing rows still works
			if !presentational(call.Name) {
				if toolCalls >= s.cfg.MaxToolCalls {
					results = append(results, toolResult(call, state.nonce, capReached(s.cfg.MaxToolCalls), true, byMarmot))
					continue
				}
				toolCalls++
			}
			r, action := s.tool(ctx, saveCtx, c, convID, state.nonce, turnID, sess, call, rows, sink)
			acted = acted || sess.extra[call.Name] && !readsOnly(call.Name)
			// Any read that answered counts as looking: a fetch, lineage, knowledge, the docs, a query or an API read. A catalogue search counts once it finds something
			if action == nil && !r.IsError && call.Name != "search" && !presentational(call.Name) {
				looked = true
			}
			if action != nil {
				asked = append(asked, held{CallID: call.ID, ActionID: action.ID, Pending: true})
				continue
			}
			rv.ran(call, r.ToolResult)
			tried = tried || call.Name == "query_data"
			r.Content += note.and(rv.tablesInstead(call, r.ToolResult), besidePage(call, r.ToolResult)).under(state.nonce)
			rv.changed = rv.changed || sess.extra[call.Name] && !r.IsError && !readsOnly(call.Name)
			results = append(results, r)
		}
		if len(asked) > 0 {
			pending = append(heldFrom(results), asked...)
			status = "waiting"
			break
		}
		if ctx.Err() != nil {
			status = "cancelled"
			pending = heldFrom(results)
			if errors.Is(ctx.Err(), context.Canceled) {
				s.errorMessage(saveCtx, convID, errStopped, sink)
			} else {
				s.errorMessage(saveCtx, convID, errModelFailed, sink)
			}
			break
		}
		if toolCalls >= s.cfg.MaxToolCalls && !capped {
			capped = true
			again = again.and(told("\n\n"), capReached(s.cfg.MaxToolCalls))
		}
		turn = ours(again)
		turn.Results = results
		again = nil
	}

	// A query's card comes after the answer that reads it, before any rows, however early the query ran
	for _, card := range shownCards(rows.cards, strings.Join(answer, "\n")) {
		if m, err := s.store.addMessage(saveCtx, convID, "query", card, s.now()); err == nil {
			sink.Event("message", m)
		}
	}
	// Rows the model showed come after the answer they belong to, however early it asked for them
	for _, items := range rows.held {
		if m, err := s.store.addMessage(saveCtx, convID, "items", map[string]any{"items": items}, s.now()); err == nil {
			sink.Event("message", m)
		}
	}
	// Rows never depend on the model choosing to show them: what its reads found goes under its answer
	if answered && ctx.Err() == nil {
		items := rows.autoRows(strings.Join(answer, "\n"), func(refs []itemRef) []Item {
			shown, _ := showItems(ctx, tr, refs)
			return shown
		})
		if len(items) > 0 {
			if m, err := s.store.addMessage(saveCtx, convID, "items", map[string]any{"items": items}, s.now()); err == nil {
				sink.Event("message", m)
			}
			// A search with more than the rows show offers the rest on Discover, with the same filters, unless the answer was about only some of them
			if more := rows.more; more != nil && len(rows.navigated) == 0 && !rows.narrowed {
				if path, total, _, problem := discoverLink(ctx, tr, c.UserID, *more); problem == "" && total != len(items) {
					s.offerPage(ctx, saveCtx, convID, tr, path, discoverLabel(total), sink)
				}
			}
		}
	}

	// The next turn sends what this one read as well, as much of it as fits
	history := state.history
	if chat != nil {
		state.holds = state.holds.With(chat.Holds())
		if status != "waiting" {
			fitResults(chat, state.nonce, 0, conn.ContextTokens)
		}
		h, err := chat.History()
		if err != nil {
			log.Error().Err(err).Str("conversation", convID).Msg("Could not read the assistant's history")
		} else {
			history, state.read = h, read
		}
	}
	if err := s.store.release(saveCtx, convID, state, history, pending, s.now()); err != nil {
		log.Error().Err(err).Str("conversation", convID).Msg("Could not save the assistant's conversation")
	}
	if err := s.store.finishTurn(saveCtx, turnID, status, s.now()); err != nil {
		log.Warn().Err(err).Msg("Could not finish the assistant's turn")
	}
	sink.Event("done", map[string]string{"status": status})
	return nil
}

var (
	selectText = regexp.MustCompile(`(?is)\bselect\b.+\bfrom\b`)
	// asksForSQL is a message that wants a statement rather than what it returns.
	asksForSQL = regexp.MustCompile(`(?i)\b(?:sql|statement|write|draft|syntax|how (?:do|can|would|should) i)\b`)
)

// unrunSQL reports whether an answer holds a statement in code.
func unrunSQL(text string) bool {
	for _, code := range slices.Concat(fence.FindAllString(text, -1), inlineCode.FindAllString(text, -1)) {
		if selectText.MatchString(code) {
			return true
		}
	}
	return false
}

// fitsQuery reports whether query_data is among what fits a message.
func fitsQuery(matches []*candidate) bool {
	return slices.ContainsFunc(matches, func(c *candidate) bool { return c.Name == "query_data" })
}

// offersPage reports whether a reply wrote out a navigate to a page, which is offered as navigate would.
func offersPage(text string) bool {
	_, _, ok := leakedNavigate(text)
	return ok
}

// turnTokens is about how many tokens a turn takes.
func turnTokens(t modelconn.Turn) int {
	n := textTokens(joined(t.Text))
	for _, r := range t.Results {
		n += textTokens(r.Content)
	}
	return n
}

// answerWithheld is what the model hears with the message after an answer of its that was not shown.
const answerWithheld = "(The person was not shown your last answer, because nothing you read held up what it said. Do not repeat it.)\n\n"

// withheldKey marks a message shown instead of an answer nothing held up, and untracedKey holds the figures of an answer that was shown although nothing held them, one to a line.
const (
	withheldKey = "withheld"
	untracedKey = "untraced"
)

// count adds what a call to the model used to its turn, and returns it in tokens.
func (s *Service) count(ctx context.Context, turnID string, u llm.TokenUsage) int64 {
	if err := s.store.addUsage(ctx, turnID, u.Input, u.Output, u.CacheRead, u.CacheWrite); err != nil {
		log.Warn().Err(err).Msg("Could not count the assistant's usage")
	}
	return u.Input + u.Output
}

// reviewOf is what a turn's answers are held to, from what the conversation has read and done so far. A turn that carries on after a decision starts from its results.
func (s *Service) reviewOf(ctx context.Context, convID string, q *question, chat pastResults, turn modelconn.Turn, before string) (*review, error) {
	r := &review{read: &evidence{}, told: map[fault]bool{}}
	msgs, err := s.store.messages(ctx, convID)
	if err != nil {
		return r, err
	}
	r.read = readSoFar(msgs, chat)
	r.read.year = s.now().Year()
	r.read.answered(before)
	for _, result := range turn.Results {
		r.read.looked(result.Content)
	}
	if q != nil {
		r.asked = q.text
		r.read.said(q.text)
		if q.page != nil {
			shown := []string{q.page.Title, q.page.Detail}
			if q.page.Thread != nil {
				shown = append(shown, q.page.Thread.Text)
			}
			for _, text := range shown {
				r.read.gives(text)
				r.read.looked(text)
			}
		}
	}
	for _, m := range msgs {
		switch m.Role {
		case "assistant":
			var body map[string]string
			r.withheldBefore = json.Unmarshal(m.Body, &body) == nil && body[withheldKey] != ""
		case "query":
			r.queried = true
		}
	}
	actions, err := s.store.actions(ctx, convID)
	if err != nil {
		return r, err
	}
	for _, m := range msgs {
		var body struct {
			ActionID string `json:"action_id"`
		}
		if m.Role != "action" || json.Unmarshal(m.Body, &body) != nil {
			continue
		}
		// One that waits for someone else or whose state is kept elsewhere may have been made
		j := slices.IndexFunc(actions, func(a *Action) bool { return a.ID == body.ActionID })
		if j < 0 || slices.Contains([]string{ActionRejected, ActionDismissed, ActionExpired, ActionFailed}, actions[j].Status) {
			continue
		}
		r.changed = true
	}
	return r, nil
}

// readsOnly reports whether a tool of ExtraTools only looks things up.
func readsOnly(name string) bool {
	return strings.HasPrefix(name, "find_") || strings.HasPrefix(name, "describe_") || strings.HasPrefix(name, "list_") || strings.HasPrefix(name, "get_")
}

// refusesRequest reports whether a model's server answered that it will not take what it was sent, as one does for a history with another model's signatures or tool call ids in it.
func refusesRequest(err error) bool {
	return strings.Contains(err.Error(), "status 400") || strings.Contains(err.Error(), "status 422")
}

// missingInput is the required properties a call to one of tools left out, null or empty.
func missingInput(tools []llm.ToolDef, call llm.ToolCall) []string {
	i := slices.IndexFunc(tools, func(d llm.ToolDef) bool { return d.Name == call.Name })
	if i < 0 || len(tools[i].Required) == 0 {
		return nil
	}
	var in map[string]json.RawMessage
	_ = json.Unmarshal(call.Input, &in) //nolint:errcheck // input that is not an object has none of them
	var missing []string
	for _, name := range tools[i].Required {
		v := strings.TrimSpace(string(in[name]))
		if v == "" || v == "null" || v == `""` {
			missing = append(missing, name)
		}
	}
	return missing
}

// offerOnce is offerPage for a page the turn has no button to yet.
func (s *Service) offerOnce(ctx, saveCtx context.Context, convID string, tr *transport, path, label string, rows *turnRows, sink Sink) {
	if !slices.Contains(rows.navigated, path) {
		rows.navigated = append(rows.navigated, path)
		s.offerPage(ctx, saveCtx, convID, tr, path, label, sink)
	}
}

// offerPage shows the person a button to a page of Marmot, with the logo of the plugin the page is about.
func (s *Service) offerPage(ctx, saveCtx context.Context, convID string, tr *transport, path, label string, sink Sink) {
	body := map[string]string{"path": path, "label": label}
	if p := pluginOfPath(ctx, tr, path); p != "" {
		body["provider"] = p
	}
	if m, err := s.store.addMessage(saveCtx, convID, "navigate", body, s.now()); err == nil {
		sink.Event("message", m)
	}
}

// anID is an id of a record or an MRN, which name things for tools and never for a person.
var anID = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b|\bmrn://\S+`)

// namesAnID reports whether text names a record by an id the person did not write. Beside a call it is the model working out the call, such as which id to change, and what the change does is on its card.
func namesAnID(text, asked string) bool {
	return slices.ContainsFunc(anID.FindAllString(text, -1), func(id string) bool { return !strings.Contains(strings.ToLower(asked), strings.ToLower(id)) })
}

// narrates reports whether text written beside these calls is narration: they look something up, whose result the model has not seen yet, and ask for no change, which the text may introduce. Text beside a button or rows alone is the answer they go with.
func narrates(calls []llm.ToolCall, ops map[string]*Operation) bool {
	lookup := false
	for _, call := range calls {
		switch {
		case presentational(call.Name):
		case asksForChange(call, ops):
			return false
		default:
			lookup = true
		}
	}
	return lookup
}

// repeatsSecret reports whether a change would write down a credential from a message of the person's in this conversation. It goes only by what is surely one: anything else is on the card, for the person to see before they approve it.
func (s *Service) repeatsSecret(ctx context.Context, convID string, body json.RawMessage) bool {
	var change any
	if len(body) == 0 || json.Unmarshal(body, &change) != nil {
		return false
	}
	messages, err := s.store.messages(ctx, convID)
	if err != nil {
		return false
	}
	for _, m := range messages {
		var wrote struct {
			Text       string `json:"text"`
			Credential bool   `json:"credential"`
		}
		if m.Role != "user" || json.Unmarshal(m.Body, &wrote) != nil || !wrote.Credential {
			continue
		}
		for _, secret := range llm.SureSecrets(wrote.Text) {
			if holdsText(change, secret) {
				return true
			}
		}
	}
	return false
}

// holdsText reports whether a string or a name anywhere in decoded JSON holds text.
func holdsText(v any, text string) bool {
	switch v := v.(type) {
	case string:
		return strings.Contains(v, text)
	case []any:
		return slices.ContainsFunc(v, func(e any) bool { return holdsText(e, text) })
	case map[string]any:
		for name, e := range v {
			if strings.Contains(name, text) || holdsText(e, text) {
				return true
			}
		}
	}
	return false
}

// asksForChange reports whether a call names an operation that changes something, through call_api or as a tool of its own.
func asksForChange(call llm.ToolCall, ops map[string]*Operation) bool {
	name := call.Name
	if name == toolCallAPI {
		var in struct {
			Operation string `json:"operation"`
		}
		_ = json.Unmarshal(call.Input, &in) //nolint:errcheck // a bad input names no operation
		name = in.Operation
	}
	op := OperationCalled(ops, name)
	return op != nil && op.Effect != EffectRead
}

// presentational reports whether a tool only shows the person something, so it never counts towards the cap.
func presentational(name string) bool {
	return name == toolNavigate || name == toolShowItems || name == toolDiscover || name == toolPrepare
}

// answerNow is what the model hears when it ended a turn that looked things up without writing anything to the person.
const answerNow = "You ended without writing anything to the person. If you still need to look something up, such as a table's columns with fetch or its figures with query_data, make that call now. Otherwise answer their question from what you found, and when that does not hold the answer, say so. Never give a figure you have not read."

// unreadableTwice is what the person reads when a model wrote a call its server could not read, and wrote another when told.
const unreadableTwice = "The model twice asked for a lookup in a form its own server could not read, so there is no answer. Ask again in other words. If it keeps happening, a larger model makes this mistake less often."

// shorter is what the model hears when its output limit cut its reply off.
const shorter = "Your last reply reached the most you may write at once and was cut off, so the person has not seen it and nothing in it ran. Think briefly, then make one call or answer in a few sentences."

// notRun answers the calls of a reply that was cut off, since every call in a history needs an answer.
func notRun(calls []llm.ToolCall) []modelconn.Result {
	out := make([]modelconn.Result, 0, len(calls))
	for _, call := range calls {
		out = append(out, toolResult(call, "", told("Nothing ran: the reply was cut off."), true, byMarmot))
	}
	return out
}

// runIt is what the model hears when it answers a question about the data with a statement for the person to run.
const runIt = "Your answer gives the person a SQL statement to run, and they asked for what it returns. Run it yourself with query_data, with names from list_queryable_sources and fetch, and answer with the result. If you cannot, say why in one sentence." + afresh

// capReached is what the model hears once an answer has made all the calls it may.
func capReached(limit int) spoken {
	return told("That was the last of the %s lookups for this answer, so no more will run. Answer now with what you found. If something is left unchecked, name it and say that it was not checked, not how you looked or that lookups ran out. Offering a page and show_items still work.", limit)
}

// newSecret is a conversation's secret: 128 random bits, kept on the server and never shown to anything the conversation reads.
func newSecret() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("reading random bytes: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// cacheScope keeps a conversation's prompt cache its own. A cache entry is shared by every caller on the account and matched on its whole prefix, which the scope leads; derived from the conversation's secret, it cannot be guessed by anyone else, as the conversation's id, which its owner sees, could be. It is not the data tag's value itself, so the model seeing one never gives away the other.
func cacheScope(secret string) string {
	sum := sha256.Sum256([]byte("marmot assistant cache scope\x00" + secret))
	return hex.EncodeToString(sum[:16])
}

func heldFrom(results []modelconn.Result) []held {
	out := make([]held, 0, len(results))
	for _, r := range results {
		out = append(out, held{CallID: r.CallID, Content: r.Content, IsError: r.IsError, From: label(r.From)})
	}
	return out
}

func (s *Service) releaseQuietly(ctx context.Context, convID string, state *claimed) {
	if err := s.store.release(ctx, convID, state, state.history, state.held, s.now()); err != nil {
		log.Error().Err(err).Str("conversation", convID).Msg("Could not release the assistant's conversation")
	}
}

// freeIfHeld is deferred by whoever claimed a conversation, so that a turn that panics does not leave it busy.
func (s *Service) freeIfHeld(ctx context.Context, convID string, state *claimed) {
	if state.kept.Err() == nil {
		s.releaseQuietly(context.WithoutCancel(ctx), convID, state)
	}
}

// errorMessage shows and keeps why a turn went wrong: a code the panel has words for and, where the words depend on the instance, those words.
func (s *Service) errorMessage(ctx context.Context, convID string, code errorCode, sink Sink, text ...string) {
	body := map[string]any{"code": code.name}
	if len(text) > 0 && text[0] != "" {
		body["text"] = text[0]
	}
	s.showError(ctx, convID, body, sink)
}

func (s *Service) showError(ctx context.Context, convID string, body map[string]any, sink Sink) {
	if m, err := s.store.addMessage(ctx, convID, "error", body, s.now()); err == nil {
		sink.Event("message", m)
	}
}

// ranAnyway comes before why a query's result was not sent to the model.
const ranAnyway = "Marmot ran the query and shows its result below. "

// movesOn is what the person reads when a turn that may have asked for a change already cannot go on where it began.
func movesOn(from modelconn.Connection, move *modelconn.MoveError) string {
	return fmt.Sprintf("Marmot did not send what it found to %s. %s. The conversation goes on with %s, so ask again for the rest.", from.Name, strings.TrimRight(move.Why, "."), move.To.Name)
}

func mayManageModels(c Caller) bool {
	return c.Principal != nil && c.Principal.HasPermission("models", "manage")
}

// refused says why something was not sent to the model, and offers whoever may change that the page to do it on. byTool is whether it was what a pipeline's tool returned, which the panel can offer to allow.
func (s *Service) refused(ctx, saveCtx context.Context, c Caller, convID string, sess *session, why string, byTool bool, sink Sink) {
	body := map[string]any{"code": errSensitiveData.name, "text": why}
	if byTool {
		body["tool_result"] = true
	}
	s.showError(saveCtx, convID, body, sink)
	if mayManageModels(c) {
		s.offerPage(ctx, saveCtx, convID, sess.tr, modelsPage, "Models in Settings", sink)
	}
}

// heldTool reports whether what a pipeline's tool returned is what the model was refused, and nothing more than untraced stood in the way. A model set not to be sent private data gets nothing by allowing it.
func heldTool(refusal *modelconn.RefusedError, results []modelconn.Result) bool {
	return refusal.Reason == modelconn.ReasonUntraced && refusal.Connection.PrivateData != modelconn.PrivateDataWithheld && slices.ContainsFunc(results, func(r modelconn.Result) bool {
		return r.From.Kind == sensitivity.Untraced && r.From.From.Why == FromTool.From.Why
	})
}

// toolHeldWords says that the model was not given what a tool returned, as the web's panel does, for where there is no panel. It names only what whoever asked can do about it.
func (s *Service) toolHeldWords(ctx context.Context, r *modelconn.RefusedError, c Caller) string {
	where := "runs outside your network"
	switch r.Connection.Location {
	case modelconn.LocationExternal:
	case modelconn.LocationPrivate:
		where = "runs at a provider"
	default:
		where = "may run outside your network"
	}
	out := r.Connection.Name + " " + where + ", so Marmot won't give it live data."
	held, err := s.models.WithheldFrom(ctx, withoutLookup.Classify(ctx, FromTool))
	switch {
	case err == nil && held.Fixed && mayManageModels(c):
		return out + " Marmot's configuration sets this, in models.sensitive_data.untraced."
	case err == nil && held.Fixed:
		return out + " Marmot's configuration sets this."
	case mayManageModels(c) && r.Connection.Location == "":
		return out + " Allow it or say where the model runs in Settings > Models."
	case mayManageModels(c):
		return out + " Allow it in Settings > Models."
	}
	return out + " An administrator can allow this."
}

// forgetThread marks the thread that came with a message as not read, since no model kept it, so the next message reads it again rather than going on from its end.
func (s *Service) forgetThread(ctx context.Context, q *question) {
	if q == nil || q.page == nil || q.page.Thread == nil || q.messageID == 0 {
		return
	}
	if err := s.store.forgetThread(ctx, q.messageID); err != nil {
		log.Warn().Err(err).Int64("message", q.messageID).Msg("Could not mark a thread as not read")
	}
}

// notSent is what the model hears in place of a result it may not have.
const notSent = "This result was not sent to you, because this model may not receive what it may hold. Say so if the person asks about it."

// withheldFrom is what the model is still owed after a refusal. What it may not have is not kept for it, or every later message would be refused for it too.
func withheldFrom(ctx context.Context, chat modelconn.Session, results []modelconn.Result) []held {
	mayGo := func(o sensitivity.Origin) bool {
		if judgedAgain(o) {
			return chat.Classify(ctx, o).Class == sensitivity.Clean
		}
		return clean(ctx, o)
	}
	out := heldFrom(results)
	for i, r := range results {
		if mayGo(r.From) {
			continue
		}
		text, from, ok := without(r.Content, r.From)
		if !ok || !mayGo(from) {
			text, from = notSent, byMarmot
		}
		out[i].Content, out[i].From = text, label(from)
	}
	return out
}

// explainRefusal is why nothing was sent, in words for the person. When held, what the conversation had before this message, is the reason, a new conversation helps as well.
func explainRefusal(err error, c Caller, held sensitivity.Held) string {
	text := modelconn.ExplainRefusal(err, mayManageModels(c))
	var r *modelconn.RefusedError
	if errors.As(err, &r) && r.Reason != modelconn.ReasonUnrecorded && held.Why != "" && r.Why == held.Why {
		text += " A new conversation can go on with this model, without what this one read."
	}
	return text
}

// modelsPage is where an administrator connects models and tests them.
const modelsPage = "/settings/models"

// modelFailed says why the model did not answer, in the words of its connection's test. Someone who manages models is offered the page to put it right; anyone else is told whom to ask, and nothing of the connection.
func (s *Service) modelFailed(ctx, saveCtx context.Context, c Caller, convID string, sess *session, err error, sink Sink) {
	manages := mayManageModels(c)
	s.errorMessage(saveCtx, convID, errModelFailed, sink, modelconn.Explain(sess.conn(), err, manages))
	if manages {
		s.offerPage(ctx, saveCtx, convID, sess.tr, modelsPage, "Models in Settings", sink)
	}
}

// busyMessage says the model is too busy to answer, with how long it asked to wait in whole seconds when it said.
func (s *Service) busyMessage(ctx context.Context, convID string, err error, sink Sink) {
	body := map[string]any{"code": errModelBusy.name}
	if wait, ok := llm.RetryAfter(err); ok {
		body["retry_after"] = int64(math.Ceil(wait.Seconds()))
	}
	s.showError(ctx, convID, body, sink)
}

func (s *Service) audit(ctx context.Context, userID, convID, actionID, kind string, detail map[string]any) {
	if surface, ok := ctx.Value(surfaceKey{}).(string); ok {
		detail["surface"] = surface
	}
	if err := s.store.event(context.WithoutCancel(ctx), userID, convID, actionID, kind, detail, s.now()); err != nil {
		log.Error().Err(err).Str("kind", kind).Msg("Could not record what the assistant did")
	}
}

func catalogDefs(cat *catalog) []llm.ToolDef {
	if cat == nil {
		return nil
	}
	out := make([]llm.ToolDef, 0, len(cat.tools))
	for _, t := range cat.tools {
		def := llm.ToolDef{Name: t.Name, Description: t.Description}
		if raw, err := json.Marshal(t.InputSchema); err == nil {
			var schema struct {
				Properties map[string]any `json:"properties"`
				Required   []string       `json:"required"`
			}
			if json.Unmarshal(raw, &schema) == nil {
				def.Schema, def.Required = schema.Properties, schema.Required
			}
		}
		if t.Name == "query_data" && def.Schema != nil {
			for k, v := range cardFormatProperties {
				def.Schema[k] = v
			}
		}
		out = append(out, def)
	}
	return out
}

// maxStepNamed is how many of the assets an answer named its step keeps.
const maxStepNamed = 100

// tool runs one tool call. A change is not run: it becomes an action for the person to decide, returned instead of a result.
func (s *Service) tool(ctx, saveCtx context.Context, c Caller, convID, nonce, turnID string, sess *session, call llm.ToolCall, rows *turnRows, sink Sink) (modelconn.Result, *Action) {
	cat, tr := sess.cat, sess.tr
	failed := func(why spoken) (modelconn.Result, *Action) { return toolResult(call, nonce, why, true, byMarmot), nil }
	fail := func(why fixedWords, values ...any) (modelconn.Result, *Action) { return failed(told(why, values...)) }
	// failure is why the call did not do what it was made for, for the person to read on its step
	failure := ""
	// named are the assets an answer named, what matters most first, for a page beside the chat to show where they are
	var named []string
	step := func(label, status string, ref ...string) {
		body := map[string]any{"tool": call.Name, "label": label, "status": status}
		if len(ref) > 0 && ref[0] != "" {
			body["ref"] = ref[0]
		}
		if len(named) > 0 {
			body["named"] = named
		}
		if status == "error" && failure != "" {
			body["reason"] = llm.RedactSecrets(shortReason(failure))
		}
		if m, err := s.store.addMessage(saveCtx, convID, "step", body, s.now()); err == nil {
			sink.Event("message", m)
		}
	}
	switch {
	case call.Name == toolFind || call.Name == toolDescribe:
		var in struct {
			Query     string `json:"query"`
			Operation string `json:"operation"`
		}
		_ = json.Unmarshal(call.Input, &in) //nolint:errcheck // a bad input finds nothing
		q := in.Query
		if q == "" {
			q = in.Operation
		}
		if strings.TrimSpace(q) == "" {
			return fail("query is required: what you want to do, or an operation's name")
		}
		return toolResult(call, nonce, ownWords(findOperations(q)), false, byMarmot), nil

	case call.Name == toolNavigate:
		var in struct {
			Path  string `json:"path"`
			Label string `json:"label"`
		}
		if err := json.Unmarshal(call.Input, &in); err != nil {
			return fail("input is not a JSON object")
		}
		path, ok := cleanPath(in.Path)
		if !ok {
			return fail("path must be a page of Marmot, starting with a single /")
		}
		label := truncate(oneLine(in.Label), 60)
		if label == "" {
			label = pageLabel(ctx, tr, path)
		}
		rows.navigated = append(rows.navigated, path)
		s.offerPage(ctx, saveCtx, convID, tr, path, label, sink)
		return toolResult(call, nonce, told("The link is shown to the person."), false, byMarmot), nil

	case call.Name == toolPrepare && sess.prepares:
		var in prepareInput
		if err := json.Unmarshal(call.Input, &in); err != nil {
			return fail("input is not a JSON object")
		}
		return toolResult(call, nonce, s.offerSources(ctx, saveCtx, convID, tr, in, rows, sink), false, byMarmot), nil

	case call.Name == toolDiscover:
		var in discoverInput
		if err := json.Unmarshal(call.Input, &in); err != nil {
			return fail("input is not a JSON object")
		}
		path, total, note, problem := discoverLink(ctx, tr, c.UserID, in)
		if problem != "" {
			return fail(problem)
		}
		rows.navigated = append(rows.navigated, path)
		s.offerPage(ctx, saveCtx, convID, tr, path, discoverLabel(total), sink)
		msg := told("A button to Discover is shown to the person under your answer.")
		if total > 0 {
			msg = told("A button to Discover listing all %s is shown to the person under your answer.", total)
		}
		return toolResult(call, nonce, msg.and(note), false, byMarmot), nil

	case call.Name == toolDocs || call.Name == toolDocsPage:
		if s.docs == nil {
			return fail("Marmot's documentation is not available on this instance")
		}
		var in struct {
			Query string `json:"query"`
			URL   string `json:"url"`
		}
		_ = json.Unmarshal(call.Input, &in) //nolint:errcheck // a bad input finds nothing, and says so below
		// What was asked is content, so the log keeps only which tool ran
		s.audit(saveCtx, c.UserID, convID, "", "docs", map[string]any{"tool": call.Name})
		if call.Name == toolDocs {
			if strings.TrimSpace(in.Query) == "" {
				return fail("query is required: what the person wants to know, in a few words")
			}
			step(call.Name, "ok")
			hits := s.docs.Search(in.Query, maxDocsHits)
			pages := make([]string, 0, 1)
			if len(hits) > 0 {
				pages = append(pages, hits[0].URL)
			}
			known, from := besideLearned(ctx, tr, in.Query, pages...)
			return toolResult(call, nonce, docsFound(hits, s.cfg.DocsEdition, s.address).and(known), false, from), nil
		}
		// Only a bundled page is found, so this reads nothing from the network whatever address it is given
		page, ok := s.docs.Page(in.URL)
		if !ok {
			failure = "there is no such page in the documentation"
			step(call.Name, "error")
			return fail("there is no page of Marmot's documentation at that address: find one with search_docs")
		}
		step(call.Name, "ok")
		rows.docsRead = append(rows.docsRead, page.URL)
		known, from := besideLearned(ctx, tr, "", page.URL)
		return toolResult(call, nonce, told("%s", inTag(withAddress(docsPage(page, s.cfg.DocsEdition), s.address))).and(known), false, from), nil

	case call.Name == toolShowItems:
		var in struct {
			Items []itemRef `json:"items"`
		}
		if err := json.Unmarshal(call.Input, &in); err != nil {
			return fail("input is not a JSON object with items")
		}
		if len(in.Items) == 0 {
			return fail("items is required: the things to show, each with its kind and id")
		}
		// The rows say only what the person may read: each is looked up again as them. They are held until the answer is written, so they always follow it; rows that resolve to nothing leave the automatic ones to cover the answer
		shown, dropped := showItems(ctx, tr, in.Items)
		if len(shown) > 0 {
			rows.shown = true
			rows.held = append(rows.held, shown)
		}
		return toolResult(call, nonce, itemsResult(len(shown), dropped), false, byMarmot), nil

	case call.Name == toolCallAPI:
		var in apiCall
		if err := json.Unmarshal(call.Input, &in); err != nil {
			return fail("input is not a JSON object")
		}
		in = bareTag(in, rows.asked)
		assetIDs(ctx, tr, &in)
		ownerName, problem := nameOwner(ctx, tr, &in)
		if problem == nil {
			problem = readyEntry(ctx, tr, &in)
		}
		if problem == nil {
			problem = readyColumn(ctx, tr, &in)
		}
		p, err := prepare(in)
		if err != nil {
			return fail("The call does not fit its operation, so nothing ran:\n%s\nPut right what is named there and make the call again. An id is the one fetch gives, never an MRN, and find_operation shows what an operation takes.", inTag(err.Error()))
		}
		p.owner = ownerName
		if p.op.Effect != EffectRead {
			if tr.denied(ctx, p) {
				return failed(noAccess(p.op))
			}
			if tr.missing(ctx, p, in.PathParams) {
				return fail("There is nothing with that id, so the person was not asked and nothing changed. Find it with search and fetch, use the id fetch gives, and make the call again.")
			}
			if problem != nil {
				return failed(problem)
			}
			if s.repeatsSecret(ctx, convID, in.Body) {
				return fail("The person was not asked and nothing changed: this holds the password or key from their message, and others could read it. Leave it out and say where it is kept instead.")
			}
			if problem := lostDescription(ctx, tr, p, in.PathParams); problem != nil {
				return failed(problem)
			}
			// The card's words come from the request and what the person may read now, never from the model
			display, undo := describeChange(ctx, tr, p, in.PathParams)
			a := &Action{
				Display:     display,
				Operation:   p.op.Name,
				Method:      p.method,
				Path:        p.target,
				Body:        p.body,
				Summary:     p.op.Summary,
				Reason:      truncate(oneLine(in.Reason), 300),
				Destructive: p.op.Effect == EffectRemove,
			}
			if undo != nil {
				if _, err := prepare(*undo); err == nil {
					a.Undo = &UndoRequest{Operation: undo.Operation, PathParams: undo.PathParams, Query: undo.Query, Body: undo.Body}
				}
			}
			if err := s.hold(saveCtx, c, convID, call.ID, a, sink); err != nil {
				return fail("the change could not be held for approval")
			}
			return modelconn.Result{}, a
		}
		res, err := tr.do(ctx, p.method, p.target, p.body)
		if err != nil {
			failure = err.Error()
			if label, _, hidden := apiStep(ctx, tr, p.op, nil); !hidden {
				step(label, "error")
			}
			return fail("The call failed:\n%s", inTag(err.Error()))
		}
		s.audit(saveCtx, c.UserID, convID, "", "call", map[string]any{"operation": p.op.Name, "method": p.method, "path": p.target, "status": res.Status})
		status := "ok"
		if res.Status >= 400 {
			status, failure = "error", apiReason(res)
		}
		if label, ref, hidden := apiStep(ctx, tr, p.op, res); !hidden {
			step(label, status, ref)
		}
		if res.Status == http.StatusOK {
			rows.add(extractRefs(p.op.Name, res.Body))
		}
		text, from := s.record(ctx, sess.res.Connection, tr, p.op, p.target, s.ownersToAsk(ctx, res))
		return toolResult(call, nonce, told("%s", inTag(text)), res.Status >= 400, from), nil

	case cat.has(call.Name):
		if call.Name == "query_data" {
			// The source's read-only credential is the real limit; this refuses what no read needs before it gets there, above all functions that reach another host.
			var in struct {
				Statement string `json:"statement"`
			}
			_ = json.Unmarshal(call.Input, &in) //nolint:errcheck // an unreadable input is refused below as empty
			if err := sqlguard.CheckReadOnly(in.Statement); err != nil {
				s.audit(saveCtx, c.UserID, convID, "", "catalog", map[string]any{"tool": call.Name, "refused": err.Error()})
				failure = err.Error()
				step(call.Name, "error")
				return fail("The statement was refused, so nothing ran:\n%s", inTag(err.Error()))
			}
		}
		input := call.Input
		if call.Name == "query_data" {
			input = withoutCardFormat(input)
		}
		if call.Name == "search" {
			input = canonicalFilters(func() *catalogueNames { return rows.names(ctx, tr) }, input)
		}
		text, structured, aside, isErr, err := cat.callFull(ctx, call.Name, input)
		from := s.catalogOrigin(ctx, call.Name, text, structured, isErr)
		if a, ok := namesIn(structured); ok && call.Name == "answer" && !isErr {
			from, named = answerOrigin(ctx, tr, text, a), a.IDs[:min(len(a.IDs), maxStepNamed)]
		}
		if isErr && (call.Name == "fetch" || call.Name == "get_lineage") {
			text += rows.knownIDs()
		}
		partial := false
		if call.Name == "search" && err == nil && !isErr {
			rows.searches++
			if foundNothing(structured) {
				left := maxWordSearches - rows.wordSearches
				text, partial = anyWord(ctx, cat, input, text, &left)
				rows.wordSearches = maxWordSearches - left
				from = withAddresses(ctx, from, text)
			}
			if total, _, ok := searchTotal(structured); partial || (ok && total > 0) {
				rows.found = true
			}
		}
		s.audit(saveCtx, c.UserID, convID, "", "catalog", map[string]any{"tool": call.Name, "error": err != nil || isErr})
		if err != nil {
			failure = err.Error()
			step(call.Name, "error")
			return fail("The call failed:\n%s", inTag(err.Error()))
		}
		if aside.page.Path != "" {
			s.offerOnce(ctx, saveCtx, convID, tr, aside.page.Path, aside.page.Label, rows, sink)
		}
		status := "ok"
		if isErr {
			status, failure = "error", text
		}
		label := call.Name
		if label == "get_my_attention" {
			label = "Checked what needs you"
		}
		step(label, status)
		if call.Name == "search" && !isErr && partial {
			rows.add(partialRefs(text))
		} else if call.Name == "search" && !isErr {
			rows.add(searchRefs(text))
			rows.searched(input, text)
		}
		if call.Name == "get_my_attention" && !isErr {
			rows.add(attentionRefs(text))
		}
		if call.Name == "fetch" && !isErr {
			rows.add(fetchRefs(text))
		}
		// after is what Marmot says itself beside a query's result, in fixed words outside the data tag
		after := aside.cautions
		if call.Name == "query_data" {
			var in struct {
				Source    string `json:"source"`
				Statement string `json:"statement"`
			}
			_ = json.Unmarshal(call.Input, &in) //nolint:errcheck // it was read once already to check the statement
			q, ok := readResult(text)
			from = s.queryOrigin(ctx, c, in.Source, in.Statement, q.columns, isErr)
			// What the model is told of the result goes after it, and the result gives way to it when the whole is too long for the model: a long result once cut off the note on what its chart drew and the totals in it, and the model added up the rows it could see
			var notes string
			var card *QueryCard
			if !isErr {
				// The rows are shown on a card, which the model is told not to repeat as a table
				if ok {
					q.wholeDays()
					card = q.card(in.Source, in.Statement)
					card.Format, card.Unit = cardFormat(call.Input)
					money := isCurrency(card.Unit) || card.Format == "currency"
					if isCurrency(card.Unit) && !rows.read.givesCurrency(card.Unit, currencySources(in.Statement, text)) {
						card.Unit = ""
					}
					card.Chart = cardChart(call.Input, q, s.now())
					card.Chart.ofPart(in.Statement, q.count, !q.whole)
					var chart []fixedWords
					notes, chart = chartNote(card.Chart, card.display())
					after = after.and(besideTag(append(chart, currentPeriodNote(in.Statement, card), cancelledNote(in.Statement, q.columns, q.rows, card.display()))...))
					rows.look = func(source, statement, column string) *queryResult {
						values, look := s.columnValues(ctx, saveCtx, c, convID, sess, cat, source, statement, column, from)
						if values != nil {
							rows.listed = append(rows.listed, look)
						}
						return values
					}
					rows.mayHave = func(other sensitivity.Origin, here bool) bool {
						// The query is looked at again when an answer rests on it, after this call has ended
						ctx := context.WithoutCancel(ctx)
						may := s.models.MayGoOn
						if here || rows.stays {
							may = s.models.MayHave
						}
						return may(ctx, sess.chat.Connection().ID, sess.chat.Holds().With(sess.chat.Classify(ctx, other)))
					}
					rows.from = from
					// A note may repeat what any look of the turn showed, so it goes where all of them may, and is judged as all of them if the result is kept back and sent later
					note, asks := rows.readQuery(ctx, tr, card, in.Statement, q)
					all := from
					if len(rows.listed) > 0 && (strings.Contains(note, heldValuesAre) || strings.Contains(note, joinRepeats)) {
						all = withLooks(from, rows.listed...)
						if sess.chat.Classify(ctx, all).Class != sensitivity.Clean {
							note, asks = "", nil
						}
					}
					if note != "" {
						// What it repeats of an earlier result the model was given already, so it goes with it, and is judged as that result is
						from, notes = withLooks(all, rows.drew...), notes+note
						after = after.and(besideTag(checkQuery), listed(asks))
					}
					if money && card.currency() == "" {
						after = after.and(besideTag(noCurrency))
					}
					text = q.text(card.display())
					rows.cards = append(rows.cards, card)
				}
			}
			about, both := rows.tableNote(ctx, tr, in.Source, in.Statement, text, isErr, from, func(o sensitivity.Origin) sensitivity.Held { return sess.chat.Classify(ctx, o) })
			from = both
			if about = withoutAddresses(about); about != "" {
				notes += about
				after = after.and(besideTag(checkTables))
			}
			// from is where the rows came from and says nothing of what the catalogue adds to them, so that goes without the addresses in it
			if i := strings.LastIndex(text, tablesReadHeading); i >= 0 && !isErr {
				text = text[:i] + withoutAddresses(text[i:])
			}
			if card != nil {
				card.read = numbersIn(text + notes)
			}
			if room := max(maxResultRunes-utf8.RuneCountInString(notes+after.under(nonce)), maxResultRunes/2); utf8.RuneCountInString(text) > room {
				text = truncate(text, room-utf8.RuneCountInString(resultCut)-1) + resultCut
			}
			text += notes
		}
		if (call.Name == "search" || call.Name == "search_knowledge") && !isErr && !rows.learned && learned.Asks(rows.asked) {
			// Neither search holds what Marmot worked out by itself, and a model that finds nothing says there is nothing
			known, origin := besideLearned(ctx, tr, rows.asked)
			after, from, rows.learned = after.and(known), together(ctx, from, origin), true
		}
		return toolResult(call, nonce, told("%s", inTag(text)).and(after), isErr, from), nil
	}
	if s.extras != nil && sess.extra[call.Name] {
		s.audit(saveCtx, c.UserID, convID, "", "tool", map[string]any{"tool": call.Name})
		c.Holds = sess.chat.Holds()
		r, action, carded := s.extraTool(ctx, saveCtx, sess.tr, c, convID, turnID, nonce, call, rows, sink)
		if !carded {
			status := "ok"
			if r.IsError {
				status, failure = "error", r.Content
			}
			step(extraStep(call, r.IsError), status)
		}
		return r, action
	}
	// gpt-oss and Qwen both called operations as tools of their own. A read runs as the call_api call it stands for; a change is not guessed at, since its card must show exactly what was asked
	if ops, _, err := Operations(); err == nil {
		if op := OperationCalled(ops, call.Name); op != nil {
			if op.Effect == EffectRead {
				if in, ok := asAPICall(op, call.Input); ok {
					raw, _ := json.Marshal(in) //nolint:errchkjson // plain strings and JSON values
					return s.tool(ctx, saveCtx, c, convID, nonce, turnID, sess, llm.ToolCall{ID: call.ID, Name: toolCallAPI, Input: raw}, rows, sink)
				}
			}
			return fail("%s is an operation, not a tool: call call_api with operation %s and its parameters", call.Name, op.Name)
		}
	}
	if (call.Name == "query_data" || call.Name == "list_queryable_sources") && sess.mayNotQuery {
		return fail(noQueryAccess)
	}
	return fail("there is no tool %s", call.Name)
}

// withLooks is the origin of what a query gave and what looks at columns or earlier results showed, as one text.
func withLooks(from sensitivity.Origin, looks ...sensitivity.Origin) sensitivity.Origin {
	from.Beside = slices.Concat(from.Beside, looks)
	return from
}

// columnValues runs a statement of Marmot's own that lists a column's values, as the person whose question it is, and gives them with where they came from, or nil when it could not. They go beside the result of the query that from is the origin of, so it gives them only when the two together are clean by the gate: a query that only counted people must not bring their names along.
func (s *Service) columnValues(ctx, saveCtx context.Context, c Caller, convID string, sess *session, cat *catalog, source, statement, column string, from sensitivity.Origin) (*queryResult, sensitivity.Origin) {
	look := sensitivity.Origin{Kind: sensitivity.Rows, Source: source, Statement: statement, Columns: []string{column}, MRNs: from.MRNs}
	mayGive := func() bool {
		return len(look.MRNs) > 0 && sess.chat.Classify(ctx, withLooks(from, look)).Class == sensitivity.Clean
	}
	if from.Kind != sensitivity.Rows || !mayGive() || sqlguard.CheckReadOnly(statement) != nil {
		return nil, look
	}
	input, err := json.Marshal(map[string]string{"source": source, "statement": statement})
	if err != nil {
		return nil, look
	}
	text, _, _, isErr, err := cat.callFull(ctx, "query_data", input)
	s.audit(saveCtx, c.UserID, convID, "", "catalog", map[string]any{"tool": "query_data", "error": err != nil || isErr})
	if err != nil || isErr || hasAddresses(text) {
		return nil, look
	}
	// The log says what it did read, which a view hides from its text
	look = s.queryOrigin(ctx, c, source, statement, look.Columns, false)
	q, ok := readResult(text)
	if !ok || !mayGive() {
		return nil, look
	}
	return q, look
}

// hold stores a change for the person to decide and shows them its card.
func (s *Service) hold(ctx context.Context, c Caller, convID, callID string, a *Action, sink Sink) error {
	return s.holdWith(ctx, c, convID, callID, a, nil, sink)
}

// holdWith is hold for an action from ExtraTools, shown as st says it stands.
func (s *Service) holdWith(ctx context.Context, c Caller, convID, callID string, a *Action, st *ActionState, sink Sink) error {
	a.ConversationID, a.userID, a.toolCallID = convID, c.UserID, callID
	a.CreatedAt = s.now()
	if a.ExpiresAt.IsZero() {
		a.ExpiresAt = a.CreatedAt.Add(s.cfg.ActionTTL)
	}
	a.digest = digest(a.Method, a.Path, a.Body)
	if err := s.store.addAction(ctx, a); err != nil {
		log.Error().Err(err).Str("conversation", convID).Msg("Could not hold a change for approval")
		return err
	}
	s.audit(ctx, c.UserID, convID, a.ID, "action_asked", map[string]any{"operation": a.Operation, "method": a.Method, "path": a.Path, "digest": a.digest})
	if m, err := s.store.addMessage(ctx, convID, "action", map[string]string{"action_id": a.ID}, s.now()); err == nil {
		sink.Event("message", m)
	}
	a.follow(st)
	sink.Event("action", a)
	return nil
}

// resultCut follows a query result cut short to fit what the model reads.
const resultCut = "\n\n[The result is cut short here: the query returned more than fits. Do not add up the rows shown; take totals from the notes below, or query again with the sums in SQL.]"

// OperationCalled is the operation a tool call names, by its own name or by that name written in another case or with _ or - between its words, as gpt-oss called getAssetsIDRunHistory get_assets_id_run_history. Only a name that is one operation's and no other's counts, so none is guessed.
func OperationCalled(ops map[string]*Operation, name string) *Operation {
	if op := ops[name]; op != nil {
		return op
	}
	want := operationKey(name)
	if want == "" {
		return nil
	}
	var found *Operation
	for n, op := range ops {
		if operationKey(n) != want {
			continue
		}
		if found != nil {
			return nil
		}
		found = op
	}
	return found
}

// operationKey is an operation's name without case or word separators.
func operationKey(name string) string {
	return strings.ToLower(strings.NewReplacer("_", "", "-", "").Replace(name))
}

// asAPICall is the call_api call an operation called as a tool stands for: its input as call_api's, or its fields as the operation's path parameters and the rest as its query.
func asAPICall(op *Operation, input json.RawMessage) (apiCall, bool) {
	var fields map[string]json.RawMessage
	if len(input) > 0 && json.Unmarshal(input, &fields) != nil {
		return apiCall{}, false
	}
	_, nested := fields["path_params"]
	_, query := fields["query"]
	if nested || query {
		var in apiCall
		if json.Unmarshal(input, &in) != nil {
			return apiCall{}, false
		}
		in.Operation = op.Name
		return in, true
	}
	in := apiCall{Operation: op.Name}
	for k, v := range fields {
		if k == "operation" || k == "reason" {
			continue
		}
		var value any
		if json.Unmarshal(v, &value) != nil {
			return apiCall{}, false
		}
		if slices.ContainsFunc(op.Params, func(p Param) bool { return p.In == "path" && p.Name == k }) {
			str, ok := value.(string)
			if !ok {
				return apiCall{}, false
			}
			if in.PathParams == nil {
				in.PathParams = map[string]string{}
			}
			in.PathParams[k] = str
			continue
		}
		if in.Query == nil {
			in.Query = map[string]any{}
		}
		in.Query[k] = value
	}
	return in, true
}

// docsHits is search_docs's answer: each page's title, address and snippet.
func docsHits(hits []marmotdocs.Hit, edition string) string {
	var b strings.Builder
	if edition != DocsCloud {
		// The self-hosted pages come first, in the order they were found, since a model answers from the first it reads
		hits = slices.Clone(hits)
		slices.SortStableFunc(hits, func(x, y marmotdocs.Hit) int {
			return len(cloudOnly(x.URL, edition)) - len(cloudOnly(y.URL, edition))
		})
	}
	for _, h := range hits {
		fmt.Fprintf(&b, "%s%s\n%s\n%s\n\n", h.Title, cloudOnly(h.URL, edition), h.URL, h.Snippet)
	}
	return strings.TrimSpace(b.String())
}

// The documentation has no page per plugin, which models otherwise go on searching for: gpt-oss searched fifteen times for a Snowflake page.
const (
	noPluginPages      fixedWords = "The documentation has no page per plugin or source. Connecting any source, such as Snowflake or Kafka, is a pipeline with that plugin, which " + marmotdocs.Site + "/docs/Populating/Pipelines covers: read it rather than search again."
	noPluginPagesCloud fixedWords = "The documentation has no page per plugin or source. Connecting any source, such as Snowflake or Kafka, is a pipeline with that plugin, which " + marmotdocs.Site + "/docs/Cloud/pipelines covers: read it rather than search again."
)

func docsNoPluginPages(edition string) fixedWords {
	if edition == DocsCloud {
		return noPluginPagesCloud
	}
	return noPluginPages
}

// docsFound is the answer of search_docs.
func docsFound(hits []marmotdocs.Hit, edition, address string) spoken {
	if len(hits) == 0 {
		return told("No page of Marmot's documentation matches. Try other words, or say the documentation does not cover it.")
	}
	return told("%s", inTag(withAddress(docsHits(hits, edition), address))).and(besideTag(docsNoPluginPages(edition)))
}

// cloudOnly follows the title of a page about Marmot Cloud on a Marmot the company runs itself, and is empty for any other page.
func cloudOnly(url, edition string) string {
	if edition == DocsCloud || !strings.HasPrefix(url, marmotdocs.Site+"/docs/Cloud/") {
		return ""
	}
	return " (Marmot Cloud only: this Marmot is self-hosted and has no Marmot Cloud console)"
}

// docsPage is one page as read_docs_page gives it, cut at maxDocsPageRunes.
func docsPage(p *marmotdocs.Page, edition string) string {
	text := p.Text
	if r := []rune(text); len(r) > maxDocsPageRunes {
		text = string(r[:maxDocsPageRunes]) + "\n\n(The page goes on; this is its first part.)"
	}
	return p.Title + cloudOnly(p.URL, edition) + "\n" + p.URL + "\n\n" + text
}

// describeResult is a response as the model reads it: the status, and the body cut to a size it can use.
func describeResult(res *apiResult) string {
	body := strings.TrimSpace(string(res.Body))
	if body == "" {
		body = "(no body)"
	}
	return fmt.Sprintf("HTTP %d\n%s", res.Status, truncate(body, maxResultRunes))
}

// apiReason is why the API refused a call, in its own words.
func apiReason(res *apiResult) string {
	var body struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(res.Body, &body) == nil && body.Error != "" {
		return body.Error
	}
	return fmt.Sprintf("HTTP %d", res.Status)
}

// digest covers exactly the request a change will send.
func digest(method, target string, body []byte) string {
	h := sha256.New()
	h.Write([]byte(method))
	h.Write([]byte{0})
	h.Write([]byte(target))
	h.Write([]byte{0})
	h.Write(body)
	return hex.EncodeToString(h.Sum(nil))
}

// cleanPath accepts a path of this site: one leading slash, no scheme, no host, nothing that a browser would read as another origin, and a page that exists. A path a model guessed for a page that is elsewhere comes back as that page.
func cleanPath(p string) (string, bool) {
	p = strings.TrimSpace(p)
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "\\\r\n\t <>\"'") || len(p) > 500 {
		return "", false
	}
	if strings.HasPrefix(p, "/api/") {
		return "", false
	}
	page, ok := pageFor(p)
	if !ok {
		return page, false
	}
	return unfilled(page)
}

// unfilled is a page without what its address would fill in on the form for a new pipeline. A model may have that from anyone's text, and only code that checked where it is from may fill the form in. The settings go from every page, as an old address may lead to the form. False for an address that cannot be read or climbs out of its page, since a browser may take it for another.
func unfilled(page string) (string, bool) {
	address, fragment, _ := strings.Cut(page, "#")
	u, err := url.Parse(address)
	if err != nil || slices.ContainsFunc(strings.Split(u.EscapedPath(), "/"), func(part string) bool {
		name, err := url.PathUnescape(part)
		return err != nil || name == ".."
	}) {
		return "", false
	}
	form := path.Clean(u.Path) == "/pipelines/new"
	pairs := strings.Split(u.RawQuery, "&")
	kept := slices.DeleteFunc(slices.Clone(pairs), func(pair string) bool {
		key, _, _ := strings.Cut(pair, "=")
		name, err := url.QueryUnescape(key)
		return err != nil || strings.HasPrefix(name, "set.") || form && name != "plugin" && name != "query"
	})
	if form || len(kept) < len(pairs) {
		u.RawQuery = strings.Join(kept, "&")
		page = u.String()
		if !form && fragment != "" {
			page += "#" + fragment
		}
	}
	// A page may lead on to an address in its own
	return page, !fillsIn(page)
}

// KnownPage reports whether a path is a page of Marmot, the check navigate and every link in a reply pass.
func KnownPage(p string) bool {
	_, ok := cleanPath(p)
	return ok
}

// A link is the one thing in a reply that could carry data away when the person follows it, so only links to this site's own pages survive, and links to a page of Marmot's bundled documentation, rewritten to that page's own address so nothing else rides along. The panel renders the same way, which is what protects text as it streams; this keeps what is stored clean for any other reader.
var (
	imagePattern = regexp.MustCompile(`!\[([^\]]*)\]\([^)]*\)`)
	mdLink       = regexp.MustCompile(`\[([^\]]*)\]\(([^)]*)\)`)
	// Reference-style definitions ("[1]: https://…") are dropped whole.
	refDefinition = regexp.MustCompile(`(?m)^[ \t]{0,3}\[[^\]]+\]:.*$`)
	autoLink      = regexp.MustCompile(`<(?:[a-zA-Z][a-zA-Z0-9+.-]*:|//)[^>]*>`)
	// Raw HTML that links, loads, embeds or runs anything.
	rawTag = regexp.MustCompile(`(?i)</?(?:a|img|image|svg|iframe|frame|form|input|button|object|embed|link|meta|base|script|style|video|audio|source|area|map|template)\b[^>]*>`)
)

// sanitize takes leaked tool-call markup, images, raw HTML and links to anywhere but this site out of the model's text. A link to a page a model guessed wrong is pointed at the real one. A simple HTML table becomes a markdown table and other HTML leaves only its text.
func sanitize(s string) string {
	s = withoutLeaks(s)
	s = stripHTML(s)
	s = imagePattern.ReplaceAllString(s, "$1")
	s = refDefinition.ReplaceAllString(s, "")
	s = mdLink.ReplaceAllStringFunc(s, func(m string) string {
		parts := mdLink.FindStringSubmatch(m)
		if page, ok := docsLink(parts[2]); ok {
			return "[" + parts[1] + "](" + page + ")"
		}
		// Marmot serves no /docs: a docs page linked by its path alone is the bundled page with that path, or no link
		if strings.HasPrefix(parts[2], "/docs/") {
			if page, ok := docsLink(marmotdocs.Site + parts[2]); ok {
				return "[" + parts[1] + "](" + page + ")"
			}
			return parts[1]
		}
		if !localLink(parts[2]) {
			return parts[1]
		}
		if p, ok := cleanPath(parts[2]); ok {
			return "[" + parts[1] + "](" + p + ")"
		}
		return parts[1]
	})
	// gpt-oss wrote a docs page's address as an autolink, <https://marmotdata.io/docs/MCP/>: a bundled page becomes a link by its title, and any other goes
	s = autoLink.ReplaceAllStringFunc(s, func(m string) string {
		if page, ok := docsPageOf(m[1 : len(m)-1]); ok {
			return "[" + strings.Trim(page.Title, "[]") + "](" + page.URL + ")"
		}
		return ""
	})
	return withoutSettings(rawTag.ReplaceAllString(s, ""))
}

var (
	// inAddress is a stretch of a text that may be an address.
	inAddress = regexp.MustCompile(`[^\s()<>\[\]"|]+`)
	// settingParam is a setting for the form for a new pipeline, in an address or in one inside it.
	settingParam = regexp.MustCompile(`[?&]\s*set\.[^=&]*=`)
	percent      = regexp.MustCompile(`%[0-9a-fA-F]{2}`)
	markup       = strings.NewReplacer(`\`, "", "*", "", "_", "", "~", "", "`", "")
)

// withoutSettings takes what would fill in the form for a new pipeline out of every address in a text, up to its query. An app may make a link of one that is no link here.
func withoutSettings(s string) string {
	return inAddress.ReplaceAllStringFunc(s, func(address string) string {
		if !fillsIn(address) {
			return address
		}
		if page, _, _ := strings.Cut(address, "?"); !fillsIn(page) {
			return page
		}
		return ""
	})
}

// fillsIn reports whether an address holds settings for the form for a new pipeline, however often they are escaped, as a page may lead on to an address in its own. Marks and invisible characters are left out, as a chat app or a browser drops them.
func fillsIn(address string) bool {
	s := markup.Replace(address)
	for range 10 {
		s = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return -1
			}
			return r
		}, html.UnescapeString(s))
		if settingParam.MatchString(s) {
			return true
		}
		plain := percent.ReplaceAllStringFunc(s, func(m string) string {
			b, _ := strconv.ParseUint(m[1:], 16, 8) //nolint:errcheck // two hex digits
			return string([]byte{byte(b)})
		})
		if plain == s {
			return false
		}
		s = plain
	}
	return true
}

// docsLink is the address of the bundled docs page a link's destination names in full, such as https://marmotdata.io/docs/MCP/. Its query and fragment are dropped, so the link can say which of a fixed set of pages it is and nothing more.
func docsLink(dest string) (string, bool) {
	page, ok := docsPageOf(dest)
	if !ok {
		return "", false
	}
	return page.URL, true
}

// docsPageOf is the bundled docs page at a full address on the docs site.
func docsPageOf(dest string) (*marmotdocs.Page, bool) {
	if !strings.HasPrefix(dest, marmotdocs.Site+"/") {
		return nil, false
	}
	for _, r := range dest {
		if r <= 0x20 || r == 0x7f || r == '\\' {
			return nil, false
		}
	}
	docs, err := marmotdocs.Bundled()
	if err != nil {
		return nil, false
	}
	return docs.Page(dest)
}

// localLink reports whether a markdown link's destination is a page of this site: one leading slash, then nothing a browser would strip or turn into another host (whitespace and control characters, which browsers remove from URLs, or a backslash, which they read as a slash).
func localLink(dest string) bool {
	if !strings.HasPrefix(dest, "/") || len(dest) < 2 {
		return dest == "/"
	}
	for _, r := range dest {
		if r <= 0x20 || r == 0x7f || r == '\\' {
			return false
		}
	}
	return dest[1] != '/'
}
