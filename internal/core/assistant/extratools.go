package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// ExtraTools offers the assistant tools from beside Marmot's own API, such as those of a service with approvals of its own. Every method is called with the person a turn acts for. The model reaches Defs' tools through Call and nothing else: Decide and Undo run only from the person's own approve, reject and undo requests.
type ExtraTools interface {
	// Defs are the tools this person may be offered. One that takes the name of a tool the assistant already has is left out.
	Defs(ctx context.Context, c Caller) []llm.ToolDef
	// Call runs one of Defs' tools for the turn turnID, or asks for approval instead by returning an Action with its Ref set, which Marmot shows as a card. Of that action only Ref, Body, Summary, Reason, Display, Destructive and ExpiresAt are read.
	Call(ctx context.Context, c Caller, turnID string, call llm.ToolCall) (llm.ToolResult, *Action)
	// Decide approves or rejects the action behind ref and, when it is approved, returns once it has run. An error means it was not decided and leaves the card open, so a ref already decided must be refused rather than run again. ErrActionClosed, ErrReauthRequired and ErrNotFound reach the person as they do for Marmot's own changes.
	Decide(ctx context.Context, c Caller, ref string, approve bool) (*Decided, error)
	// Undo puts back the action behind ref, which said it can be undone.
	Undo(ctx context.Context, c Caller, ref string) error
}

// Decided is what came of a decision on an action from ExtraTools.
type Decided struct {
	// Result is what the tool answered, which the model reads as data.
	Result  string
	Failed  bool
	CanUndo bool
}

// methodTool stands in an action's method for one that belongs to ExtraTools, whose path is then the reference it is known by there.
const methodTool = "TOOL"

// WithTools adds tools from beside Marmot's API. Without them the assistant has only its own.
func (s *Service) WithTools(t ExtraTools) *Service {
	s.extras = t
	return s
}

// extraTool runs a call to one of ExtraTools' tools. An approval it asks for is held as any change is.
func (s *Service) extraTool(ctx, saveCtx context.Context, c Caller, convID, turnID, nonce string, call llm.ToolCall, sink Sink) (llm.ToolResult, *Action) {
	r, asked := s.extras.Call(ctx, c, turnID, call)
	if asked == nil {
		r.CallID = call.ID
		r.Content = llm.WrapData(nonce, truncate(r.Content, maxResultRunes))
		return r, nil
	}
	if asked.Ref == "" {
		log.Error().Str("tool", call.Name).Msg("A tool asked for approval without a reference")
		return llm.ToolResult{CallID: call.ID, Content: "the change could not be held for approval", IsError: true}, nil
	}
	a := &Action{
		Ref: asked.Ref, Operation: call.Name, Method: methodTool, Path: asked.Ref,
		Body: asked.Body, Summary: asked.Summary, Reason: truncate(oneLine(asked.Reason), 300),
		Display: asked.Display, Destructive: asked.Destructive, ExpiresAt: asked.ExpiresAt,
	}
	if err := s.hold(saveCtx, c, convID, call.ID, a, sink); err != nil {
		return llm.ToolResult{CallID: call.ID, Content: "the change could not be held for approval", IsError: true}, nil
	}
	return llm.ToolResult{}, a
}

// decideExtra tells ExtraTools what the person decided and returns what the model hears of it. On an error nothing was decided.
func (s *Service) decideExtra(ctx context.Context, c Caller, a *Action, approve bool, nonce string) (string, bool, error) {
	if s.extras == nil {
		return "", false, ErrUnavailable
	}
	if digest(a.Method, a.Path, a.Body) != a.digest {
		return "", false, ErrActionClosed
	}
	// Once approved, it finishes and is recorded even if the person closes the panel, within a bound of its own
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), executeTimeout)
	defer cancel()
	d, err := s.extras.Decide(ctx, c, a.Ref, approve)
	if err != nil {
		if !errors.Is(err, ErrActionClosed) && !errors.Is(err, ErrReauthRequired) && !errors.Is(err, ErrNotFound) {
			log.Warn().Err(err).Str("action", a.ID).Msg("A decision could not be passed on")
			err = ErrUnavailable
		}
		return "", false, err
	}
	if !approve {
		return "", true, nil
	}
	s.audit(ctx, c.UserID, a.ConversationID, a.ID, "action_approved", map[string]any{"operation": a.Operation, "digest": a.digest})
	if d == nil {
		d = &Decided{}
	}
	a.Status = ActionDone
	if d.Failed {
		a.Status = ActionFailed
	}
	if err := s.store.finishAction(ctx, a.ID, a.Status, 0); err != nil {
		log.Warn().Err(err).Str("action", a.ID).Msg("Could not record the result of an assistant change")
	}
	if d.CanUndo && !d.Failed {
		undo := &UndoRequest{Operation: a.Operation}
		if err := s.store.setUndo(ctx, a.ID, undo); err != nil {
			log.Warn().Err(err).Str("action", a.ID).Msg("Could not record that a change can be undone")
		} else {
			a.Undo = undo
		}
	}
	s.audit(ctx, c.UserID, a.ConversationID, a.ID, "action_"+a.Status, map[string]any{"operation": a.Operation, "ref": a.Ref})
	result := d.Result
	if result == "" {
		result = "(no result)"
	}
	return llm.WrapData(nonce, truncate(result, maxResultRunes)), d.Failed, nil
}

// dismissExtras rejects, where they are kept, the undecided actions of ExtraTools the person moved on from, so none is left open there after the model was told it was not made.
func (s *Service) dismissExtras(ctx context.Context, c Caller, convID string) {
	if s.extras == nil {
		return
	}
	actions, err := s.store.actions(ctx, convID)
	if err != nil {
		log.Warn().Err(err).Str("conversation", convID).Msg("Could not read the assistant's undecided changes")
		return
	}
	for _, a := range actions {
		if a.Status != ActionPending || a.Ref == "" {
			continue
		}
		if _, err := s.extras.Decide(ctx, c, a.Ref, false); err != nil && !errors.Is(err, ErrActionClosed) {
			log.Warn().Err(err).Str("action", a.ID).Msg("Could not dismiss a change where it is kept")
		}
	}
}

// undoExtra puts back an action that belongs to ExtraTools, once.
func (s *Service) undoExtra(ctx context.Context, c Caller, a *Action, now time.Time) (*Action, error) {
	if s.extras == nil {
		return nil, ErrUnavailable
	}
	if err := s.admit(ctx, c); err != nil {
		return nil, err
	}
	ok, err := s.store.markUndone(ctx, a.ID, now)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrUndoClosed
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), executeTimeout)
	defer cancel()
	if err := s.extras.Undo(ctx, c, a.Ref); err != nil {
		if cerr := s.store.clearUndone(ctx, a.ID); cerr != nil {
			log.Warn().Err(cerr).Str("action", a.ID).Msg("Could not clear a failed undo")
		}
		s.audit(ctx, c.UserID, a.ConversationID, a.ID, "action_undo_failed", map[string]any{"operation": a.Operation, "ref": a.Ref})
		if errors.Is(err, ErrReauthRequired) || errors.Is(err, ErrUndoClosed) {
			return nil, err
		}
		log.Warn().Err(err).Str("action", a.ID).Msg("A change could not be undone where it is kept")
		return nil, ErrUndoFailed
	}
	s.audit(ctx, c.UserID, a.ConversationID, a.ID, "action_undone", map[string]any{"operation": a.Operation, "ref": a.Ref})
	a.UndoneAt = &now
	return a, nil
}
