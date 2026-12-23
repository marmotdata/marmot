package modelconn

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Gate is the way to a language model. It checks where every piece of text came from before any of it is sent, so what a model may not have never leaves Marmot. *Service implements it.
type Gate interface {
	// Open starts or continues a context on the connection o names. It returns a *RefusedError when what the context already holds may not go there.
	Open(ctx context.Context, o Opening) (Session, error)
}

// Use is what a model is called for. It is recorded with every call.
type Use string

const (
	// UseChat is a person's conversation with the assistant.
	UseChat Use = "chat"
	// UseAgent is an agent's run.
	UseAgent Use = "agent"
	// UseDraft is writing a draft of an agent.
	UseDraft Use = "draft"
	// UseTest is the test of a connection.
	UseTest Use = "test"
)

// purpose is whose default answers when an opening names no connection. It is false for a use the gate does not know.
func (u Use) purpose() (Purpose, bool) {
	switch u {
	case UseAgent:
		return PurposeTasks, true
	case UseChat, UseDraft, UseTest:
		return PurposeChat, true
	}
	return "", false
}

// Slot is which choice made a connection answer.
type Slot string

const (
	// SlotRun is the connection asked for, or the default.
	SlotRun Slot = "run"
	// SlotPlanning is the connection that decides on changes.
	SlotPlanning Slot = "planning"
	// SlotFallback is the connection that took over from one that failed.
	SlotFallback Slot = "fallback"
	// SlotSensitive is the connection that took over because another may not have what the context holds.
	SlotSensitive Slot = "sensitive"
)

// Subject is who and what a call is for. UserID is always set when a person is behind it.
type Subject struct {
	UserID string
	// ConversationID and TurnID are for a chat, and ConversationID also for a draft that chat started.
	ConversationID, TurnID string
	// TaskID and RunID are for an agent's run.
	TaskID, RunID string
	DraftID       string
}

// Opening is what a session starts from.
type Opening struct {
	Use     Use
	Subject Subject
	// Run is the connection asked for; empty means the default for Use. Planning and Fallback are empty when the agent names none.
	Run, Planning, Fallback string
	// System is the system prompt, its pieces joined in order as they are.
	System []Piece
	// Tools must hold only Marmot's own words and what the catalogue or a plugin says of its tools, since they are not classified.
	Tools []llm.ToolDef
	// Scope and History are for chat only: the cache scope and the stored history.
	Scope   string
	History json.RawMessage
	// Holds is what the stored context held when it was last saved. Leave it zero for a new context; with a History, zero counts as unknown.
	Holds sensitivity.Held
	// BudgetUSD is the agent's monthly budget, nil for none.
	BudgetUSD *float64
	// Log hears every decision. It may be nil.
	Log DecisionLog
}

// Session is one context on a model. It is used by one goroutine at a time.
type Session interface {
	// Send classifies every piece, decides, and only then calls the model. A refused turn is not part of the context, and nothing of it has left Marmot. onText may be nil.
	Send(ctx context.Context, t Turn, onText func(string)) (*llm.Reply, error)
	// Planning makes the planning connection answer from the next call on. It does nothing when there is none.
	Planning(ctx context.Context) error
	// Connection is the one that answers the next call.
	Connection() Connection
	// Holds is what to store with the context.
	Holds() sensitivity.Held
	History() (json.RawMessage, error)
	// TrimResults shortens results already in the context. trim may only cut and mark what it cut, because what it returns is not classified.
	TrimResults(trim func(llm.PastResult) (string, bool))
	// Close ends the session and releases what it reserved against a budget. A Send after it is refused.
	Close(ctx context.Context)
}

// Turn is what is said to the model. The pieces of Text are joined in order as they are.
type Turn struct {
	Text    []Piece
	Results []Result
}

// Piece is text with where it came from. One with no origin counts as sensitive.
type Piece struct {
	Text string
	From sensitivity.Origin
}

// Result answers one tool call, with where its content came from.
type Result struct {
	llm.ToolResult
	From sensitivity.Origin
}

// DecisionKind is what the gate decided.
type DecisionKind string

const (
	// DecisionAllowed is the first sensitive or untraced piece going to a model that may have it.
	DecisionAllowed DecisionKind = "sensitive_allowed"
	// DecisionSwitched is a move to a connection that may have what the context holds.
	DecisionSwitched DecisionKind = "switched"
	// DecisionRefused is text that was not sent.
	DecisionRefused DecisionKind = "refused"
	// DecisionPlanning is the planning connection taking over, or why it did not.
	DecisionPlanning DecisionKind = "planning"
	// DecisionFallback is the fallback connection taking over.
	DecisionFallback DecisionKind = "fallback"
	// DecisionBudgetReached is a call the budget does not cover.
	DecisionBudgetReached DecisionKind = "budget_reached"
)

// Reason is why the gate decided it.
type Reason string

const (
	ReasonSensitive       Reason = "sensitive_data"
	ReasonUntraced        Reason = "untraced_data"
	ReasonUnrecorded      Reason = "unrecorded_history"
	ReasonProviderError   Reason = "provider_error"
	ReasonUnreadableCalls Reason = "unreadable_calls"
	ReasonContextTooSmall Reason = "context_too_small"
	ReasonBudget          Reason = "budget"
)

// Decision is one thing the gate decided.
type Decision struct {
	Kind   DecisionKind
	Reason Reason
	// Why is what was read or what failed, in words, and never the data.
	Why string
	// From is the connection in use, and To the one that answers next, which is empty when nothing was sent.
	From, To Connection
	Slot     Slot
}

// DecisionLog hears what the gate decided.
type DecisionLog interface {
	Decided(ctx context.Context, d Decision)
}

// SensitiveDataKey is the instance_settings key that holds SensitiveData.
const SensitiveDataKey = "models.sensitive_data"

const (
	// AllowedLocalPrivate lets sensitive data go to local and private models. It is the default.
	AllowedLocalPrivate = "local_private"
	// AllowedLocal lets it go to local models only.
	AllowedLocal = "local"
	// AllowedAny lets it go to every model, which turns the rule off.
	AllowedAny = "any"

	// UntracedSensitive counts text that cannot be traced to the catalogue as sensitive. It is the default.
	UntracedSensitive = "sensitive"
	// UntracedAllowed lets such text go to every model.
	UntracedAllowed = "allowed"
)

// SensitiveData is the instance's rule for where sensitive data may go. An empty field means its default.
type SensitiveData struct {
	Allowed  string `json:"allowed"`
	Untraced string `json:"untraced"`
	// ContinueOn is the connection to go on with when the one in use may not receive something; empty means to stop.
	ContinueOn string `json:"continue_on"`
	// Chosen is set once someone has chosen the rule, and not while it only keeps what an upgrade found.
	Chosen bool `json:"chosen"`
}

// Permits reports whether a model at l may be sent a context that holds h. A rule with a value Marmot does not know permits only what is clean.
func (r SensitiveData) Permits(l Location, h sensitivity.Held) bool {
	switch h.Class.Known() {
	case sensitivity.Clean:
		return true
	case sensitivity.UntracedText:
		if r.Untraced == UntracedAllowed {
			return true
		}
	}
	switch r.Allowed {
	case AllowedAny:
		return true
	case AllowedLocalPrivate, "":
		return l.Effective() != LocationExternal
	case AllowedLocal:
		return l.Effective() == LocationLocal
	}
	return false
}

var (
	// ErrSensitiveData is matched by every *RefusedError.
	ErrSensitiveData = errors.New("the model may not receive sensitive data")
	// ErrBudgetReached is returned for a call the agent's monthly budget does not cover.
	ErrBudgetReached = errors.New("the agent's monthly budget is used up")
	errSessionClosed = errors.New("the model session is closed")
)

// RefusedError is returned when a model may not have what it would be sent. Nothing was sent. It holds no data, so it can be logged and shown.
type RefusedError struct {
	// Why names what was read, and Reason says whether that is sensitive, could not be traced or stands in a history nobody recorded the state of.
	Why    string
	Reason Reason
	// Connection is the one that was refused, and Rule the rule in force.
	Connection Connection
	Rule       SensitiveData
}

func (e *RefusedError) Error() string {
	return fmt.Sprintf("%s: model %s, location %s: %s", ErrSensitiveData, e.Connection.Name, e.Connection.Location.Effective(), e.Why)
}

func (e *RefusedError) Unwrap() error { return ErrSensitiveData }

// MoveError tells a chat to go on with another connection, because the one in use may not have what the turn holds. Nothing of the turn was sent.
type MoveError struct {
	To  Connection
	Why string
}

func (e *MoveError) Error() string {
	return "the conversation goes on with model " + e.To.Name + ": " + e.Why
}

// ExplainRefusal is a *RefusedError in words for a person, or "" for any other error. Only someone who manages the instance's models is told what to change; anyone else is told to ask an administrator.
func ExplainRefusal(err error, manages bool) string {
	var r *RefusedError
	if !errors.As(err, &r) {
		return ""
	}
	where := "runs outside your network"
	switch r.Connection.Location {
	case LocationLocal:
		where = "runs on your own hardware"
	case LocationPrivate:
		where = "runs at a provider under your own contract"
	case LocationExternal:
	default:
		where = "has no location set and so counts as outside your network"
	}
	out := fmt.Sprintf("Marmot did not send this to %s, which %s. %s.", r.Connection.Name, where, strings.TrimRight(r.Why, "."))
	switch r.Reason {
	case ReasonUntraced:
		out += " What Marmot cannot trace to its catalog counts as sensitive."
	case ReasonUnrecorded:
		// Whoever reads this can put it right themselves
		return out + " It may hold sensitive data, so start a new conversation to go on with this model."
	}
	if !manages {
		return out + " Ask an administrator which models may receive sensitive data."
	}
	out += " To change this, open Settings > Models and connect a model that may receive sensitive data, check where this one runs"
	if r.Reason == ReasonUntraced {
		return out + " or stop treating what cannot be traced as sensitive."
	}
	return out + " or change where sensitive data may go."
}

// SetClassifier gives the gate what tells sensitive data from the rest. Until it is set everything counts as sensitive.
func (s *Service) SetClassifier(c sensitivity.Classifier) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.classifier = c
}

// sensitiveData is the rule in force.
func (s *Service) sensitiveData(ctx context.Context) (SensitiveData, error) {
	var r SensitiveData
	if _, err := s.settings.Get(ctx, SensitiveDataKey, &r); err != nil {
		return SensitiveData{}, fmt.Errorf("reading where sensitive data may go: %w", err)
	}
	return r, nil
}

var _ Gate = (*Service)(nil)

// Open implements Gate. It does not yet move a context to another connection, so what the connection in use may not have is refused, and Planning and Fallback are not used.
func (s *Service) Open(ctx context.Context, o Opening) (Session, error) {
	purpose, ok := o.Use.purpose()
	if !ok {
		return nil, fmt.Errorf("unknown use of a model %q", o.Use)
	}
	if o.BudgetUSD != nil {
		// Refused rather than left unenforced
		return nil, errors.New("budgets are not supported yet")
	}
	res, err := s.Resolve(ctx, purpose, o.Run)
	if err != nil {
		return nil, err
	}
	s.mu.RLock()
	classifier := s.classifier
	s.mu.RUnlock()
	n := &session{rule: s.sensitiveData, current: s.Get, classifier: classifier, conn: res.Connection, log: o.Log, holds: opened(o)}

	var system strings.Builder
	held := n.holds
	for _, p := range o.System {
		system.WriteString(p.Text)
		held = held.With(n.classify(ctx, p.From))
	}
	if err := n.admit(ctx, held); err != nil {
		return nil, err
	}
	scope := o.Scope
	if o.Use != UseChat {
		scope = cmp.Or(scope, uuid.NewString())
	}
	if n.chat, err = res.Model.Chat(scope, system.String(), o.Tools, o.History); err != nil {
		return nil, err
	}
	return n, nil
}

// opened is what a context holds before anything is added to it. Only one that is new, with no history and nothing said of it, starts clean.
func opened(o Opening) sensitivity.Held {
	if o.Holds == (sensitivity.Held{}) && len(o.History) == 0 {
		return sensitivity.Held{Class: sensitivity.Clean}
	}
	h := o.Holds
	h.Class = h.Class.Known()
	if h.Class == sensitivity.Unknown && h.Why == "" {
		h.Why = "Marmot has no record of what this held before"
	}
	return h
}

// session is a context on one connection.
type session struct {
	rule func(context.Context) (SensitiveData, error)
	// current reads a connection as it is now.
	current    func(ctx context.Context, id string) (*Connection, error)
	classifier sensitivity.Classifier
	// conn is the connection as it was opened, with the least trusted location it has had since: what is declared later may be about another address than the one in use.
	conn Connection
	chat llm.Chat
	log  DecisionLog
	// holds is what the context holds, which is only what was sent.
	holds sensitivity.Held
	// logged is the worst class whose going out was logged, so each is logged once.
	logged sensitivity.Held
	closed bool
}

// classify says what one piece adds. An answer that is not clean always comes with a reason.
func (n *session) classify(ctx context.Context, o sensitivity.Origin) sensitivity.Held {
	if n.classifier == nil {
		return sensitivity.Held{Class: sensitivity.Sensitive, Why: "Marmot has nothing to tell sensitive data by"}
	}
	h := n.classifier.Classify(ctx, o)
	h.Class = h.Class.Known()
	if h.Class != sensitivity.Clean && h.Why == "" {
		h.Why = "Used something Marmot could not trace to its catalog"
	}
	return h
}

// admit lets the context hold held, or returns a *RefusedError and leaves it as it was. The rule and the connection's location are read each time, so tightening either, or deleting the connection, reaches a run under way.
func (n *session) admit(ctx context.Context, held sensitivity.Held) error {
	// A cancelled context also fails every lookup, which would pass for sensitive data
	if err := ctx.Err(); err != nil {
		return err
	}
	rule, err := n.rule(ctx)
	if err != nil {
		return err
	}
	now, err := n.current(ctx, n.conn.ID)
	if err != nil {
		return fmt.Errorf("checking where model %s runs: %w", n.conn.Name, err)
	}
	if now.Location.lessTrusted(n.conn.Location) {
		n.conn.Location = now.Location
	}
	reason := ReasonSensitive
	switch {
	case held.Class == sensitivity.UntracedText:
		reason = ReasonUntraced
	// Not for a piece that brings it into a context whose state is known, which a new conversation would not help
	case held.Class == sensitivity.Unknown && n.holds.Class == sensitivity.Unknown:
		reason = ReasonUnrecorded
	}
	if !rule.Permits(n.conn.Location, held) {
		n.decided(ctx, Decision{Kind: DecisionRefused, Reason: reason, Why: held.Why, From: n.conn, Slot: SlotRun})
		return &RefusedError{Why: held.Why, Reason: reason, Connection: n.conn, Rule: rule}
	}
	n.holds = held
	// The zero value reads as unknown, so what was logged starts from clean
	if n.logged.Class == "" {
		n.logged.Class = sensitivity.Clean
	}
	if worse := n.logged.With(held); worse != n.logged {
		n.logged = worse
		n.decided(ctx, Decision{Kind: DecisionAllowed, Reason: reason, Why: held.Why, From: n.conn, To: n.conn, Slot: SlotRun})
	}
	return nil
}

func (n *session) decided(ctx context.Context, d Decision) {
	if n.log != nil {
		n.log.Decided(ctx, d)
	}
}

func (n *session) Send(ctx context.Context, t Turn, onText func(string)) (*llm.Reply, error) {
	if n.closed {
		return nil, errSessionClosed
	}
	held := n.holds
	var text strings.Builder
	for _, p := range t.Text {
		text.WriteString(p.Text)
		held = held.With(n.classify(ctx, p.From))
	}
	turn := llm.Turn{}
	for _, r := range t.Results {
		turn.Results = append(turn.Results, r.ToolResult)
		held = held.With(n.classify(ctx, r.From))
	}
	turn.Text = text.String()
	if err := n.admit(ctx, held); err != nil {
		return nil, err
	}
	if onText == nil {
		return n.chat.Send(ctx, turn)
	}
	return n.chat.SendStream(ctx, turn, onText)
}

func (n *session) Planning(context.Context) error { return nil }

func (n *session) Connection() Connection { return n.conn }

func (n *session) Holds() sensitivity.Held { return n.holds }

func (n *session) History() (json.RawMessage, error) { return n.chat.History() }

func (n *session) TrimResults(trim func(llm.PastResult) (string, bool)) { n.chat.TrimResults(trim) }

func (n *session) Close(context.Context) { n.closed = true }
