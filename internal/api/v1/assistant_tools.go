package v1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"

	actionsAPI "github.com/marmotdata/marmot/internal/api/v1/actions"
	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/mcp"
)

// pluginToolSet names the tools of pipelines' plugins among the assistant's. It is stored with every change asked for in chat.
const pluginToolSet = "tools"

// pluginTools offers the tools of pipelines' plugins in chat. The model finds and asks for them through tools, the same three MCP has. The person decides through broker, as they do on the change's own page: with their own sign-in and the version they were shown.
type pluginTools struct {
	tools   *mcp.ActionTools
	broker  *actions.Service
	sources mcp.ActionSources
	// changes says what someone may do about a change, as /api/v1/actions does.
	changes *actionsAPI.Handler
}

func signInOf(c assistant.Caller) actions.SignIn {
	return actions.SignIn{Principal: c.Principal, Credential: c.Credential, Token: c.Token}
}

// Defs offers nothing until some pipeline has tools on, since every tool takes room in a model's context. Where none has and one could, find_actions alone is offered to whoever may see pipelines, to say what would be read and who can switch it on.
func (p *pluginTools) Defs(ctx context.Context, c assistant.Caller) []llm.ToolDef {
	if !mcp.MayUseActions(c.Principal) {
		return nil
	}
	names, err := p.sources.WithTools(ctx)
	if err != nil {
		log.Warn().Err(err).Msg("Could not tell whether any pipeline has tools, so chat goes without them")
		return nil
	}
	if len(names) == 0 {
		if !c.Principal.HasPermission("ingestion", "view") {
			return nil
		}
		could, err := p.sources.Switchable(ctx, 1)
		if err != nil {
			log.Warn().Err(err).Msg("Could not tell whether any pipeline could have tools, so chat goes without them")
		}
		if len(could) == 0 {
			return nil
		}
	}
	var out []llm.ToolDef
	for _, t := range p.tools.Tools() {
		if len(names) == 0 && t.Name != "find_actions" {
			continue
		}
		def, err := toolDef(t.Name, t.Description, t.InputSchema)
		if err != nil {
			log.Error().Err(err).Str("tool", t.Name).Msg("A tool could not be offered in chat")
			continue
		}
		out = append(out, def)
	}
	return out
}

func toolDef(name, description string, input any) (llm.ToolDef, error) {
	raw, err := json.Marshal(input)
	if err != nil {
		return llm.ToolDef{}, fmt.Errorf("writing a tool's schema: %w", err)
	}
	var schema struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		return llm.ToolDef{}, fmt.Errorf("reading a tool's schema: %w", err)
	}
	return llm.ToolDef{Name: name, Description: description, Schema: schema.Properties, Required: schema.Required}, nil
}

// listing are the tools that say what a plugin's tools are, which the catalog holds, and run none.
var listing = []string{"find_actions", "describe_action"}

// Call runs one of the tools for a turn. A change becomes a card that stays when the person writes on, since others may be asked to approve it too.
func (p *pluginTools) Call(ctx context.Context, c assistant.Caller, turnID string, call llm.ToolCall) (modelconn.Result, *assistant.Action) {
	ctx = actions.InConversation(ctx, c.ConversationID)
	ctx = pipelinetools.Await(ctx, pipelinetools.StartWait, func(name string) { assistant.Starting(ctx, name) })
	got := p.tools.Call(ctx, c.Principal, actions.Origin(actions.OriginChatTurn, turnID), call.Name, call.Input)
	result := modelconn.Result{ToolResult: llm.ToolResult{CallID: call.ID, Content: got.Text, IsError: got.Failed}, From: assistant.FromTool}
	switch {
	case slices.Contains(listing, call.Name) && (got.Ours || !got.Failed):
		result.From = sensitivity.Origin{Kind: sensitivity.Catalog}
	case got.Ours:
		// It may repeat what the model asked with
		result.From = sensitivity.Origin{Kind: sensitivity.Derived, From: c.Holds}
	}
	if got.Change == nil {
		if got.Why != nil {
			if path, label := got.Why.Page(); path != "" {
				// The button is Marmot's own, so no model is asked for its address or told it changed anything
				return result, &assistant.Action{Page: path, PageLabel: label}
			}
		}
		return result, nil
	}
	return result, changeCard(got.Change)
}

// changeCard is a change as the assistant holds it. Everything on it but Reason comes from the plugin's plan and the tool's manifest.
func changeCard(p *actions.Proposal) *assistant.Action {
	title := p.Action + " on " + p.Target
	if p.Plan != nil && p.Plan.Summary != "" {
		title = p.Plan.Summary
	}
	// Params came from JSON, so they go back to it
	body, _ := json.Marshal(p.Params) //nolint:errcheck // see above
	return &assistant.Action{
		Ref: p.ID, Stays: true, Body: body, Summary: title, Reason: p.Reason.Text, ExpiresAt: p.ExpiresAt,
		Destructive: p.Risk >= int(pluginsdk.RiskDestructive) || p.Reversibility == string(pluginsdk.ReversibilityIrreversible),
		Display: &assistant.Display{Title: title, Verb: "Approve", Changes: []assistant.FieldChange{
			{Field: "Target", After: p.Target}, {Field: "Pipeline", After: p.Source}, {Field: "Tool", After: p.Action},
		}},
	}
}

func (p *pluginTools) Decide(ctx context.Context, c assistant.Caller, ref string, d assistant.Decision) (*assistant.ActionState, error) {
	needs := [][2]string{{"tool", "use"}, {"tool", "approve"}}
	if !d.Approve {
		// Whoever asked may always withdraw it, and the service refuses anyone else who may not approve
		needs = nil
	}
	who, err := p.person(ctx, c, needs...)
	if err != nil {
		return nil, err
	}
	var change *actions.Proposal
	switch {
	case !d.Approve:
		change, err = p.broker.Reject(ctx, who, ref, "")
	case d.Version == "":
		return nil, &assistant.Refusal{Status: http.StatusBadRequest, Code: "invalid", Message: "Send the version of the change you were shown"}
	default:
		change, err = p.broker.ApproveWith(ctx, who, ref, d.Version, actions.ApproveOptions{Typed: d.Typed, Reason: d.Reason, DontAskAgain: d.DontAskAgain})
	}
	if err != nil {
		return nil, refusal(err)
	}
	return p.stand(ctx, c, change)
}

func (p *pluginTools) Undo(ctx context.Context, c assistant.Caller, ref string) (*assistant.Action, error) {
	who, err := p.person(ctx, c, [2]string{"tool", "use"}, [2]string{"tool", "approve"}, [2]string{"assets", "view"})
	if err != nil {
		return nil, err
	}
	change, err := p.broker.Undo(ctx, who, ref)
	if err != nil {
		return nil, refusal(err)
	}
	return changeCard(change), nil
}

// person is who decides, once they hold what the same request to /api/v1/actions takes. Someone asking from a chat platform has no sign-in, and the service decides what that leaves them.
func (p *pluginTools) person(ctx context.Context, c assistant.Caller, needs ...[2]string) (actions.Person, error) {
	var (
		who actions.Person
		err error
	)
	if c.Credential.Type == auth.CredentialChat {
		who, err = p.broker.ChatPerson(ctx, c.UserID, c.Via.Surface)
		if c.Via.Direct {
			who = who.Directly()
		}
	} else {
		who, err = p.broker.SignedIn(ctx, signInOf(c))
	}
	if err != nil {
		return actions.Person{}, refusal(err)
	}
	for _, need := range needs {
		if !c.Principal.HasPermission(need[0], need[1]) {
			return actions.Person{}, refusal(actions.ErrNotAllowed)
		}
	}
	return who, nil
}

// refusal is an error from the broker as the person is told it, with the code /api/v1/actions gives it. One whose text may not be shown stays an error.
func refusal(err error) error {
	status, code, message, known := actionsAPI.Classify(err)
	if !known {
		return err
	}
	return &assistant.Refusal{Status: status, Code: code, Message: message}
}

// maxStates bounds how many changes of a conversation are looked up at once, the newest.
const maxStates = 50

func (p *pluginTools) State(ctx context.Context, c assistant.Caller, refs []string) map[string]*assistant.ActionState {
	if c.Principal == nil {
		return nil
	}
	ctx = actions.InConversation(ctx, c.ConversationID)
	var changes []*actions.Proposal
	for _, ref := range refs[max(0, len(refs)-maxStates):] {
		change, err := p.broker.Get(ctx, c.Principal, ref)
		if err != nil {
			var r *actions.Refusal
			if !errors.Is(err, actions.ErrNotFound) && !errors.As(err, &r) {
				log.Warn().Err(err).Str("change", ref).Msg("Could not read a change asked for in chat")
			}
			continue
		}
		changes = append(changes, change)
	}
	states, err := p.stands(ctx, c, changes)
	if err != nil {
		log.Warn().Err(err).Msg("Could not work out how the changes asked for in chat stand")
		return nil
	}
	return states
}

func (p *pluginTools) stand(ctx context.Context, c assistant.Caller, change *actions.Proposal) (*assistant.ActionState, error) {
	states, err := p.stands(ctx, c, []*actions.Proposal{change})
	if err != nil {
		// It was decided all the same, so its card says what is known
		log.Warn().Err(err).Str("change", change.ID).Msg("Could not work out what someone may do about a change")
		return stateOf(&actionsAPI.Action{Proposal: change}, nil), nil
	}
	return states[change.ID], nil
}

func (p *pluginTools) stands(ctx context.Context, c assistant.Caller, changes []*actions.Proposal) (map[string]*assistant.ActionState, error) {
	presented, err := p.changes.Present(ctx, signInOf(c), changes...)
	if err != nil {
		return nil, err
	}
	out := map[string]*assistant.ActionState{}
	for _, a := range presented {
		a.PlanReceipt, a.ExecuteReceipt = nil, nil
		var undone *time.Time
		if a.Status == actions.StatusUndone {
			undone = a.FinishedAt
			if undo, err := p.broker.Get(ctx, c.Principal, a.UndoneBy); err == nil && undo.FinishedAt != nil {
				undone = undo.FinishedAt
			}
		}
		out[a.ID] = stateOf(a, undone)
	}
	return out, nil
}

// theirs are the reasons someone who approves a change cannot do so yet that are theirs to put right.
var theirs = []string{"plan_again", "plan_changed"}

func stateOf(a *actionsAPI.Action, undone *time.Time) *assistant.ActionState {
	now := time.Now()
	st := &assistant.ActionState{
		Result: mcp.ChangeState(a.Proposal, now), From: assistant.FromTool, CanUndo: a.Can.Undo.Allowed, OutcomeUnknown: a.OutcomeUnknown, UndoUnknown: a.UndoUnknown, ExpiresAt: a.ExpiresAt, DecidedAt: a.DecidedAt, UndoneAt: undone, Details: a,
	}
	switch a.Status {
	case actions.StatusPending, actions.StatusApproving:
		switch {
		case !mcp.ChangeOpen(a.Proposal, now):
			st.Status = assistant.ActionExpired
		case a.Can.Approve.Allowed || slices.Contains(theirs, a.Can.Approve.Code):
			st.Status = assistant.ActionPending
		default:
			st.Status = assistant.ActionWaiting
		}
	case actions.StatusExecuting:
		st.Status = assistant.ActionRunning
	case actions.StatusSucceeded, actions.StatusUndone:
		st.Status = assistant.ActionDone
	case actions.StatusStale:
		st.Status = assistant.ActionStale
	case actions.StatusRejected:
		st.Status = assistant.ActionRejected
	case actions.StatusExpired:
		st.Status = assistant.ActionExpired
	default:
		st.Status = assistant.ActionFailed
	}
	return st
}
