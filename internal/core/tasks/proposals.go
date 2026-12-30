package tasks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// A run's side of its actions. A run asks and is told; it decides nothing.

// actionTools builds what a run may observe and propose: every binding the runner still reports with the same risk, narrowed. because, when set, is why each of its changes waits for approval, whatever its binding says. A binding that no longer resolves is left out, so the model is never offered what would be refused, and the refusal behind it still holds if it asks anyway.
func (s *Service) actionTools(ctx context.Context, t *Task, because string) *agent.ActionsConfig {
	cfg, _ := s.offeredTools(ctx, t, because)
	return cfg
}

// offeredTools is actionTools with an error when a tool is not offered or that could not be read, unless tools are paused. A run stops on it, since without its tools it would answer as if it had looked.
func (s *Service) offeredTools(ctx context.Context, t *Task, because string) (*agent.ActionsConfig, error) {
	if s.actions == nil || len(t.Actions) == 0 {
		return nil, nil
	}
	if err := s.actionsAllowed(ctx, t); isDecision(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	// Tools that are still starting are waited for, since a run without them would only fail
	ctx = pipelinetools.Await(ctx, pipelinetools.StartWait, nil)
	var unknown error
	cfg := &agent.ActionsConfig{MaxProposals: s.cfg.Actions.MaxProposalsPerRun}
	for _, b := range t.Actions {
		sa, err := s.lookupServed(ctx, b.Source, b.Action)
		if err != nil || int(sa.spec.Risk) != b.Risk {
			unknown = cmp.Or(err, errToolChanged)
			// Said once per run, so a task that quietly lost its tools can be explained
			ev := log.Warn().Str("task", t.ID).Str("source", b.Source).Str("action", b.Action)
			if err != nil {
				ev = ev.Err(err)
			} else {
				ev = ev.Int("bound_risk", b.Risk).Int("reported_risk", int(sa.spec.Risk))
			}
			ev.Msg("A bound action is not offered to this run")
			continue
		}
		tool := toolFor(b, sa.spec)
		if because != "" && !sa.spec.ReadOnly() {
			tool.Approvals = max(tool.Approvals, 1)
		}
		if sa.spec.ReadOnly() {
			cfg.Reads = append(cfg.Reads, tool)
		} else {
			cfg.Writes = append(cfg.Writes, tool)
		}
	}
	if len(cfg.Reads)+len(cfg.Writes) == 0 {
		return nil, unknown
	}
	return cfg, unknown
}

// errToolChanged is a tool that can do more or less than when its agent was saved.
var errToolChanged = errors.New("what the tool can do has changed")

// unread is what a run is told when something a call rests on could not be read: a failure, which says nothing about what it may do.
func unread(what string, err error) error {
	log.Warn().Err(err).Msg("Reading what a run may use failed")
	return &agent.ToolError{From: agent.FromCatalog, Message: "Marmot could not read " + what + ", so nothing was done."}
}

func denied(format string, args ...any) error {
	return &agent.ToolError{Denied: true, From: agent.FromCatalog, Message: fmt.Sprintf(format, args...)}
}

// actionContext is what observe and propose check first, afresh on every call: the task as saved now and that it is on, its binding, the switches, the principal it runs as and that principal's sight of the source.
func (g *governed) actionContext(ctx context.Context, source, action string, write bool) (*Task, ActionBinding, *servedAction, Identity, error) {
	svc := g.svc
	if svc.actions == nil {
		return nil, ActionBinding{}, nil, nil, denied("Actions are not available to this task.")
	}
	t, err := svc.taskWithBindings(ctx, g.taskID)
	if err != nil {
		return nil, ActionBinding{}, nil, nil, unread("the task", err)
	}
	if t.RunAs != g.runAs {
		return nil, ActionBinding{}, nil, nil, denied("The task was saved to run as someone else since this run started; nothing can be proposed from it.")
	}
	if !t.Enabled {
		return nil, ActionBinding{}, nil, nil, denied("The agent was paused, so nothing more is done.")
	}
	if err := svc.actionsAllowed(ctx, t); err != nil {
		if !isDecision(err) {
			return nil, ActionBinding{}, nil, nil, unread("whether tools are paused", err)
		}
		return nil, ActionBinding{}, nil, nil, denied("Tools are not allowed now: %v.", err)
	}
	i := slices.IndexFunc(t.Actions, func(b ActionBinding) bool { return b.Source == source && b.Action == action })
	if i < 0 || (t.Actions[i].Risk > 0) != write {
		return nil, ActionBinding{}, nil, nil, denied("%s on %s is not bound to this task.", action, source)
	}
	b := t.Actions[i]
	sa, err := svc.lookupServed(pipelinetools.Await(ctx, pipelinetools.StartWait, nil), source, action)
	if errors.Is(err, errReportUnknown) {
		return nil, ActionBinding{}, nil, nil, unread("what "+source+" can do", err)
	}
	var nobody *notServedError
	if errors.As(err, &nobody) {
		id, _, err := g.identity(ctx)
		if err != nil {
			return nil, ActionBinding{}, nil, nil, err
		}
		return nil, ActionBinding{}, nil, nil, denied("%s", nobody.why.For(id.Principal()).Error())
	}
	if err != nil {
		return nil, ActionBinding{}, nil, nil, denied("%s on %s cannot be used now: %v.", action, source, err)
	}
	if int(sa.spec.Risk) != b.Risk || sa.spec.ReadOnly() == write {
		return nil, ActionBinding{}, nil, nil, denied("%s on %s changed on its runner since the task was saved; save the task again to use it.", action, source)
	}
	id, idCtx, err := g.identity(ctx)
	if err != nil {
		return nil, ActionBinding{}, nil, nil, err
	}
	// The same as using the tool from chat takes. Decided on the pipeline itself rather than the queryable listing, because one a runner serves only for actions is not queryable, and a principal who loses it loses its actions too.
	if !id.MayUseSource(idCtx, source) {
		return nil, ActionBinding{}, nil, nil, denied("The principal this task runs as has no permission to use tools on %s.", source)
	}
	return t, b, sa, id, nil
}

// maxObserveOutput bounds what an observation shows.
const maxObserveOutput = 16 * 1024

// Observe runs a bound read.
func (g *governed) Observe(ctx context.Context, call agent.ObserveCall) (*agent.Observation, error) {
	svc := g.svc
	t, b, sa, id, err := g.actionContext(ctx, call.Source, call.Action, false)
	if err != nil {
		g.logRefusal(ctx, actions.EventReadRefused, call.Source, call.Action, err)
		return nil, err
	}
	params, err := checkCallParams(sa.spec, b, call.Params)
	if err != nil {
		return nil, &agent.ToolError{From: agent.FromCatalog, Message: fmt.Sprintf("The read was not run: %v.", err)}
	}
	out, err := svc.actions.Propose(ctx, actions.Request{
		By: id.Principal(), Origin: g.origin(), Pipeline: b.Source, Tool: b.Action, Params: params, TaskID: t.ID, RunID: g.runID, TaskName: t.Name,
	})
	if err != nil {
		return nil, g.actionError(ctx, actions.EventReadRefused, b, err)
	}
	if out.Read == nil {
		return nil, fmt.Errorf("%s on %s was to read and became a change", b.Action, b.Source)
	}
	g.recordRead(runRead{Tool: &toolRead{Source: b.Source, Action: b.Action, Title: cmp.Or(b.Title, sa.spec.Title)}})
	text := out.Read.Output
	if len(text) > maxObserveOutput {
		text = strings.ToValidUTF8(text[:maxObserveOutput], "")
		out.Read.Truncated = true
	}
	if out.Read.Truncated {
		text += "\n(cut off)"
	}
	return &agent.Observation{Target: out.Read.Target, Summary: truncate(sanitizeLine(out.Read.Summary), 500), Output: text}, nil
}

// actionError turns what the actions service said into what the model is told. A refusal is in words meant to be shown; anything else is this instance's own trouble and ends the run.
func (g *governed) actionError(ctx context.Context, kind string, b ActionBinding, err error) error {
	var refusal *actions.Refusal
	if errors.As(err, &refusal) {
		from := agent.FromCatalog
		if refusal.Outside {
			from = agent.WhyFailed(cmp.Or(b.Title, b.Action), b.Source)
		}
		return &agent.ToolError{Denied: refusal.Denied, Declined: refusal.Declined, Message: refusal.Message, From: from}
	}
	var why *pipelinetools.Why
	if errors.As(err, &why) {
		told := &agent.ToolError{Denied: true, Message: why.Error(), From: agent.FromCatalog}
		if errors.Is(err, pipelinetools.ErrPluginUnusable) {
			told.From = agent.WhyFailed(cmp.Or(b.Title, b.Action), b.Source)
		}
		g.logRefusal(ctx, kind, b.Source, b.Action, told)
		return told
	}
	for _, known := range []error{actions.ErrUnavailable, actions.ErrPaused, actions.ErrToolOff, actions.ErrNoPipeline, actions.ErrNotAllowed} {
		if errors.Is(err, known) {
			// The service refuses these before it has anything to record.
			err = denied("%s.", capitalize(err.Error()))
			g.logRefusal(ctx, kind, b.Source, b.Action, err)
			return err
		}
	}
	return err
}

func (g *governed) logRefusal(ctx context.Context, kind, source, action string, err error) {
	var te *agent.ToolError
	if !errors.As(err, &te) {
		return
	}
	if lerr := g.svc.store.logEvent(ctx, g.svc.now(), actions.Entry{TaskID: g.taskID, Kind: kind, Actor: g.runAs.Type + ":" + g.runAs.Name,
		Detail: map[string]any{"source": source, "action": action, "run_id": g.runID, "reason": te.Message}}); lerr != nil {
		log.Warn().Err(lerr).Msg("Recording an action refusal failed")
	}
}

// ProposeAction asks for a bound write. The model chose the action and parameters, and both are held to the binding; for a run an alert started, the target is held to the alert's.
func (g *governed) ProposeAction(ctx context.Context, call agent.ProposeCall) (*agent.Change, error) {
	svc := g.svc
	t, b, sa, id, err := g.actionContext(ctx, call.Source, call.Action, true)
	if err != nil {
		g.logRefusal(ctx, actions.EventProposalRefused, call.Source, call.Action, err)
		return nil, err
	}
	refuse := func(format string, args ...any) error {
		err := denied(format, args...)
		g.logRefusal(ctx, actions.EventProposalRefused, call.Source, call.Action, err)
		return err
	}
	params, err := checkCallParams(sa.spec, b, call.Params)
	if err != nil {
		return nil, refuse("The proposal was not made: %v.", err)
	}
	// The guard holds the plan to one of these, whatever the parameters say.
	var held []*agent.AlertTarget
	if len(g.alertTargets) > 0 && !b.AnyTarget {
		var first error
		for _, at := range g.alertTargets {
			if err := checkParamsTarget(sa.spec, params, at); err != nil {
				first = cmp.Or(first, err)
				continue
			}
			held = append(held, at)
		}
		if len(held) == 0 {
			return nil, refuse("The proposal was not made: %v.", first)
		}
	}
	because, read := g.approvalReason(ctx, sa, b, call.Read)
	req := actions.Request{
		By: id.Principal(), Origin: g.origin(), Pipeline: b.Source, Tool: b.Action, Params: params, Reason: call.Reason, Rule: b.rule(because, read),
		TaskID: t.ID, RunID: g.runID, TaskName: t.Name,
	}
	if req.TriggerTarget, err = encodeTargets(held); err != nil {
		return nil, err
	}
	if req.Evidence, err = json.Marshal(call.Evidence); err != nil {
		return nil, err
	}
	open, err := g.waitingAlready(ctx, req)
	if err != nil {
		// Nothing was asked for yet, so no answer was lost
		return nil, unread("the changes this agent asked for", err)
	}
	if open != nil {
		if !slices.Contains(g.proposed, open.ID) {
			g.proposed = append(g.proposed, open.ID)
		}
		change := changeOf(open)
		return &change, nil
	}
	out, err := svc.actions.Propose(ctx, req)
	if err != nil {
		err = g.actionError(ctx, actions.EventProposalRefused, b, err)
		var refused *agent.ToolError
		// It may have been saved, and even made, before the answer was lost
		g.lost = g.lost || !errors.As(err, &refused)
		return nil, err
	}
	if out.Proposal == nil {
		return nil, fmt.Errorf("%s on %s was to change something and only read", b.Action, b.Source)
	}
	g.proposed = append(g.proposed, out.Proposal.ID)
	change := changeOf(out.Proposal)
	return &change, nil
}

// waitingAlready is the same change that an earlier run of the task asked for and nobody has decided on, or nil. Asked for again it would be a second card for one decision, and approving both would do it twice.
func (g *governed) waitingAlready(ctx context.Context, req actions.Request) (*actions.Proposal, error) {
	list, _, err := g.svc.actions.List(ctx, req.By, actions.Filter{TaskID: req.TaskID, Status: []string{actions.StatusPending, actions.StatusApproving}, Limit: 100})
	if err != nil {
		return nil, fmt.Errorf("reading the changes of the task that wait: %w", err)
	}
	for _, p := range list {
		if p.RunID != req.RunID && p.Source == req.Pipeline && p.Action == req.Tool && p.UndoOf == "" && p.RunAs.Type == string(req.By.Type()) && p.RunAs.ID == req.By.ID() && p.ExpiresAt.After(g.svc.now()) &&
			sameJSON(p.Params, req.Params) && sameJSON(p.TriggerTarget, req.TriggerTarget) {
			return p, nil
		}
	}
	return nil, nil
}

// sameJSON reports whether two values are written the same, whatever order their keys had. Nothing and an empty object are the same.
func sameJSON(a, b any) bool {
	var out [2]any
	for i, v := range []any{a, b} {
		raw, err := json.Marshal(v)
		if err != nil || json.Unmarshal(raw, &out[i]) != nil {
			return false
		}
		if m, ok := out[i].(map[string]any); ok && len(m) == 0 {
			out[i] = nil
		}
	}
	return reflect.DeepEqual(out[0], out[1])
}

// reasonWebhook is why every change of a run a webhook started waits for a person.
const reasonWebhook = "Its run was started by a request to a webhook"

// reasonOutsideText is the same for a run that was told what an alert or an event with text in it says.
const reasonOutsideText = "Its run was started by an alert or event with text written outside Marmot"

// reasonFailureRead is the same for a run an event started that looked up what a pipeline's failure says.
const reasonFailureRead = "Its run was started by an event and read why a pipeline failed, which is written outside Marmot"

// mustWait is why every change of the run waits for approval, whatever its task's bindings say, or nothing. Whoever can send to a webhook, or write what an alert says, chooses what such a run reads first.
func (g *governed) mustWait() string {
	if g.webhook {
		return reasonWebhook
	}
	if g.outsideText {
		return reasonOutsideText
	}
	return ""
}

// approvalsNeeded is how many approvals a write takes by its binding and the runner's policy.
func approvalsNeeded(sa *servedAction, b ActionBinding) int {
	return max(b.Approvals, minApprovals(int(sa.spec.Risk), string(sa.spec.Reversibility), sa.policy.Approvals))
}

// approvalReason is why a person has to look at a write, even where its binding and the runner's policy need no approval or somebody gave one in advance, or nothing. Anything the run read that looks sensitive, or cannot be shown not to be, is such a reason, since the model may carry it into the write. read is what the run itself says of that, which also covers reads that failed and what people wrote in the catalogue. A delivery waits only on the catalogue's sensitive data. onlyRead is set when nothing but what the run looked up is the reason, and not what somebody outside sent to start it.
func (g *governed) approvalReason(ctx context.Context, sa *servedAction, b ActionBinding, read string) (because string, onlyRead bool) {
	if why := g.mustWait(); why != "" {
		return why, false
	}
	delivery := isDelivery(sa.spec, b)
	because = g.sensitiveReason(ctx, delivery)
	if because == "" && !delivery {
		because = read
	}
	return because, because != "" && because != reasonFailureRead && !g.toldOutside
}

// Changes reports what has become of the run's changes. It reads each as the principal the run acts as, so one who may no longer use tools is told nothing.
func (g *governed) Changes(ctx context.Context) ([]agent.Change, error) {
	if g.svc.actions == nil || !g.mayHaveProposed() {
		return nil, nil
	}
	id, ctx, err := g.identity(ctx)
	if err != nil {
		return nil, err
	}
	if g.lost {
		if err := g.findLost(ctx, id.Principal()); err != nil {
			return nil, err
		}
	}
	out := make([]agent.Change, 0, len(g.proposed))
	for _, pid := range g.proposed {
		p, err := g.svc.actions.Get(ctx, id.Principal(), pid)
		var refusal *actions.Refusal
		if errors.As(err, &refusal) {
			return nil, &agent.ToolError{Denied: refusal.Denied, From: agent.FromCatalog, Message: refusal.Message}
		}
		if err != nil {
			return nil, fmt.Errorf("reading a change the run asked for: %w", err)
		}
		out = append(out, changeOf(p))
	}
	return out, nil
}

// mayHaveProposed reports whether the run has changes, as far as is known.
func (g *governed) mayHaveProposed() bool { return g.lost || len(g.proposed) > 0 }

// findLost adds the changes on record for the run that it was given no answer for.
func (g *governed) findLost(ctx context.Context, by auth.Principal) error {
	list, _, err := g.svc.actions.List(ctx, by, actions.Filter{TaskID: g.taskID, Limit: 100})
	if err != nil {
		return fmt.Errorf("looking for the changes a run lost the answer to: %w", err)
	}
	for _, p := range list {
		if p.RunID == g.runID && !slices.Contains(g.proposed, p.ID) {
			g.proposed = append(g.proposed, p.ID)
		}
	}
	g.lost = false
	return nil
}

// waits reports whether a change the run asked for waits for a person.
func (g *governed) waits(ctx context.Context) bool {
	if !g.mayHaveProposed() {
		return false
	}
	changes, err := g.Changes(ctx)
	return err == nil && slices.ContainsFunc(changes, func(c agent.Change) bool { return c.State == agent.ChangeWaiting })
}

// account says how each of the run's changes stands, for a run that ends without saying it, and nothing when that cannot be read. words is whether what the plugins said is in it, which more people must not read in why a run failed than may read what it found.
func (g *governed) account(ctx context.Context, words bool) string {
	changes, err := g.Changes(ctx)
	if err != nil {
		log.Warn().Err(err).Str("run", g.runID).Msg("Reading the changes of a run that ended without a result failed")
		return ""
	}
	return agent.Account(changes, words)
}

// changeOf is a change as its run is told of it.
func changeOf(p *actions.Proposal) agent.Change {
	c := agent.Change{
		ID: p.ID, Action: p.Action, Source: p.Source, Target: p.Target, Summary: p.Summary, State: changeState(p),
		Approvals: p.ApprovalsRequired, Approved: len(p.Approvals), Because: p.ApprovalReason, ExpiresAt: p.ExpiresAt, Why: p.Error,
	}
	c.Became, _ = actions.WhatBecame(p)
	if p.Plan != nil {
		c.Warnings = slices.Clone(p.Plan.Warnings)
	}
	if p.Result != nil {
		c.Result, c.NoUndo = p.Result.Summary, p.Result.UndoDropped
	}
	return c
}

// changeState reads a change's status with its error code, which is what tells one that was never sent from one that failed and from one nobody can speak for.
func changeState(p *actions.Proposal) agent.ChangeState {
	switch p.Status {
	case actions.StatusPending, actions.StatusApproving:
		return agent.ChangeWaiting
	case actions.StatusExecuting:
		return agent.ChangeRunning
	case actions.StatusSucceeded:
		return agent.ChangeSucceeded
	case actions.StatusUndone:
		return agent.ChangeUndone
	case actions.StatusRejected:
		return agent.ChangeDeclined
	case actions.StatusExpired:
		return agent.ChangeExpired
	case actions.StatusStale:
		return agent.ChangeOutdated
	case actions.StatusRefused:
		if p.ErrorCode == actions.CodeUnavailable {
			return agent.ChangeNotSent
		}
		return agent.ChangeRefused
	case actions.StatusFailed:
		switch {
		case p.OutcomeUnknown:
			return agent.ChangeUnknown
		case p.ErrorCode == actions.CodeUnavailable:
			return agent.ChangeNotSent
		}
		return agent.ChangeFailed
	}
	return agent.ChangeUnknown
}
