package modelconn

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelusage"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

var _ Gate = (*Service)(nil)

// Open implements Gate.
func (s *Service) Open(ctx context.Context, o Opening) (Session, error) {
	purpose, ok := o.Use.purpose()
	if !ok {
		return nil, fmt.Errorf("unknown use of a model %q", o.Use)
	}
	if o.Use != UseAgent && (o.Planning != "" || o.Fallback != "" || o.BudgetUSD != nil) {
		return nil, errors.New("only an agent's run has a planning model, a fallback model and a budget")
	}
	res, err := s.Resolve(ctx, purpose, o.Run)
	if o.Run != "" && errors.Is(err, ErrNotFound) {
		return nil, &SlotError{Slot: SlotRun, Err: err}
	}
	if err != nil {
		return nil, err
	}
	for _, named := range []struct {
		slot Slot
		id   string
	}{{SlotPlanning, o.Planning}, {SlotFallback, o.Fallback}} {
		if named.id == "" {
			continue
		}
		if _, err := s.Get(ctx, named.id); errors.Is(err, ErrNotFound) {
			return nil, &SlotError{Slot: named.slot, Err: err}
		} else if err != nil {
			return nil, err
		}
	}
	return s.open(ctx, o, purpose, res, s.Get)
}

// open starts a session on res. current reads a connection as it is now.
func (s *Service) open(ctx context.Context, o Opening, purpose Purpose, res *Resolved, current func(context.Context, string) (*Connection, error)) (*session, error) {
	s.mu.RLock()
	classifier := s.classifier
	s.mu.RUnlock()
	n := &session{
		svc: s, current: current, classifier: classifier, log: o.Log, use: o.Use, purpose: purpose,
		scope: o.Scope, tools: o.Tools, conn: res.Connection, slot: SlotRun, holds: opened(o),
		planning: o.Planning, fallback: o.Fallback, used: map[string]bool{res.Connection.ID: true}, budget: o.BudgetUSD,
	}
	if o.Use != UseChat {
		n.scope = cmp.Or(n.scope, uuid.NewString())
	}
	if o.Use == UseAgent && n.planning == "" {
		d, err := s.storedDefaults(ctx)
		if err != nil {
			return nil, err
		}
		n.planning, n.planningIsDefault = cmp.Or(s.fixedDefaults().PlanningModelID, d.PlanningModelID), true
	}
	if s.usage != nil {
		n.usage = s.usage.Open(modelusage.Subject{Use: string(o.Use), UserID: o.Subject.UserID, ConversationID: o.Subject.ConversationID, TurnID: o.Subject.TurnID, TaskID: o.Subject.TaskID, RunID: o.Subject.RunID})
	} else if n.budget != nil {
		return nil, errors.New("there is no ledger to hold a budget with")
	}

	var system strings.Builder
	held := n.holds
	for _, p := range o.System {
		system.WriteString(p.Text)
		held = held.With(n.Classify(ctx, p.From))
	}
	n.system = system.String()
	other, err := n.place(ctx, held, tokens(n.size(nil, llm.Turn{})))
	if err != nil {
		return nil, err
	}
	if other != nil {
		res = other
	}
	n.before = len(o.History)
	if n.chat, err = res.Model.Chat(n.scope, n.system, n.tools, o.History); err != nil {
		return nil, err
	}
	if other != nil {
		from := n.conn
		n.become(other, SlotSensitive)
		n.switched(ctx, from, held)
	}
	n.commit(ctx, held)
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

// session is a context, on one connection at a time.
type session struct {
	svc *Service
	// current reads a connection as it is now.
	current    func(ctx context.Context, id string) (*Connection, error)
	classifier sensitivity.Classifier
	log        DecisionLog
	use        Use
	purpose    Purpose
	scope      string
	system     string
	tools      []llm.ToolDef

	// conn is the connection as it was opened, with the least trusted location and the strictest PrivateData it has had since: what is declared later may be about another address than the one in use.
	conn Connection
	slot Slot
	chat llm.Chat
	// past is what was said and answered, for the next model to go on from. A chat has none, because the gate cannot read the history it began with, so before is about how many bytes that and what was said since take.
	past   []llm.Exchange
	before int
	// counted is how many tokens the server says everything so far takes, or 0 when it is not known.
	counted int

	// holds is what the context holds, which is only what was sent.
	holds sensitivity.Held
	// logged is the worst class whose going out was logged, so each is logged once.
	logged sensitivity.Held

	planning          string
	planningIsDefault bool
	fallback          string
	// used are the connections this session has used, which its fallback may not be.
	used map[string]bool
	// failed is what made the fallback take over, and nil until it has.
	failed *failure
	// answered is whether the connection in use has answered since it took over.
	answered bool
	// garbled is how many calls in a row ended with a tool call the model's server could not read.
	garbled int

	usage  *modelusage.Session
	budget *float64
	// unrecorded is a call the ledger did not take, which has to be in it before a budget is asked again.
	unrecorded *unrecorded
	closed     bool
}

// failure is a connection's failed call.
type failure struct {
	conn Connection
	why  string
	err  error
}

// keeps reports whether the session keeps its own record of what was said and moves between connections by itself.
func (n *session) keeps() bool { return n.use == UseAgent || n.use == UseDraft }

// Classify says what one piece adds. An answer that is not clean always comes with a reason.
func (n *session) Classify(ctx context.Context, o sensitivity.Origin) sensitivity.Held {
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

// reason is why a context that holds held is not free to go anywhere.
func (n *session) reason(held sensitivity.Held) Reason {
	switch {
	case held.Class == sensitivity.UntracedText:
		return ReasonUntraced
	// Not for a piece that brings it into a context whose state is known, which a new conversation would not help
	case held.Class == sensitivity.Unknown && n.holds.Class == sensitivity.Unknown:
		return ReasonUnrecorded
	}
	return ReasonSensitive
}

// place finds where a context that holds held may go: nil when the connection in use may have it, the connection to go on with when that one may not, and a *RefusedError when neither may. The rule, the connection's location and its PrivateData are read each time, so tightening either, or deleting the connection, reaches a run under way.
func (n *session) place(ctx context.Context, held sensitivity.Held, need int) (*Resolved, error) {
	// A cancelled context also fails every lookup, which would pass for sensitive data
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	rule, err := n.svc.sensitiveData(ctx)
	if err != nil {
		return nil, err
	}
	now, err := n.current(ctx, n.conn.ID)
	if err != nil {
		return nil, fmt.Errorf("checking where model %s runs: %w", n.conn.Name, err)
	}
	if now.Location.lessTrusted(n.conn.Location) {
		n.conn.Location = now.Location
	}
	if now.PrivateData.stricter(n.conn.PrivateData) {
		n.conn.PrivateData = now.PrivateData
	}
	if rule.Permits(n.conn, held) {
		return nil, nil //nolint:nilnil // nil is the documented answer for staying
	}
	refused := &RefusedError{Why: held.Why, Reason: n.reason(held), Connection: n.conn, Rule: rule}
	if rule.ContinueOn != "" && rule.ContinueOn != n.conn.ID && n.use != UseTest {
		other, why, err := n.target(ctx, rule.ContinueOn, held, need, len(n.past) > 0)
		if err != nil {
			return nil, err
		}
		if why == "" {
			return other, nil
		}
		name := "the model chosen for that"
		if other != nil {
			name = other.Connection.Name
		}
		refused.ContinueOn = fmt.Sprintf("It could not go on with %s instead: %s", name, why)
	}
	d := Decision{Kind: DecisionRefused, Reason: refused.Reason, Why: held.Why, From: n.conn, Slot: n.slot}
	n.decided(ctx, d)
	if n.use != UseChat {
		n.svc.Refused(ctx, d)
	}
	return nil, refused
}

const cannotGoOn = "it cannot go on from what another model began"

// target is the connection id if a context that holds held and takes about need tokens can go on there, otherwise why not in words. began says that something was said already, which the model has to be able to go on from.
func (n *session) target(ctx context.Context, id string, held sensitivity.Held, need int, began bool) (*Resolved, string, error) {
	if n.failed != nil && n.failed.conn.ID == id {
		return nil, "it failed earlier in this run", nil
	}
	res, err := n.svc.resolveID(ctx, n.purpose, id)
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	if errors.Is(err, ErrNotFound) {
		return nil, "it is no longer connected", nil
	}
	if err != nil {
		log.Warn().Err(err).Str("model", id).Msg("Could not set up a model to go on with")
		return nil, "it could not be set up", nil
	}
	c := res.Connection
	// Read after the connection, so what is checked is what is used
	rule, err := n.svc.sensitiveData(ctx)
	if err != nil {
		return nil, "", err
	}
	if !rule.Permits(c, held) {
		return res, "it may not receive what this holds", nil
	}
	if began {
		if _, ok := res.Model.(llm.SeededModel); !ok {
			return res, cannotGoOn, nil
		}
	}
	if window := n.svc.window(ctx, c, need); window > 0 && need+ReplyTokens(c) > window {
		return res, "its context window is too small for what this holds", nil
	}
	return res, "", nil
}

// begin opens the context on res with past in it, and makes res the connection in use.
func (n *session) begin(res *Resolved, slot Slot, past []llm.Exchange) error {
	var (
		chat llm.Chat
		err  error
	)
	seeded, ok := res.Model.(llm.SeededModel)
	switch {
	case len(past) == 0:
		chat, err = res.Model.Chat(n.scope, n.system, n.tools, nil)
	case ok:
		chat, err = seeded.Seed(n.scope, n.system, n.tools, past)
	default:
		err = errors.New("the model cannot go on from what another one began")
	}
	if err != nil {
		return fmt.Errorf("going on with model %s: %w", res.Connection.Name, err)
	}
	n.chat, n.past = chat, past
	n.become(res, slot)
	return nil
}

// become makes res the connection in use.
func (n *session) become(res *Resolved, slot Slot) {
	n.conn, n.slot = res.Connection, slot
	n.used[res.Connection.ID] = true
	n.counted, n.garbled, n.answered = 0, 0, false
}

// switched logs that the connection in use took over because from may not have what the context holds, in place of the sensitive data going out.
func (n *session) switched(ctx context.Context, from Connection, held sensitivity.Held) {
	n.logged = n.wasLogged().With(held)
	n.decided(ctx, Decision{Kind: DecisionSwitched, Reason: n.reason(held), Why: held.Why, From: from, To: n.conn, Slot: n.slot})
}

func (n *session) wasLogged() sensitivity.Held {
	// The zero value reads as unknown, so what was logged starts from clean
	return sensitivity.Held{Class: cmp.Or(n.logged.Class, sensitivity.Clean), Why: n.logged.Why}
}

// commit makes held what the context holds, just before it is sent.
func (n *session) commit(ctx context.Context, held sensitivity.Held) {
	reason := n.reason(held)
	n.holds = held
	was := n.wasLogged()
	if n.logged = was.With(held); n.logged != was {
		n.decided(ctx, Decision{Kind: DecisionAllowed, Reason: reason, Why: held.Why, From: n.conn, To: n.conn, Slot: n.slot})
	}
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
		held = held.With(n.Classify(ctx, p.From))
	}
	turn := llm.Turn{}
	for _, r := range t.Results {
		turn.Results = append(turn.Results, r.ToolResult)
		held = held.With(n.Classify(ctx, r.From))
	}
	turn.Text = text.String()

	need := n.need(turn)
	if !n.keeps() {
		// The assistant shortens a chat's history to the window of the model it moves to
		need = tokens(n.size(nil, llm.Turn{}))
	}
	other, err := n.place(ctx, held, need)
	if err != nil {
		return nil, err
	}
	switch {
	case other == nil:
	case n.keeps():
		from := n.conn
		if err := n.begin(other, SlotSensitive, n.past); err != nil {
			return nil, err
		}
		n.switched(ctx, from, held)
	default:
		n.decided(ctx, Decision{Kind: DecisionSwitched, Reason: n.reason(held), Why: held.Why, From: n.conn, To: other.Connection, Slot: SlotSensitive})
		return nil, &MoveError{To: other.Connection, Why: held.Why}
	}
	reply, err := n.try(ctx, turn, held, onText)
	if err != nil {
		return n.recover(ctx, turn, held, err)
	}
	return reply, nil
}

// contextStop is how Claude ends a reply that ran into the end of its context window.
const contextStop = "model_context_window_exceeded"

// replyRoom is how many tokens have to be left for the reply before a call is made. Below that it would be cut off at once.
const replyRoom = 1024

// try makes one call to the connection in use. What it returns an error for is not part of the context, although the model may have been sent it.
func (n *session) try(ctx context.Context, turn llm.Turn, held sensitivity.Held, onText func(string)) (*llm.Reply, error) {
	// The assistant shortens its own history to fit, and a test is a few words
	if n.keeps() {
		// Not every server refuses what is too long: Ollama drops the oldest messages and answers
		need := n.need(turn)
		if window := n.svc.window(ctx, n.conn, need); window > 0 && need+replyRoom > window {
			return nil, fmt.Errorf("%w: model %s has a window of %d tokens and this takes about %d", llm.ErrContextOverflow, n.conn.Name, window, need)
		}
	}
	if err := n.reserve(ctx, turn); err != nil {
		return nil, err
	}
	n.commit(ctx, held)
	var (
		reply    *llm.Reply
		err      error
		streamed int
		refused  error
	)
	// Each reply is paid for, so one that is asked for again is recorded and the budget asked anew
	asking := llm.WithBeforeAgain(ctx, func(brokeOff error) error {
		n.record(ctx, turn, nil, brokeOff, streamed)
		streamed = 0
		refused = n.reserve(ctx, turn)
		return refused
	})
	if onText == nil {
		reply, err = n.chat.Send(asking, turn)
	} else {
		reply, err = n.chat.SendStream(asking, turn, func(s string) { streamed += len(s); onText(s) })
	}
	if refused == nil {
		n.record(ctx, turn, reply, err, streamed)
	}
	if err != nil {
		if llm.UnreadableCall(err) {
			n.garbled++
		}
		return nil, err
	}
	if n.keeps() && reply.Stop == llm.StopOther && reply.Detail == contextStop {
		return nil, fmt.Errorf("%w: model %s stopped at the end of it", llm.ErrContextOverflow, n.conn.Name)
	}
	n.garbled, n.answered = 0, true
	n.counted = 0
	// A server that left out the oldest messages counted only the rest
	if reply.Usage.Input > 0 && reply.CutFrom == 0 {
		n.counted = int(reply.Usage.Input + reply.Usage.Output)
	}
	if n.keeps() {
		kept := *reply
		kept.Calls = slices.Clone(reply.Calls)
		n.past = append(n.past, llm.Exchange{Turn: turn, Reply: kept})
	} else {
		n.before += turnSize(turn) + replySize(*reply)
	}
	return reply, nil
}

// recover sends the turn that failed with err to the fallback, when the failure is one it is for.
func (n *session) recover(ctx context.Context, turn llm.Turn, held sensitivity.Held, err error) (*llm.Reply, error) {
	if ctx.Err() != nil {
		return nil, err
	}
	if n.failed != nil {
		if n.slot != SlotFallback {
			return nil, err
		}
		// The first time its server cannot read a call is the caller's to send again, as with any model
		if n.answered && n.garbled == 1 && llm.UnreadableCall(err) {
			return nil, err
		}
		return nil, n.both(err)
	}
	reason := n.fallsBack(err)
	if reason == "" || n.fallback == "" {
		return nil, err
	}
	first := &failure{conn: n.conn, why: inWords(err), err: err}
	res, why, targetErr := n.fallbackTarget(ctx, held, n.need(turn))
	if targetErr != nil {
		return nil, err
	}
	if why == "" {
		if beginErr := n.begin(res, SlotFallback, n.past); beginErr != nil {
			why = cannotGoOn
		}
	}
	if why != "" {
		n.decided(ctx, Decision{Kind: DecisionFallback, Reason: reason, Why: fmt.Sprintf("%s failed: %s. The fallback model was not used: %s", first.conn.Name, first.why, why), From: first.conn, Slot: n.slot})
		out := &FallbackError{From: first.conn, First: err, firstWhy: first.why, secondWhy: why}
		if res != nil {
			out.To = res.Connection
		}
		return nil, out
	}
	n.failed = first
	n.decided(ctx, Decision{Kind: DecisionFallback, Reason: reason, Why: fmt.Sprintf("%s failed: %s", first.conn.Name, first.why), From: first.conn, To: n.conn, Slot: SlotFallback})
	// That was said to the model that failed, of a reply this one never gave
	turn.Text = strings.TrimPrefix(turn.Text, llm.CallAgain)
	reply, err := n.try(ctx, turn, held, nil)
	if err != nil {
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, n.both(err)
	}
	// The run paid for what the first model broke off as well
	whole := *reply
	whole.Broken = append(llm.Broken(first.err), reply.Broken...)
	return &whole, nil
}

func (n *session) fallbackTarget(ctx context.Context, held sensitivity.Held, need int) (*Resolved, string, error) {
	if n.used[n.fallback] {
		return nil, "it was already used in this run", nil
	}
	return n.target(ctx, n.fallback, held, need, len(n.past) > 0)
}

func (n *session) both(err error) error {
	return &FallbackError{From: n.failed.conn, To: n.conn, First: n.failed.err, Second: err, firstWhy: n.failed.why, secondWhy: inWords(err)}
}

// fallsBack is the reason a failed call goes to the fallback, or "" when it does not: when the model was only busy or slow, when nothing was wrong with the model, and the first time its server could not read a tool call.
func (n *session) fallsBack(err error) Reason {
	switch {
	case errors.Is(err, llm.ErrContextOverflow):
		return ReasonContextTooSmall
	case llm.UnreadableCall(err):
		if n.garbled < 2 {
			return ""
		}
		return ReasonUnreadableCalls
	case errors.Is(err, llm.ErrRateLimited), errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled),
		// A server that refuses a history another model began ends the switch: there is no third model
		errors.Is(err, llm.ErrSeedRefused),
		errors.Is(err, modelusage.ErrBudgetReached), errors.Is(err, modelusage.ErrNoPrice), errors.Is(err, errLedger):
		return ""
	}
	return ReasonProviderError
}

// Cause is why a call to a model failed, for a log: without anything the server said, since that may repeat what it was sent.
func Cause(err error) string { return inWords(err) }

// inWords is why a call failed, without anything the server said, since that may repeat what it was sent.
func inWords(err error) string {
	var status *llm.StatusError
	var signIn *llm.FederationError
	switch {
	case errors.As(err, &signIn):
		return "Marmot could not sign in to its provider"
	case errors.Is(err, llm.ErrContextOverflow):
		return "the request did not fit its context window"
	case llm.UnreadableCall(err):
		return "it wrote a tool call its own server could not read"
	case errors.Is(err, llm.ErrSeedRefused):
		return "its server did not accept what another model began"
	case errors.Is(err, llm.ErrRateLimited):
		return "it was too busy to answer"
	case errors.Is(err, context.DeadlineExceeded):
		return "it did not answer in time"
	case errors.Is(err, modelusage.ErrBudgetReached):
		return "what is left of the agent's monthly limit does not cover the call"
	case errors.Is(err, modelusage.ErrNoPrice):
		return "it has no price, so its cost cannot be held to the agent's monthly limit"
	case errors.Is(err, errLedger):
		return "Marmot could not check the agent's monthly limit"
	case llm.BrokeOff(err):
		return "its server broke its replies off"
	case errors.As(err, &status):
		return fmt.Sprintf("its server answered with an error (status %d)", status.StatusCode)
	case errors.Is(err, llm.ErrNotAModelAPI):
		return "the answer was not one from a model's API"
	}
	return "it could not be reached, or its answer could not be read"
}

func (n *session) Planning(ctx context.Context) (bool, error) {
	if n.closed {
		return false, errSessionClosed
	}
	id := n.planning
	if id == "" || n.failed != nil {
		return false, nil
	}
	if id == n.conn.ID {
		n.planning = ""
		return false, nil
	}
	past, turn := n.past, llm.Turn{}
	if len(past) > 0 {
		past, turn = past[:len(past)-1:len(past)-1], past[len(past)-1].Turn
	}
	res, why, err := n.target(ctx, id, n.holds, tokens(n.size(past, turn)), len(past) > 0)
	if err != nil {
		return false, err
	}
	n.planning = ""
	if res == nil && !n.planningIsDefault {
		if _, err := n.svc.Get(ctx, id); errors.Is(err, ErrNotFound) {
			return false, &SlotError{Slot: SlotPlanning, Err: err}
		}
	}
	from := n.conn
	if why == "" {
		if err := n.begin(res, SlotPlanning, past); err != nil {
			why = cannotGoOn
		}
	}
	if why != "" {
		n.decided(ctx, Decision{Kind: DecisionPlanning, Why: "The planning model was not used: " + why, From: from, Slot: n.slot})
		return false, nil
	}
	n.decided(ctx, Decision{Kind: DecisionPlanning, Why: "The run is about to make a change", From: from, To: n.conn, Slot: SlotPlanning})
	return true, nil
}

// size is how many bytes the context takes with past and turn in it.
func (n *session) size(past []llm.Exchange, turn llm.Turn) int {
	// EstimateTokens also counts the tools' schemas, so it is turned back into bytes
	size := llm.EstimateTokens(n.system, n.tools)*7/2 + turnSize(turn)
	for _, e := range past {
		size += turnSize(e.Turn) + replySize(e.Reply)
	}
	return size
}

func turnSize(t llm.Turn) int {
	size := len(t.Text)
	for _, r := range t.Results {
		size += len(r.CallID) + len(r.Content)
	}
	return size
}

func replySize(r llm.Reply) int {
	size := len(r.Text)
	for _, c := range r.Calls {
		size += len(c.ID) + len(c.Name) + len(c.Input)
	}
	return size
}

// tokens is about how many tokens size bytes are, counted as llm.EstimateTokens does.
func tokens(size int) int { return (size*2 + 6) / 7 }

// need is about how many tokens everything takes once turn is added: what the server counted of what came before when it said, and an estimate of the rest.
func (n *session) need(turn llm.Turn) int {
	if n.counted > 0 {
		return n.counted + tokens(turnSize(turn))
	}
	return tokens(n.before + n.size(n.past, turn))
}

func (n *session) Connection() Connection { return n.conn }

func (n *session) Holds() sensitivity.Held { return n.holds }

func (n *session) History() (json.RawMessage, error) { return n.chat.History() }

func (n *session) TrimResults(trim func(llm.PastResult) (string, bool)) {
	n.chat.TrimResults(trim)
	n.counted = 0
	// The session's own record too, or the next model would be sent the results whole
	age := 0
	for i := len(n.past) - 1; i >= 0; i-- {
		results := slices.Clone(n.past[i].Turn.Results)
		for j, r := range results {
			tool := ""
			if i > 0 {
				for _, c := range n.past[i-1].Reply.Calls {
					if c.ID == r.CallID {
						tool = c.Name
					}
				}
			}
			if content, change := trim(llm.PastResult{CallID: r.CallID, Tool: tool, Content: r.Content, IsError: r.IsError, Age: age}); change {
				results[j].Content = content
			}
		}
		n.past[i].Turn.Results = results
		if len(results) > 0 {
			age++
		}
	}
}

func (n *session) Close(ctx context.Context) {
	n.closed = true
	if n.usage == nil {
		return
	}
	if err := n.usage.Close(ctx); err != nil {
		log.Warn().Err(err).Msg("Could not give back what a model session had reserved of a budget; it lapses by itself")
	}
}
