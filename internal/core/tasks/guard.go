package tasks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// Guard is what tasks add to the actions service's own checks on what a task run asks for. It has to be set for actions.OriginTaskRun, or everything task runs ask for is refused.
func (s *Service) Guard() actions.Guard { return taskGuard{s} }

// taskGuard holds a change to the task as it is now: a task that was deleted, paused, stopped from acting, saved to run as someone else or no longer bound to the tool has no say left, whoever approves. Who a change that names people waits on is its Approvers.
type taskGuard struct{ svc *Service }

var (
	_ actions.Guard      = taskGuard{}
	_ actions.TaskReader = taskGuard{}
)

func guardRefusal(format string, args ...any) error {
	return &actions.Refusal{Denied: true, Message: fmt.Sprintf(format, args...)}
}

// Allowed implements actions.Guard. An undo is a person's own request, made as themselves, so it needs nothing of the task: a change must stay undoable after its task was paused for making it.
func (g taskGuard) Allowed(ctx context.Context, p *actions.Proposal) error {
	if p.UndoOf != "" {
		return nil
	}
	if p.TaskID == "" {
		return guardRefusal("the agent that asked for it is gone")
	}
	t, err := g.svc.taskWithBindings(ctx, p.TaskID)
	if errors.Is(err, ErrNotFound) {
		return guardRefusal("the agent that asked for it is gone")
	}
	if err != nil {
		return fmt.Errorf("reading the agent that asked for it: %w", err)
	}
	switch {
	case !t.Enabled:
		return guardRefusal("the agent is paused: resume it first")
	case t.ActionsPaused:
		return guardRefusal("%v", ErrTaskActionsPaused)
	case t.RunAs.Type != p.RunAs.Type || t.RunAs.ID != p.RunAs.ID:
		return guardRefusal("the agent was saved to run as someone else since it asked")
	}
	i := slices.IndexFunc(t.Actions, func(b ActionBinding) bool { return b.Source == p.Source && b.Action == p.Action })
	if i < 0 {
		return guardRefusal("the agent may not use %s on %s", p.Action, p.Source)
	}
	b := t.Actions[i]
	// The risk is known once it was planned, which is after the first time this is asked.
	if p.ManifestDigest != "" && b.Risk != p.Risk {
		return guardRefusal("%s is not what the agent was given: save the agent again to use it", p.Action)
	}
	if err := withinBinding(b, p.Params); err != nil {
		return guardRefusal("%v", err)
	}
	id, err := g.svc.actsAs(ctx, t.Owner, t.RunAs)
	var lost *ownerLostAccount
	if errors.As(err, &lost) {
		return guardRefusal("the agent's owner may no longer run agents as the service account %s", t.RunAs.Name)
	}
	if errors.Is(err, ErrRunAsUnavailable) {
		return guardRefusal("who the agent runs as can no longer act")
	}
	if err != nil {
		return fmt.Errorf("resolving who the agent runs as: %w", err)
	}
	if !id.MayUseSource(id.Context(ctx), b.Source) {
		return guardRefusal("who the agent runs as can no longer use %s", b.Source)
	}
	return nil
}

// Approvers implements actions.Guard: those the agent names count while its owner, or they themselves, may approve for the pipeline. With nobody left to vouch for them, because the agent is gone, none does.
func (g taskGuard) Approvers(ctx context.Context, q actions.Queryer, p *actions.Proposal) ([]actions.ApproverRef, error) {
	if p.TaskID == "" {
		return nil, nil
	}
	t, err := scanTask(q.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id = $1`, p.TaskID))
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the agent that asked for it: %w", err)
	}
	refs := make([]ApproverRef, 0, len(p.Approvers))
	for _, a := range p.Approvers {
		refs = append(refs, ApproverRef{Type: a.Type, ID: a.ID})
	}
	n, err := g.svc.checkNamed(ctx, q, t.Owner, p.PipelineID, refs)
	if err != nil {
		return nil, err
	}
	return approverRefs(n.kept), nil
}

// MayReadTask implements actions.TaskReader, by the rule that decides who may read what a task found.
func (g taskGuard) MayReadTask(ctx context.Context, by auth.Principal, taskID string) (bool, error) {
	_, may, err := g.svc.Readable(ctx, by, taskID)
	if errors.Is(err, ErrNotFound) {
		return false, nil
	}
	return may, err
}

// CheckPlan implements actions.Guard: a plan for a change held to what started its run may act on nothing else. When several objects did, the change is held to the one it was planned for from then on.
func (taskGuard) CheckPlan(_ context.Context, p *actions.Proposal, plan *actions.Plan) error {
	targets, err := decodeTargets(p.TriggerTarget)
	if err != nil {
		return err
	}
	var first error
	for _, t := range targets {
		err := checkPlanTarget(plan, t)
		if err == nil {
			if len(targets) > 1 {
				p.TriggerTarget, err = encodeTargets([]*agent.AlertTarget{t})
			}
			return err
		}
		if first == nil {
			// The plan names what it acts on in the plugin's own words
			first = &actions.Refusal{Denied: true, Outside: true, Message: fmt.Sprintf("Nothing was changed: %v.", err)}
		}
	}
	return first
}

// encodeTargets writes what a change is held to: nothing, one object or, before it is planned, a list of those it may turn out to act on.
func encodeTargets(targets []*agent.AlertTarget) (json.RawMessage, error) {
	switch len(targets) {
	case 0:
		return nil, nil
	case 1:
		return json.Marshal(targets[0])
	}
	return json.Marshal(targets)
}

func decodeTargets(raw json.RawMessage) ([]*agent.AlertTarget, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var many []*agent.AlertTarget
	if json.Unmarshal(raw, &many) == nil && len(many) > 0 && !slices.Contains(many, nil) {
		return many, nil
	}
	one := &agent.AlertTarget{}
	if err := json.Unmarshal(raw, one); err != nil || one.Name == "" {
		return nil, errors.New("what the change is held to could not be read")
	}
	return []*agent.AlertTarget{one}, nil
}

// SwitchedOff is the Guard where the configuration switches agents off: nothing they asked for goes ahead, and what they changed can still be undone.
func SwitchedOff() actions.Guard { return switchedOff{} }

type switchedOff struct{ actions.Unguarded }

func (switchedOff) Allowed(_ context.Context, p *actions.Proposal) error {
	if p.UndoOf != "" {
		return nil
	}
	return guardRefusal("agents are switched off on this instance")
}

// Approvers returns nobody, since whether those the agent named still count is for the agents' own guard to say.
func (switchedOff) Approvers(context.Context, actions.Queryer, *actions.Proposal) ([]actions.ApproverRef, error) {
	return nil, nil
}
