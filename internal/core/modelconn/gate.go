package modelconn

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelusage"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Gate is the way to a language model. It checks where every piece of text came from before any of it is sent, so what a model may not have never leaves Marmot. *Service implements it.
type Gate interface {
	// Open starts or continues a context on the connection o names, or on the one the rule continues on when that one may not have what the context already holds. It returns a *RefusedError when neither may, and a *SlotError when a connection o names is gone.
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
	// Run is the connection asked for; empty means the default for Use. Planning and Fallback are for an agent's run only and empty when it names none: Planning then follows the instance's default, and there is no fallback.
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
	// BudgetUSD is the agent's monthly budget, nil for none. Only an agent has one.
	BudgetUSD *float64
	// Log hears every decision. It may be nil.
	Log DecisionLog
}

// Session is one context on a model. It is used by one goroutine at a time.
type Session interface {
	// Send classifies every piece, decides, and only then calls the model. A refused turn is not part of the context, and nothing of it has left Marmot. onText may be nil.
	//
	// What the connection in use may not have goes to the one the rule continues on, with everything said so far. A chat is not moved but told to (*MoveError), because its history is kept in one protocol's own form. A run whose model fails goes on with its fallback, except after a refusal, a rate limit, a time-out or a budget. A call the model's server could not read (llm.UnreadableCall) is the caller's to send once more.
	Send(ctx context.Context, t Turn, onText func(string)) (*llm.Reply, error)
	// Planning makes the planning connection answer from the next call on, once in a run. again is true when it did: the last reply is then forgotten, so nothing in it may be run, and the turn it answered has to be sent again for the planning model to decide. It is false when there is no planning model or it may not have or cannot hold what the run holds, which the log says, and the reply stands.
	Planning(ctx context.Context) (again bool, err error)
	// Connection is the one that answers the next call.
	Connection() Connection
	// Holds is what to store with the context. It counts only what was sent.
	Holds() sensitivity.Held
	// Classify is what text from o would add to what the context holds, without sending any.
	Classify(ctx context.Context, o sensitivity.Origin) sensitivity.Held
	History() (json.RawMessage, error)
	// TrimResults shortens results already in the context. trim may only cut and mark what it cut, because what it returns is not classified. It may be asked about a result more than once and must answer the same.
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

var (
	// ErrSensitiveData is matched by every *RefusedError.
	ErrSensitiveData = errors.New("the model may not receive sensitive data")
	// ErrBudgetReached is returned for a call the agent's monthly budget does not cover.
	ErrBudgetReached = modelusage.ErrBudgetReached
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
	// ContinueOn says why the connection the rule continues on was not used either. It is empty when the rule names no other one.
	ContinueOn string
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

// SlotError is returned when a connection an agent names is no longer connected. It matches ErrNotFound.
type SlotError struct {
	Slot Slot
	Err  error
}

func (e *SlotError) Error() string { return fmt.Sprintf("the %s model: %v", e.Slot, e.Err) }

func (e *SlotError) Unwrap() error { return e.Err }

// UnpricedError is returned for a call that counts against a budget on a connection with no price. It matches modelusage.ErrNoPrice.
type UnpricedError struct{ Connection Connection }

func (e *UnpricedError) Error() string {
	return fmt.Sprintf("model %s: %v", e.Connection.Name, modelusage.ErrNoPrice)
}

func (e *UnpricedError) Unwrap() error { return modelusage.ErrNoPrice }

// FallbackError is returned when a run's model failed and its fallback did not save the run. Its text says why both failed and repeats nothing a server said, which may quote what it was sent.
type FallbackError struct {
	// From is the connection that failed first, and To the fallback.
	From, To Connection
	// First and Second are what the two calls returned. Second is nil when the fallback was not used.
	First, Second error
	firstWhy      string
	secondWhy     string
}

func (e *FallbackError) Error() string {
	if e.Second == nil {
		return fmt.Sprintf("%s failed: %s. The fallback model %s was not used: %s", e.From.Name, e.firstWhy, cmp.Or(e.To.Name, "named"), e.secondWhy)
	}
	return fmt.Sprintf("%s failed: %s. The fallback model %s failed too: %s", e.From.Name, e.firstWhy, e.To.Name, e.secondWhy)
}

func (e *FallbackError) Unwrap() []error {
	if e.Second == nil {
		return []error{e.First}
	}
	return []error{e.First, e.Second}
}

// ExplainRefusal is a *RefusedError in words for a person, or "" for any other error. A budget that is reached and a model with no price to hold to one are told the same way. Only someone who manages the instance's models is told what to change; anyone else is told to ask an administrator.
func ExplainRefusal(err error, manages bool) string {
	var budget *modelusage.BudgetError
	if errors.As(err, &budget) {
		if budget.SpentUSD+budget.NeededUSD <= budget.BudgetUSD {
			return fmt.Sprintf("Other calls of the agent may still need what is left of its monthly limit of $%.2f. It can run again once they end.", budget.BudgetUSD)
		}
		return fmt.Sprintf("The agent's monthly limit of $%.2f does not cover another call. It can run again from %s, or as soon as its limit is raised.", budget.BudgetUSD, budget.Until.Format("2 January 2006"))
	}
	var unpriced *UnpricedError
	if errors.As(err, &unpriced) {
		out := fmt.Sprintf("Model %s has no price, so Marmot cannot tell what the agent spends and hold it to its monthly limit.", unpriced.Connection.Name)
		if !manages {
			return out + " Ask an administrator to set the model's prices, or remove the agent's monthly limit."
		}
		return out + " Set its prices in Settings > Models, 0 for a model that costs nothing, or remove the agent's monthly limit."
	}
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
		where = "may run outside your network"
		if manages {
			where = "has no location set and so counts as outside your network"
		}
	}
	withheld := r.Connection.PrivateData == PrivateDataWithheld
	if withheld {
		where = "is set not to be sent private data"
	}
	out := fmt.Sprintf("Marmot did not send this to %s, which %s. %s.", r.Connection.Name, where, strings.TrimRight(r.Why, "."))
	switch r.Reason {
	case ReasonUntraced:
		out += " Marmot cannot tell whether that is personal or confidential, so it does not send it there."
	case ReasonUnrecorded:
		// Whoever reads this can put it right themselves
		return out + " It may hold sensitive data, so start a new conversation to go on with this model."
	}
	if !manages && r.Reason == ReasonUntraced {
		return out + " An administrator of Marmot can allow it."
	}
	if !manages {
		return out + " Ask an administrator of Marmot to let this model read personal and confidential data, or to connect one that may."
	}
	if r.ContinueOn != "" {
		out += " " + r.ContinueOn + "."
	}
	if withheld {
		return out + " To change this, open Settings > Models and connect a model that may receive it, or untick Don't send private data to this model."
	}
	out += " To change this, open Settings > Models and connect a model that may receive sensitive data, check where this one runs"
	if r.Reason == ReasonUntraced {
		return out + " or stop treating what cannot be traced as sensitive."
	}
	return out + " or change where sensitive data may go."
}

// SetClassifier gives the gate what tells sensitive data from the rest. Until it is set the gate has no catalog, so all it would have to look up counts as sensitive; with nil everything does.
func (s *Service) SetClassifier(c sensitivity.Classifier) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.classifier = c
}
