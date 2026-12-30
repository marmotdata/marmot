package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// ExtraTools offers the assistant tools from beside Marmot's own API, such as those of a service with approvals of its own. Every method is called with the person a turn acts for. The model reaches Defs' tools through Call and nothing else: Decide and Undo run only from the person's own approve, reject and undo requests. JoinTools makes one of several.
type ExtraTools interface {
	// Defs are the tools this person may be offered. One that takes the name of a tool the assistant already has is left out.
	Defs(ctx context.Context, c Caller) []llm.ToolDef
	// Call runs one of Defs' tools for the turn turnID, or asks for approval instead by returning an Action with its Ref set, which Marmot shows as a card. Of that action only Ref, Stays, Open, Body, Summary, Reason, Display, Destructive and ExpiresAt are read. The result beside an action is what the model hears when the action is Open or waits for someone else. ctx is marked as the assistant's (origin.IsAssistant), so nothing Call does passes for a decision of the person's. The result says where its text came from, and one that does not is untraced. What the call may use of the conversation is in c.Holds.
	Call(ctx context.Context, c Caller, turnID string, call llm.ToolCall) (modelconn.Result, *Action)
	// Decide approves or rejects the action behind ref and, when that was all it waited for, returns once it has run. An error means it was not decided and leaves the card open, so a ref already decided must be refused rather than run again. A *Refusal, ErrActionClosed, ErrReauthRequired and ErrNotFound reach the person as they are.
	Decide(ctx context.Context, c Caller, ref string, d Decision) (*ActionState, error)
	// Undo puts back the action behind ref, which said it can be undone. For an action that Stays it may return another, shown as a card of its own, when putting it back waits for approval too. A *Refusal, ErrUndoClosed and ErrReauthRequired reach the person as they are.
	Undo(ctx context.Context, c Caller, ref string) (*Action, error)
	// State is how actions stand now, by ref, for c to look at. It leaves out one that is gone or not theirs to see, and may return nil when every action's own card says enough.
	State(ctx context.Context, c Caller, refs []string) map[string]*ActionState
}

// Meaner is for ExtraTools that can tell from a person's message alone that it asks for one of their tools. Marmot then makes that call itself, with the person's own words, rather than leaving it to the model to think of. ok is false when there is any doubt, and nothing may have changed by the call before the person decides on its card.
type Meaner interface {
	Meant(ctx context.Context, c Caller, text string) (call llm.ToolCall, ok bool)
}

// Decision is what a person decided about an action, from their own request.
type Decision struct {
	Approve bool
	// Version names what the card showed them, for ExtraTools whose actions can change while they wait.
	Version string
	// Typed is what they typed to confirm it, where the card asks for that.
	Typed string
	// Reason is why they approve it, where the card asks for that.
	Reason string
	// DontAskAgain also approves changes like it in advance, where the card offered that.
	DontAskAgain bool
	// ShownInFull is set from chat when the message showed all of what the change would write: its Body, since Display shortens long values and leaves lines out.
	ShownInFull bool
	// By is who approves a change of a channel's conversation in a direct message: the person the caller is, held to nothing. The change is made as them, and all else of the turn as the caller, who hears only whether it worked.
	By *Caller
}

// ActionState is how an action from ExtraTools stands.
type ActionState struct {
	// Status is pending while it waits for the person asking and waiting while it waits for someone else, then running, done, failed, stale, rejected or expired.
	Status string
	// Result is what the model hears of it, as data, and From where that came from. Unset means it cannot be traced.
	Result string
	From   sensitivity.Origin
	// OutcomeUnknown is set beside failed when it may have been made all the same.
	OutcomeUnknown bool
	// UndoUnknown is set beside done when an undo of it was sent and may have been made.
	UndoUnknown bool
	CanUndo     bool
	ExpiresAt   time.Time
	DecidedAt   *time.Time
	UndoneAt    *time.Time
	// Details is what its card shows beyond Display, passed on as it is.
	Details any
}

// Refusal is why ExtraTools did not do what a person asked, with the HTTP status, code and words they are answered with.
type Refusal struct {
	Status  int
	Code    string
	Message string
}

func (r *Refusal) Error() string { return r.Message }

// methodTool stands in an action's method for one that belongs to ExtraTools, whose path is then the reference it is known by there.
const methodTool = "TOOL"

// WithTools adds tools from beside Marmot's API. Without them the assistant has only its own.
func (s *Service) WithTools(t ExtraTools) *Service {
	s.extras = t
	return s
}

// startingKey holds how a turn is told that what one of its tools works on is still starting.
type startingKey struct{}

// Starting tells the person whose turn ctx belongs to that name is starting, for ExtraTools whose call waits for it.
func Starting(ctx context.Context, name string) {
	if tell, ok := ctx.Value(startingKey{}).(func(string)); ok {
		tell(name)
	}
}

// extraTimeout bounds one request to ExtraTools a person made. It is longer than the longest change through a plugin tool takes to run and be recorded.
const extraTimeout = 3 * time.Minute

// extraTool runs a call to one of ExtraTools' tools. An approval it asks for is held as any change is, and carded reports that its card is shown. One that is Open or waits for someone else holds nothing up: the model hears the result beside it and goes on.
func (s *Service) extraTool(ctx, saveCtx context.Context, tr *transport, c Caller, convID, turnID, nonce string, call llm.ToolCall, rows *turnRows, sink Sink) (result modelconn.Result, action *Action, carded bool) {
	c.ConversationID = convID
	calling := context.WithValue(origin.WithAssistant(ctx), startingKey{}, func(name string) { sink.Event("starting", map[string]string{"name": name}) })
	r, asked := s.extras.Call(calling, c, turnID, call)
	if asked != nil && asked.Page != "" {
		s.offerOnce(ctx, saveCtx, convID, tr, asked.Page, asked.PageLabel, rows, sink)
		asked = nil
	}
	return s.extraCard(ctx, saveCtx, c, convID, nonce, call, r, asked, sink)
}

// extraCard holds the approval a call asked for, if it asked for one, and shows its card.
func (s *Service) extraCard(ctx, saveCtx context.Context, c Caller, convID, nonce string, call llm.ToolCall, r modelconn.Result, asked *Action, sink Sink) (result modelconn.Result, action *Action, carded bool) {
	r.CallID = call.ID
	if asked == nil {
		r.Content = llm.WrapData(nonce, truncate(r.Content, maxResultRunes))
		return r, nil, false
	}
	notHeld := toolResult(call, nonce, told("the change could not be held for approval"), true, byMarmot)
	if asked.Ref == "" {
		log.Error().Str("tool", call.Name).Msg("A tool asked for approval without a reference")
		return notHeld, nil, false
	}
	a := extraAction(call.Name, asked)
	c.ConversationID = convID
	// Asked as the person rather than from Call, since what they may do about it is theirs
	st := s.extras.State(ctx, c, []string{a.Ref})[a.Ref]
	if err := s.holdWith(saveCtx, c, convID, call.ID, a, st, sink); err != nil {
		return notHeld, nil, false
	}
	if !asked.Open && (!a.Stays || (st != nil && st.Status == ActionPending)) {
		return modelconn.Result{}, a, true
	}
	if r.Content == "" {
		r.Content, r.From = waitsForOthers, byMarmot
	}
	if st != nil && (st.Status == ActionPending || st.Status == ActionWaiting) && r.From.Kind == sensitivity.Untraced {
		// That it waits is Marmot's to say, so the model can go on without the plugin's words
		r.From = sensitivity.Origin{Kind: sensitivity.Derived, Source: planned, From: withoutLookup.Classify(ctx, r.From)}
	}
	r.Content = llm.WrapData(nonce, truncate(r.Content, maxResultRunes))
	return r, nil, true
}

// meant answers a message that ExtraTools say asks for one of their tools with that tool's card and words of its own, and no model. It reports false when nothing was shown, and the message then goes to the model as any other does. What the model has not heard yet, this message and its answer included, is held for the next one.
func (s *Service) meant(ctx context.Context, c Caller, convID string, state *claimed, turn modelconn.Turn, q *question, sess *session, sink Sink) bool {
	m, ok := s.extras.(Meaner)
	if !ok {
		return false
	}
	call, ok := m.Meant(ctx, c, q.text)
	if !ok || !sess.extra[call.Name] {
		return false
	}
	saveCtx := context.WithoutCancel(ctx)
	model, conn := sess.res.Model.Name(), sess.res.Connection
	if moved, err := s.store.movedConnection(saveCtx, convID, conn); err != nil || moved {
		// The person is told that the conversation runs elsewhere now when it is sent there
		return false
	}
	call.ID, c.Holds = "meant", state.holds
	s.audit(saveCtx, c.UserID, convID, "", "tool", map[string]any{"tool": call.Name})
	c.ConversationID = convID
	r, asked := s.extras.Call(origin.WithAssistant(ctx), c, "", call)
	if asked == nil || asked.Say == "" {
		log.Info().Str("conversation", convID).Str("tool", call.Name).Str("why", llm.RedactSecrets(shortReason(r.Content))).Msg("A tool a message asked for gave no card, so the message goes to the model")
		return false
	}
	if _, _, carded := s.extraCard(ctx, saveCtx, c, convID, state.nonce, call, r, asked, sink); !carded {
		return false
	}
	text := sanitize(asked.Say)
	if m, err := s.store.addMessage(saveCtx, convID, "assistant", map[string]string{"text": text, "model": model, "connection": conn.Name}, s.now()); err == nil {
		sink.Event("text", map[string]string{"text": text})
		sink.Event("message", m)
	}
	turnID := uuid.NewString()
	pending := append(heldFrom(turn.Results), held{
		Content: joined(turn.Text) + "\n\n(Marmot called " + call.Name + " for this message itself, and showed the card with these words:)\n" + llm.WrapData(state.nonce, text) + "\n\n",
		From:    label(together(ctx, fromOf(ctx, turn.Text), titleOrigin(extraAction(call.Name, asked), state.holds))),
	})
	if err := s.store.release(saveCtx, convID, state, state.history, pending, s.now()); err != nil {
		log.Error().Err(err).Str("conversation", convID).Msg("Could not save the assistant's conversation")
	}
	if err := s.store.startTurn(saveCtx, turnID, convID, c.UserID, model, conn, s.now()); err != nil {
		log.Warn().Err(err).Msg("Could not record a turn of the assistant's")
	} else if err := s.store.finishTurn(saveCtx, turnID, "done", s.now()); err != nil {
		log.Warn().Err(err).Msg("Could not finish the assistant's turn")
	}
	sink.Event("done", map[string]string{"status": "done"})
	return true
}

const waitsForOthers = "This change waits for someone else to approve it. Nothing has changed yet. Do not ask for it again."

// extraAction is an action a tool of ExtraTools asked for, as it is held.
func extraAction(tool string, asked *Action) *Action {
	return &Action{
		Ref: asked.Ref, Stays: asked.Stays, Operation: tool, Method: methodTool, Path: asked.Ref,
		Body: asked.Body, Summary: asked.Summary, Reason: truncate(oneLine(asked.Reason), 300),
		Display: asked.Display, Destructive: asked.Destructive, ExpiresAt: asked.ExpiresAt,
	}
}

// follow brings an action up to date with where it is kept.
func (a *Action) follow(st *ActionState) {
	if st == nil {
		return
	}
	a.Details = st.Details
	if !a.Stays {
		return
	}
	a.Status, a.DecidedAt, a.UndoneAt, a.Undo, a.OutcomeUnknown, a.UndoUnknown = st.Status, st.DecidedAt, st.UndoneAt, nil, st.OutcomeUnknown, st.UndoUnknown
	if !st.ExpiresAt.IsZero() {
		a.ExpiresAt = st.ExpiresAt
	}
	if st.CanUndo {
		a.Undo = &UndoRequest{Operation: a.Operation}
	}
}

// states asks ExtraTools how a conversation's actions stand, by ref.
func (s *Service) states(ctx context.Context, c Caller, actions []*Action) map[string]*ActionState {
	var refs []string
	for _, a := range actions {
		if a.Ref != "" {
			refs = append(refs, a.Ref)
		}
	}
	if s.extras == nil || len(refs) == 0 {
		return nil
	}
	c.ConversationID = actions[0].ConversationID
	return s.extras.State(ctx, c, refs)
}

// extraError is err as the person may be told it.
func extraError(err error, a *Action, otherwise error, known ...error) error {
	var refusal *Refusal
	if errors.As(err, &refusal) {
		return refusal
	}
	for _, k := range known {
		if errors.Is(err, k) {
			return err
		}
	}
	log.Warn().Err(err).Str("action", a.ID).Msg("What a person asked about a change could not be passed on")
	return otherwise
}

// decideExtra tells ExtraTools what the person decided and returns what the model hears of it and where that came from. On an error nothing was decided.
func (s *Service) decideExtra(ctx context.Context, c Caller, a *Action, d Decision, nonce string) (string, sensitivity.Origin, bool, error) {
	if s.extras == nil {
		return "", untracedOrigin, false, ErrUnavailable
	}
	c.ConversationID = a.ConversationID
	if digest(a.Method, a.Path, a.Body) != a.digest {
		return "", untracedOrigin, false, ErrActionClosed
	}
	// Once approved, it finishes and is recorded even if the person closes the panel, within a bound of its own
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), extraTimeout)
	defer cancel()
	st, err := s.extras.Decide(ctx, c, a.Ref, d)
	if err != nil {
		return "", untracedOrigin, false, extraError(err, a, ErrUnavailable, ErrActionClosed, ErrReauthRequired, ErrNotFound)
	}
	if !d.Approve {
		if !wentAhead(st) {
			return "", byMarmot, true, nil
		}
		s.settle(ctx, a, st)
		return tooLate + extraResult(st, nonce), st.origin(), st.Status == ActionFailed, nil
	}
	s.audit(ctx, c.UserID, a.ConversationID, a.ID, "action_approved", map[string]any{"operation": a.Operation, "digest": a.digest})
	if st == nil {
		st = &ActionState{}
	}
	failed := st.Status == ActionFailed
	a.Status, a.Details = ActionDone, st.Details
	if failed {
		a.Status = ActionFailed
	}
	if err := s.store.finishAction(ctx, a.ID, a.Status, 0); err != nil {
		log.Warn().Err(err).Str("action", a.ID).Msg("Could not record the result of an assistant change")
	}
	if st.CanUndo && !failed {
		undo := &UndoRequest{Operation: a.Operation}
		if err := s.store.setUndo(ctx, a.ID, undo); err != nil {
			log.Warn().Err(err).Str("action", a.ID).Msg("Could not record that a change can be undone")
		} else {
			a.Undo = undo
		}
	}
	s.audit(ctx, c.UserID, a.ConversationID, a.ID, "action_"+a.Status, map[string]any{"operation": a.Operation, "ref": a.Ref})
	return extraResult(st, nonce), st.origin(), failed, nil
}

// tooLate begins what the model hears of an action the person turned down or moved on from after it had gone ahead where it is kept.
const tooLate = "The person did not approve this change here, but it had already gone ahead from its own page. This is how it stands:\n"

// notKnown is what the model hears of an action the person moved on from when ExtraTools could not say what became of it.
const notKnown = "The person did not decide on this change here and wrote a new message instead. Whether it was made is not known: say so if it matters, and do not ask for it again unless they do."

// wentAhead reports whether an action that was turned down had been approved elsewhere before.
func wentAhead(st *ActionState) bool {
	return st != nil && (st.Status == ActionRunning || st.Status == ActionDone || st.Status == ActionFailed)
}

// settle records how an action that went ahead elsewhere stands, so its card says so too.
func (s *Service) settle(ctx context.Context, a *Action, st *ActionState) {
	a.Status, a.Details = st.Status, st.Details
	if err := s.store.finishAction(ctx, a.ID, a.Status, 0); err != nil {
		log.Warn().Err(err).Str("action", a.ID).Msg("Could not record how an assistant change stands")
	}
}

// origin is where what extraResult says came from.
func (st *ActionState) origin() sensitivity.Origin {
	if st.Result == "" {
		return byMarmot
	}
	return st.From
}

func extraResult(st *ActionState, nonce string) string {
	result := st.Result
	if result == "" {
		result = "(no result)"
	}
	return llm.WrapData(nonce, truncate(result, maxResultRunes))
}

// decideStaying passes on a decision about an action that Stays, whose state is ExtraTools' to keep: whether it is still open is asked there and never here. The turn carries on when it was held up by the action, which may still wait for someone else.
func (s *Service) decideStaying(ctx context.Context, c Caller, a *Action, d Decision, sink Sink) error {
	if s.extras == nil {
		return ErrUnavailable
	}
	c.ConversationID = a.ConversationID
	if digest(a.Method, a.Path, a.Body) != a.digest {
		return ErrActionClosed
	}
	if d.Approve {
		if err := s.admit(ctx, c); err != nil {
			return err
		}
	}
	now := s.now()
	state, err := s.store.claim(ctx, c.UserID, a.ConversationID, now, now.Add(extraTimeout+s.cfg.TurnTimeout+time.Minute))
	if err != nil {
		if errors.Is(err, errBusy) {
			return ErrBusy
		}
		return err
	}
	defer s.freeIfHeld(ctx, a.ConversationID, state)
	saveCtx := context.WithoutCancel(ctx)
	dctx, cancel := context.WithTimeout(saveCtx, extraTimeout)
	defer cancel()
	st, err := s.extras.Decide(dctx, c, a.Ref, d)
	if err == nil && st == nil {
		err = errors.New("nothing was said of how the action stands")
	}
	if err != nil {
		s.releaseQuietly(saveCtx, a.ConversationID, state)
		return extraError(err, a, ErrUnavailable, ErrActionClosed, ErrReauthRequired, ErrNotFound)
	}
	kind := "action_rejected"
	if d.Approve {
		kind = "action_approved"
	}
	s.audit(saveCtx, c.UserID, a.ConversationID, a.ID, kind, map[string]any{"operation": a.Operation, "ref": a.Ref, "status": st.Status})
	a.follow(st)
	content, from, isErr := extraResult(st, state.nonce), st.origin(), st.Status == ActionFailed || st.Status == ActionStale
	if !d.Approve {
		content, from, isErr = declined, byMarmot, true
	}
	if !state.waitsOn(a.ID) {
		// The model has moved on, and hears of it with the person's next message
		sink.Event("action", a)
		if err := s.store.release(saveCtx, a.ConversationID, state, state.history, state.held, s.now()); err != nil {
			return err
		}
		sink.Event("done", map[string]string{"status": "done"})
		return nil
	}
	s.told(saveCtx, a)
	return s.carryOn(ctx, c, a, state, content, from, isErr, d.Approve, sink)
}

// told records what the model has now heard of an action that Stays. Its row says nothing else: how the action stands is asked where it is kept.
func (s *Service) told(ctx context.Context, a *Action) {
	if err := s.store.setTold(ctx, a.ID, toldStatus(a.Status), a.DecidedAt, a.UndoneAt); err != nil {
		log.Warn().Err(err).Str("action", a.ID).Msg("Could not record what the assistant was told of a change")
	}
}

// toldStatus is a status as an action's row has it, which knows no difference between waiting for the person and for someone else.
func toldStatus(status string) string {
	switch status {
	case ActionWaiting:
		return ActionPending
	case ActionStale:
		return ActionFailed
	}
	return status
}

// maxStayingNoted is how many actions that Stay one message reminds the model of.
const maxStayingNoted = 10

// stayed answers for the actions of a conversation that Stay when the person writes a new message: answers has what the model hears of each it is still owed a result for, by action, and note tells it of the others that still wait and of those that ended since it last heard, so it neither asks for one twice nor speaks of it as it was. named are the parts of note that name them.
func (s *Service) stayed(ctx context.Context, c Caller, convID string, state *claimed) (answers map[string]held, said []modelconn.Piece, named []recap) {
	all, err := s.store.actions(ctx, convID)
	if err != nil {
		log.Warn().Err(err).Str("conversation", convID).Msg("Could not read the changes that still wait")
		return nil, nil, nil
	}
	all = slices.DeleteFunc(all, func(a *Action) bool { return !a.Stays })
	states := s.states(ctx, c, all)
	owed := map[string]bool{}
	for _, h := range state.held {
		if h.Pending {
			owed[h.ActionID] = true
		}
	}
	answers = map[string]held{}
	var open, moved, movedPlain []string
	var opened []*Action
	movedFrom := []sensitivity.Origin{}
	for _, a := range slices.Backward(all) {
		st := states[a.Ref]
		if st == nil {
			if owed[a.ID] {
				answers[a.ID] = held{Content: "How this change stands could not be read. It was not cancelled. Do not ask for it again.", From: label(byMarmot)}
			}
			continue
		}
		status, undone := a.Status, a.UndoneAt != nil
		// Why it was declined may be said after the model heard that it was
		explained := st.Status == ActionRejected && st.DecidedAt != nil && a.DecidedAt != nil && !st.DecidedAt.Equal(*a.DecidedAt)
		waits := st.Status == ActionPending || st.Status == ActionWaiting
		if !owed[a.ID] && len(open)+len(moved) >= maxStayingNoted {
			break
		}
		a.follow(st)
		title := a.Summary
		if a.Display != nil && a.Display.Title != "" {
			title = a.Display.Title
		}
		switch {
		case owed[a.ID] && waits:
			answers[a.ID] = held{Content: "The person wrote a new message instead of deciding. This change was not cancelled: it still waits for approval and nothing has changed yet. Do not ask for it again.", From: label(byMarmot)}
		case owed[a.ID]:
			answers[a.ID] = held{Content: extraResult(st, state.nonce), IsError: st.Status == ActionFailed || st.Status == ActionStale, From: label(st.origin())}
		case waits:
			open = append(open, "- "+oneLine(title))
			opened = append(opened, a)
			continue
		case toldStatus(st.Status) != status || (st.UndoneAt != nil) != undone || explained:
			moved = append(moved, "- "+oneLine(title)+": "+truncate(strings.Join(strings.Fields(st.Result), " "), 500))
			movedPlain = append(movedPlain, "- "+unnamed+": "+a.ended())
			movedFrom = append(movedFrom, titleOrigin(a, state.holds), st.origin())
		default:
			continue
		}
		s.told(ctx, a)
	}
	if len(open) > 0 {
		waiting := recap{text: strings.Join(open, "\n"), from: titles(ctx, opened, state.holds), plain: strings.TrimSpace(strings.Repeat("- "+unnamed+"\n", len(open)))}.wrapped(state.nonce)
		named = append(named, waiting)
		said = slices.Concat(note("(These changes you asked for still wait for approval. This message did not cancel them and nothing has changed yet, so do not ask for them again:)\n"), say(waiting.text, waiting.from), note("\n\n"))
	}
	if len(moved) > 0 {
		told := recap{text: strings.Join(moved, "\n"), from: together(ctx, movedFrom...), plain: strings.Join(movedPlain, "\n")}.wrapped(state.nonce)
		named = append(named, told)
		said = slices.Concat(said, note("(Since you last heard, these changes you asked for have moved on:)\n"), say(told.text, told.from), note("\n\n"))
	}
	return answers, said, named
}

// dismissExtras rejects, where they are kept, the undecided actions of ExtraTools the person moved on from, so none is left open there. It returns what the model hears, by action, of each that was not simply rejected: one that had gone ahead by then, and one whose outcome is not known. note tells it of those it is owed no result for, since it went on while they waited. One that Stays is left as it is.
func (s *Service) dismissExtras(ctx context.Context, c Caller, convID string, state *claimed, now time.Time) (told map[string]held, said []modelconn.Piece) {
	actions, err := s.store.actions(ctx, convID)
	if err != nil {
		log.Warn().Err(err).Str("conversation", convID).Msg("Could not read the assistant's undecided changes")
		return nil, nil
	}
	told = map[string]held{}
	for _, a := range actions {
		if a.Status != ActionPending || a.Ref == "" || a.Stays {
			continue
		}
		var st *ActionState
		err := ErrUnavailable
		if s.extras != nil {
			c.ConversationID = a.ConversationID
			st, err = s.extras.Decide(ctx, c, a.Ref, Decision{})
		}
		switch {
		case err != nil:
			log.Warn().Err(err).Str("action", a.ID).Msg("Could not dismiss a change where it is kept")
			told[a.ID] = held{Content: notKnown, IsError: true, From: label(byMarmot)}
		case wentAhead(st):
			if ok, err := s.store.decide(ctx, a.ID, st.Status, now); err != nil || !ok {
				log.Warn().Err(err).Str("action", a.ID).Msg("Could not record how an assistant change stands")
			} else {
				s.settle(ctx, a, st)
			}
			told[a.ID] = held{Content: tooLate + extraResult(st, state.nonce), IsError: st.Status == ActionFailed, From: label(st.origin())}
		}
		if state.waitsOn(a.ID) {
			continue
		}
		h, ok := told[a.ID]
		if !ok {
			h.Content, h.From = notDecided, label(byMarmot)
		}
		said = append(said, say(aboutCard(a, h.Content, state.nonce), together(ctx, titleOrigin(a, state.holds), sensitivity.Origin(h.From)))...)
	}
	return told, said
}

// notDecided is what the model hears of a change the person moved on from.
const notDecided = "The person did not decide on this change and wrote a new message instead. It was not made."

// aboutCard tells the model, in a turn's text, what became of a card it went on without.
func aboutCard(a *Action, what, nonce string) string {
	title := a.Summary
	if a.Display != nil && a.Display.Title != "" {
		title = a.Display.Title
	}
	return "(About the card you showed:)\n" + llm.WrapData(nonce, oneLine(title)) + "\n" + what + "\n\n"
}

// undoStaying puts back an action that Stays, which is ExtraTools' to allow. When that waits for approval too, it is added to the conversation as a card of its own.
func (s *Service) undoStaying(ctx context.Context, c Caller, a *Action) (*Action, error) {
	if s.extras == nil {
		return nil, ErrUnavailable
	}
	c.ConversationID = a.ConversationID
	if err := s.admit(ctx, c); err != nil {
		return nil, err
	}
	saveCtx := context.WithoutCancel(ctx)
	ctx, cancel := context.WithTimeout(saveCtx, extraTimeout)
	defer cancel()
	undo, err := s.extras.Undo(ctx, c, a.Ref)
	if err != nil {
		s.audit(saveCtx, c.UserID, a.ConversationID, a.ID, "action_undo_failed", map[string]any{"operation": a.Operation, "ref": a.Ref})
		return nil, extraError(err, a, ErrUndoFailed, ErrUndoClosed, ErrReauthRequired, ErrNotFound)
	}
	kind := "action_undone"
	if undo != nil {
		kind = "action_undo_asked"
		card := extraAction(a.Operation, undo)
		card.Stays = true
		if err := s.holdWith(saveCtx, c, a.ConversationID, "undo:"+a.ID, card, s.extras.State(ctx, c, []string{card.Ref})[card.Ref], nowhere{}); err != nil {
			return nil, err
		}
	}
	s.audit(saveCtx, c.UserID, a.ConversationID, a.ID, kind, map[string]any{"operation": a.Operation, "ref": a.Ref})
	a.follow(s.extras.State(ctx, c, []string{a.Ref})[a.Ref])
	return a, nil
}

// nowhere is a Sink for what no one is streaming.
type nowhere struct{}

func (nowhere) Event(string, any) {}

// undoExtra puts back an action that belongs to ExtraTools, once.
func (s *Service) undoExtra(ctx context.Context, c Caller, a *Action, now time.Time) (*Action, error) {
	if s.extras == nil {
		return nil, ErrUnavailable
	}
	c.ConversationID = a.ConversationID
	if err := s.admit(ctx, c); err != nil {
		return nil, err
	}
	ok, err := s.store.beginUndo(ctx, a.ID, now)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrUndoClosed
	}
	saveCtx := context.WithoutCancel(ctx)
	ctx, cancel := context.WithTimeout(saveCtx, extraTimeout)
	defer cancel()
	if _, err := s.extras.Undo(ctx, c, a.Ref); err != nil {
		if cerr := s.store.clearUndo(saveCtx, a.ID); cerr != nil {
			log.Warn().Err(cerr).Str("action", a.ID).Msg("Could not clear a failed undo")
		}
		s.audit(ctx, c.UserID, a.ConversationID, a.ID, "action_undo_failed", map[string]any{"operation": a.Operation, "ref": a.Ref})
		return nil, extraError(err, a, ErrUndoFailed, ErrUndoClosed, ErrReauthRequired)
	}
	s.audit(saveCtx, c.UserID, a.ConversationID, a.ID, "action_undone", map[string]any{"operation": a.Operation, "ref": a.Ref})
	return s.undone(saveCtx, a), nil
}
