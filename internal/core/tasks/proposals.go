package tasks

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/notification"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

const (
	// maxObserveOutput bounds what an observation keeps and shows.
	maxObserveOutput = 16 * 1024
	// executeTimeout bounds one execute through the runner.
	executeTimeout = 2 * time.Minute
	// executingStale is how long a proposal may sit executing before it is failed: the replica that sent it went away and nobody knows the outcome.
	executingStale = 10 * time.Minute
)

// --- the agent's side: observe and propose ---

// actionTools builds what a run may observe and propose: every binding the runner still reports with the same risk, narrowed. A binding that no longer resolves is left out, so the model is never offered what would be refused, and the refusal behind it still holds if it asks anyway.
func (s *Service) actionTools(ctx context.Context, t *Task) *agent.ActionsConfig {
	if !s.mayAct || len(t.Actions) == 0 || s.actionsAllowed(ctx, t) != nil {
		return nil
	}
	cfg := &agent.ActionsConfig{MaxProposals: s.cfg.Actions.MaxProposalsPerRun}
	for _, b := range t.Actions {
		sa, err := s.lookupServed(ctx, b.Source, b.Action)
		if err != nil || int(sa.spec.Risk) != b.Risk {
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
		if sa.spec.ReadOnly() {
			cfg.Reads = append(cfg.Reads, tool)
		} else {
			cfg.Writes = append(cfg.Writes, tool)
		}
	}
	if len(cfg.Reads)+len(cfg.Writes) == 0 {
		return nil
	}
	return cfg
}

func denied(format string, args ...any) error {
	return &agent.ToolError{Denied: true, Message: fmt.Sprintf(format, args...)}
}

// actionContext is what observe and propose check first, afresh on every call: the task as saved now, its binding, the switches, the principal it runs as and that principal's sight of the source.
func (g *governed) actionContext(ctx context.Context, source, action string, write bool) (*Task, ActionBinding, *servedAction, Identity, error) {
	svc := g.svc
	if !svc.mayAct {
		return nil, ActionBinding{}, nil, nil, denied("Actions are not available to this task.")
	}
	t, err := svc.taskWithBindings(ctx, g.taskID)
	if err != nil {
		return nil, ActionBinding{}, nil, nil, denied("The task could not be read.")
	}
	if t.RunAs != g.runAs {
		return nil, ActionBinding{}, nil, nil, denied("The task was saved to run as someone else since this run started; nothing can be proposed from it.")
	}
	if err := svc.actionsAllowed(ctx, t); err != nil {
		return nil, ActionBinding{}, nil, nil, denied("Actions are not allowed now: %v.", err)
	}
	i := slices.IndexFunc(t.Actions, func(b ActionBinding) bool { return b.Source == source && b.Action == action })
	if i < 0 || (t.Actions[i].Risk > 0) != write {
		return nil, ActionBinding{}, nil, nil, denied("%s on %s is not bound to this task.", action, source)
	}
	b := t.Actions[i]
	sa, err := svc.lookupServed(ctx, source, action)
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
	// Acting on a source takes access to all of it, as querying anything in it does. Being able to query some of its tables is not enough. Decided on the source itself rather than the queryable listing, because a source a runner serves only for actions is not queryable, and a principal who loses the source loses its actions too.
	if !id.MayUseSource(idCtx, source) {
		return nil, ActionBinding{}, nil, nil, denied("The principal this task runs as cannot use source %s.", source)
	}
	return t, b, sa, id, nil
}

// Observe runs a bound read through the runner.
func (g *governed) Observe(ctx context.Context, call agent.ObserveCall) (*agent.Observation, error) {
	svc := g.svc
	t, b, sa, id, err := g.actionContext(ctx, call.Source, call.Action, false)
	if err != nil {
		g.logRefusal(ctx, EventObserveRefused, call.Source, call.Action, err)
		return nil, err
	}
	params, err := checkCallParams(sa.spec, b, call.Params)
	if err != nil {
		return nil, &agent.ToolError{Message: fmt.Sprintf("The read was not run: %v.", err)}
	}
	ac := pluginserve.ToolCall{
		Source: b.Source, ID: uuid.NewString(), ManifestDigest: sa.digest,
		Request: pluginsdk.ToolRequest{Tool: b.Action, Params: params, Identity: id.Principal().AuditSubject(), Origin: g.origin()},
	}
	result, receipt, err := svc.hub.ExecuteTool(ctx, ac)
	detail := map[string]any{"source": b.Source, "action": b.Action, "params": params, "action_id": ac.ID, "run_id": g.runID}
	if receipt != nil {
		detail["receipt"] = receipt.Status
	}
	if err != nil {
		detail["error"] = truncate(err.Error(), 500)
		if lerr := svc.store.logEvent(ctx, svc.now(), logEntry{TaskID: t.ID, Kind: EventObserveRefused, Actor: id.Principal().AuditSubject(), Detail: detail}); lerr != nil {
			log.Warn().Err(lerr).Msg("Recording an observation refusal failed")
		}
		return nil, actionToolError("The read", err)
	}
	if lerr := svc.store.logEvent(ctx, svc.now(), logEntry{TaskID: t.ID, Kind: EventObserved, Actor: id.Principal().AuditSubject(), Detail: detail}); lerr != nil {
		// A read that cannot be recorded is not shown: everything a task observes is in the log.
		return nil, fmt.Errorf("recording an observation: %w", lerr)
	}
	g.recordRead(runRead{Tool: &toolRead{Source: b.Source, Action: b.Action, Title: cmp.Or(b.Title, sa.spec.Title)}})
	out := string(result.Output)
	if len(out) > maxObserveOutput {
		out = strings.ToValidUTF8(out[:maxObserveOutput], "") + "\n(cut off)"
	}
	return &agent.Observation{Target: result.Target, Summary: truncate(sanitizeLine(result.Summary), 500), Output: out}, nil
}

// actionToolError turns a runner's answer into what the model is told. The message is the runner's, which the runner signed in its receipt; it never carries anything the run could not already see.
func actionToolError(what string, err error) error {
	switch status.Code(err) {
	case codes.PermissionDenied:
		return &agent.ToolError{Denied: true, Message: what + " was " + truncate(status.Convert(err).Message(), 500)}
	case codes.FailedPrecondition:
		return &agent.ToolError{Message: what + " found the target changed: " + truncate(status.Convert(err).Message(), 500)}
	case codes.Unavailable:
		return &agent.ToolError{Message: what + " could not reach the source's runner; it may not be connected."}
	case codes.InvalidArgument, codes.NotFound, codes.ResourceExhausted:
		return &agent.ToolError{Message: what + " was refused: " + truncate(status.Convert(err).Message(), 500)}
	}
	if errors.Is(err, pluginserve.ErrReceiptNotVerified) {
		return &agent.ToolError{Message: what + " came back with a receipt that did not verify, so its answer is not used."}
	}
	return err
}

func (g *governed) logRefusal(ctx context.Context, kind, source, action string, err error) {
	var te *agent.ToolError
	if !errors.As(err, &te) {
		return
	}
	if lerr := g.svc.store.logEvent(ctx, g.svc.now(), logEntry{TaskID: g.taskID, Kind: kind, Actor: g.runAs.Type + ":" + g.runAs.Name,
		Detail: map[string]any{"source": source, "action": action, "run_id": g.runID, "reason": te.Message}}); lerr != nil {
		log.Warn().Err(lerr).Msg("Recording an action refusal failed")
	}
}

// ProposeAction plans a bound write and records it for people to approve. The model chose the action and parameters, and both are held to the binding; for a run an alert started, the target is held to the alert's.
func (g *governed) ProposeAction(ctx context.Context, call agent.ProposeCall) (*agent.ProposalAck, error) {
	svc := g.svc
	t, b, sa, id, err := g.actionContext(ctx, call.Source, call.Action, true)
	if err != nil {
		g.logRefusal(ctx, EventProposalRefused, call.Source, call.Action, err)
		return nil, err
	}
	refuse := func(format string, args ...any) error {
		err := denied(format, args...)
		g.logRefusal(ctx, EventProposalRefused, call.Source, call.Action, err)
		return err
	}
	params, err := checkCallParams(sa.spec, b, call.Params)
	if err != nil {
		return nil, refuse("The proposal was not made: %v.", err)
	}
	held := len(g.alertTargets) > 0 && !b.AnyTarget
	var candidates []*agent.AlertTarget
	if held {
		var firstErr error
		for _, at := range g.alertTargets {
			if err := checkParamsTarget(sa.spec, params, at); err != nil {
				firstErr = cmp.Or(firstErr, err)
				continue
			}
			candidates = append(candidates, at)
		}
		if len(candidates) == 0 {
			return nil, refuse("The proposal was not made: %v.", firstErr)
		}
	}
	required := max(b.Approvals, minApprovals(int(sa.spec.Risk), string(sa.spec.Reversibility), sa.policy.Approvals))
	// A write its binding lets run without approval still waits for its approvers when anything this run read looks sensitive, or cannot be shown not to: the model may carry it into the write. A delivery waits only on the catalogue's sensitive data.
	var approvalReason string
	if required == 0 {
		why, err := g.sensitiveReason(ctx, isDelivery(sa.spec, b))
		if err != nil {
			return nil, err
		}
		if why != "" {
			required, approvalReason = 1, why
		}
	}
	if required > 0 && len(b.Approvers) == 0 {
		return nil, refuse("The proposal was not made: the task names nobody to approve %s. Save the task with its approvers.", call.Action)
	}
	proposalID := uuid.NewString()
	actor := id.Principal().AuditSubject()
	ac := pluginserve.ToolCall{
		Source: b.Source, ID: proposalID, ManifestDigest: sa.digest,
		Request: pluginsdk.ToolRequest{Tool: b.Action, Params: params, Identity: actor, Origin: g.origin()},
	}
	plan, receipt, err := svc.hub.PlanTool(ctx, ac)
	if err != nil {
		terr := actionToolError("The plan", err)
		g.logRefusal(ctx, EventProposalRefused, call.Source, call.Action, &agent.ToolError{Denied: true, Message: terr.Error()})
		return nil, terr
	}
	pp := planOf(plan)
	if pp.Precondition == "" {
		return nil, refuse("The runner's plan has no precondition, so it could never be executed safely.")
	}
	var triggerTarget *agent.AlertTarget
	if held {
		var firstErr error
		for _, at := range candidates {
			if err := checkPlanTarget(pp, at); err != nil {
				firstErr = cmp.Or(firstErr, err)
				continue
			}
			triggerTarget = at
			break
		}
		if triggerTarget == nil {
			return nil, refuse("The proposal was not made: %v.", firstErr)
		}
	}
	now := svc.now().UTC()
	np := newProposal{
		ID: proposalID, TaskID: t.ID, RunID: g.runID, Source: b.Source, Action: b.Action, Params: params,
		Risk: int(sa.spec.Risk), Reversibility: string(sa.spec.Reversibility), ManifestDigest: sa.digest,
		RunAs: t.RunAs, Actor: actor, Origin: g.origin(), Reason: call.Reason, Plan: pp,
		TriggerTarget: triggerTarget, Evidence: call.Evidence, ApprovalsRequired: required,
		Approvers: b.Approvers, ApprovalReason: approvalReason,
		ExpiresAt: now.Add(svc.cfg.Actions.ProposalTTL), PlanReceipt: receipt, MaxPerRun: svc.cfg.Actions.MaxProposalsPerRun,
	}
	err = svc.store.insertProposal(ctx, np, now, logEntry{ProposalID: proposalID, TaskID: t.ID, Kind: EventProposed, Actor: actor,
		Detail: map[string]any{"source": b.Source, "action": b.Action, "params": params, "target": pp.Target, "summary": pp.Summary,
			"approvals_required": required, "approval_reason": approvalReason, "run_id": g.runID, "evidence": len(call.Evidence)}})
	if errors.Is(err, errRunProposalCap) {
		return nil, refuse("This run has made its %d proposal(s).", svc.cfg.Actions.MaxProposalsPerRun)
	}
	if err != nil {
		return nil, err
	}
	ack := &agent.ProposalAck{ID: proposalID, Target: pp.Target, Summary: pp.Summary, Warnings: pp.Warnings, Approvals: required, ExpiresAt: np.ExpiresAt}
	if required == 0 {
		ack.Ran, ack.Status = true, svc.runWithoutApproval(ctx, proposalID, actor)
		return ack, nil
	}
	p, err := svc.store.getProposal(ctx, proposalID)
	if err == nil {
		svc.notifyApprovers(ctx, t, p)
	}
	return ack, nil
}

// runWithoutApproval executes a proposal that needs no approval through the same path as an approved one, so it is recorded, audited and can be undone like any other; the log says it ran without approval. It returns the status the proposal ended in.
func (s *Service) runWithoutApproval(ctx context.Context, id, actor string) string {
	now := s.now().UTC()
	var execute bool
	err := s.proposalTx(ctx, id, func(tx pgx.Tx, p *Proposal, t *Task) error {
		if p.Status != ProposalPending || p.ApprovalsRequired != 0 || !p.ExpiresAt.After(now) {
			return nil
		}
		if err := s.actionsAllowed(ctx, t); err != nil {
			return nil //nolint:nilerr // left pending, it expires; executeProposal checks the switches again anyway
		}
		if _, err := tx.Exec(ctx, `
			UPDATE task_action_proposals SET status = 'executing', executed_at = $2, decided_by = 'marmot', decided_at = $2, updated_at = $2
			WHERE id = $1`, p.ID, now); err != nil {
			return err
		}
		execute = true
		return appendEvent(ctx, tx, now, logEntry{ProposalID: p.ID, TaskID: p.TaskID, Kind: EventRanWithoutApproval, Actor: actor,
			Detail: map[string]any{"reason": "its binding needs no approval and the run read nothing sensitive"}})
	})
	if err != nil {
		log.Warn().Err(err).Str("proposal_id", id).Msg("Running an action without approval failed")
	}
	if execute {
		s.executeProposal(ctx, id)
	}
	p, err := s.store.getProposal(ctx, id)
	if err != nil {
		return ""
	}
	return p.Status
}

func planOf(p *pluginsdk.ToolPlan) *ProposalPlan {
	return &ProposalPlan{
		Target: truncate(p.Target, 512), TargetKind: truncate(string(p.TargetKind), 100), Summary: truncate(sanitizeLine(p.Summary), 1000),
		Diff: truncate(p.Diff, 64*1024), Before: p.Before, After: p.After, Precondition: p.Precondition, Warnings: p.Warnings,
	}
}

// --- the people's side ---

// ApproverActor is a person approving, with when they last signed in.
type ApproverActor struct {
	UserID   string
	Username string
	// AuthenticatedAt is when the session the request came with was signed in, from the session token itself.
	AuthenticatedAt time.Time
}

// call is the proposal as it is sent to the runner.
func (p *Proposal) call() pluginserve.ToolCall {
	return pluginserve.ToolCall{
		Source: p.Source, ID: p.ID, ManifestDigest: p.ManifestDigest,
		Request: pluginsdk.ToolRequest{Tool: p.Action, Params: p.Params, Identity: p.actor, Origin: p.origin, Precondition: p.precondition},
	}
}

func isOpen(status string) bool { return status == ProposalPending || status == ProposalApproving }

// ListProposals returns proposals, newest first. withDetails keeps what they read (parameters, plan details, results, receipts) for callers who may read task results; approver, when set, marks the ones they may approve now.
func (s *Service) ListProposals(ctx context.Context, f ProposalFilter, withDetails bool, approver *Approver) ([]*Proposal, int, error) {
	if f.Limit <= 0 || f.Limit > 100 {
		f.Limit = 25
	}
	f.Offset = max(f.Offset, 0)
	for _, st := range f.Status {
		if !slices.Contains(ProposalStatuses, st) {
			return nil, 0, invalid("status", "must be one of "+strings.Join(ProposalStatuses, ", "))
		}
	}
	list, total, err := s.store.listProposals(ctx, f)
	if err != nil {
		return nil, 0, err
	}
	for _, p := range list {
		s.present(ctx, p, withDetails, approver)
	}
	return list, total, nil
}

// ProposalCounts counts the proposals matching f, whatever its status filter, by status.
func (s *Service) ProposalCounts(ctx context.Context, f ProposalFilter) (map[string]int, error) {
	return s.store.proposalCounts(ctx, f)
}

// GetProposal returns one proposal; withDetails adds what it read and the run steps its evidence cites.
func (s *Service) GetProposal(ctx context.Context, id string, withDetails bool, approver *Approver) (*Proposal, error) {
	p, err := s.store.getProposal(ctx, id)
	if err != nil {
		return nil, err
	}
	if withDetails {
		seqs := make([]int, 0, len(p.Evidence))
		for _, e := range p.Evidence {
			seqs = append(seqs, e.Step)
		}
		if p.EvidenceSteps, err = s.store.stepsBySeq(ctx, p.RunID, seqs); err != nil {
			return nil, err
		}
		if p.EvidenceSources, err = s.store.sourceLabels(ctx, p.TaskID, stepSources(p.EvidenceSteps)); err != nil {
			return nil, err
		}
	}
	s.present(ctx, p, withDetails, approver)
	return p, nil
}

func (s *Service) present(ctx context.Context, p *Proposal, withDetails bool, approver *Approver) {
	p.Undoable = p.Status == ProposalSucceeded && p.Result != nil && p.Result.Undo != nil &&
		p.Reversibility == string(pluginsdk.ReversibilityReversible) && p.UndoneBy == ""
	p.NeedsRecentSignIn = NeedsRecentSignIn(p.Risk, p.Reversibility)
	if approver != nil {
		p.CanApprove = isOpen(p.Status) && p.ExpiresAt.After(s.now()) && mayApprove(p, approver) == nil &&
			!slices.ContainsFunc(p.Approvals, func(a ProposalApproval) bool { return a.UserID == approver.UserID })
		if p.CanApprove {
			named, err := isNamedApprover(ctx, s.store.db, p, approver.UserID)
			p.CanApprove = err == nil && named
		}
	}
	if !withDetails {
		p.Params, p.Evidence, p.EvidenceSteps, p.PlanReceipt, p.ExecuteReceipt = nil, nil, nil, nil, nil
		p.EvidenceSources = nil
		if p.Plan != nil {
			p.Plan = &ProposalPlan{Target: p.Plan.Target, TargetKind: p.Plan.TargetKind, Summary: p.Plan.Summary}
		}
		if p.Result != nil {
			p.Result = &ProposalResult{Target: p.Result.Target, TargetKind: p.Result.TargetKind, Summary: p.Result.Summary}
		}
	}
}

// NeedsRecentSignIn reports whether approving or undoing an action of this risk and reversibility needs the person to have signed in within StepUpWindow: one that can destroy production state, or one that cannot simply be undone. A bounded change with an undo goes ahead on the session the person already has.
func NeedsRecentSignIn(risk int, reversibility string) bool {
	return risk >= int(pluginsdk.RiskDestructive) || reversibility != string(pluginsdk.ReversibilityReversible)
}

// mayApprove is the two-person rule's part that depends on who is asking: for risk 3, never the person the task acts as.
func mayApprove(p *Proposal, a *Approver) error {
	if a == nil || a.UserID == "" {
		return ErrApproverNotAllowed
	}
	if p.Risk >= int(pluginsdk.RiskDestructive) && p.RunAs.Type == RunAsUser && p.RunAs.ID == a.UserID {
		return fmt.Errorf("%w: a destructive action cannot be approved by the person the task acts as", ErrApproverNotAllowed)
	}
	return nil
}

// Approve records a person's approval of a proposal and, once enough distinct people have approved, signs the approval and executes it. The first approval fixes the approval window and digest, so every approver approves exactly the same thing.
func (s *Service) Approve(ctx context.Context, actor ApproverActor, id string) (*Proposal, error) {
	if !s.mayAct {
		return nil, ErrActionsDisabled
	}
	now := s.now().UTC()
	// An approval is always a person's own sign-in, never an API key; how recent it must be depends on the action, checked below.
	if actor.AuthenticatedAt.IsZero() {
		return nil, ErrReauthRequired
	}
	approver := &Approver{UserID: actor.UserID, Username: actor.Username}
	var execute bool
	var refusal error
	err := s.proposalTx(ctx, id, func(tx pgx.Tx, p *Proposal, t *Task) error {
		reject := func(err error) error {
			refusal = err
			return appendEvent(ctx, tx, now, logEntry{ProposalID: p.ID, TaskID: p.TaskID, Kind: EventApprovalRefused, Actor: "user:" + actor.Username,
				Detail: map[string]any{"reason": err.Error()}})
		}
		if !isOpen(p.Status) || !p.ExpiresAt.After(now) {
			return reject(ErrProposalClosed)
		}
		// The step-up: the sign-in must be recent and not in the future. A clock a minute ahead is tolerated; anything else is a token to distrust. Not a refusal to log, since the person is asked to sign in and approve again.
		if NeedsRecentSignIn(p.Risk, p.Reversibility) && !auth.SignedInRecently(actor.AuthenticatedAt, now) {
			refusal = ErrReauthRequired
			return nil
		}
		if err := s.actionsAllowed(ctx, t); err != nil {
			return reject(err)
		}
		if t.RunAs != p.RunAs {
			return reject(fmt.Errorf("%w: the task now runs as someone else", ErrProposalClosed))
		}
		if err := mayApprove(p, approver); err != nil {
			return reject(err)
		}
		named, err := isNamedApprover(ctx, tx, p, approver.UserID)
		if err != nil {
			return err
		}
		if !named {
			return reject(fmt.Errorf("%w: only the people the task names may approve it", ErrApproverNotAllowed))
		}
		if p.Status == ProposalApproving && (p.ApprovalExpiresAt == nil || !p.ApprovalExpiresAt.After(now)) {
			if err := closeWindow(ctx, tx, p, now); err != nil {
				return err
			}
		}
		if p.Status == ProposalPending {
			window := now.Add(approvalWindow).Truncate(time.Second)
			if p.ExpiresAt.Before(window) {
				window = p.ExpiresAt.Truncate(time.Second)
			}
			subject, err := pluginserve.ApprovalSubjectFor(p.call(), window)
			if err != nil {
				return err
			}
			digest, err := pluginserve.ApprovalDigest(subject)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				UPDATE task_action_proposals SET status = 'approving', approval_expires_at = $2, approval_digest = $3, updated_at = $4
				WHERE id = $1`, p.ID, window, digest, now); err != nil {
				return fmt.Errorf("opening the approval: %w", err)
			}
			p.Status, p.ApprovalExpiresAt, p.approvalDigest = ProposalApproving, &window, digest
			if err := appendEvent(ctx, tx, now, logEntry{ProposalID: p.ID, TaskID: p.TaskID, Kind: EventApprovalOpened, Actor: "user:" + actor.Username,
				Detail: map[string]any{"approval_expires_at": window.Format(time.RFC3339), "digest": fmt.Sprintf("%x", digest)}}); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `
			INSERT INTO task_action_approvals (proposal_id, user_id, username, digest, authenticated_at, approved_at)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (proposal_id, user_id) DO NOTHING`,
			p.ID, actor.UserID, actor.Username, p.approvalDigest, actor.AuthenticatedAt, now)
		if err != nil {
			return fmt.Errorf("recording the approval: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return reject(ErrAlreadyApproved)
		}
		if err := appendEvent(ctx, tx, now, logEntry{ProposalID: p.ID, TaskID: p.TaskID, Kind: EventApproved, Actor: "user:" + actor.Username,
			Detail: map[string]any{"user_id": actor.UserID, "authenticated_at": actor.AuthenticatedAt.UTC().Format(time.RFC3339), "digest": fmt.Sprintf("%x", p.approvalDigest)}}); err != nil {
			return err
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM task_action_approvals WHERE proposal_id = $1`, p.ID).Scan(&n); err != nil {
			return err
		}
		if n >= p.ApprovalsRequired {
			if _, err := tx.Exec(ctx, `
				UPDATE task_action_proposals SET status = 'executing', executed_at = $2, decided_by = $3, decided_at = $2, updated_at = $2
				WHERE id = $1`, p.ID, now, "user:"+actor.Username); err != nil {
				return err
			}
			execute = true
			return appendEvent(ctx, tx, now, logEntry{ProposalID: p.ID, TaskID: p.TaskID, Kind: EventExecuting, Actor: "user:" + actor.Username,
				Detail: map[string]any{"approvals": n}})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if refusal != nil {
		return nil, refusal
	}
	if execute {
		s.executeProposal(ctx, id)
	}
	return s.GetProposal(ctx, id, true, approver)
}

// proposalTx runs fn with the proposal locked and its task as saved now.
func (s *Service) proposalTx(ctx context.Context, id string, fn func(tx pgx.Tx, p *Proposal, t *Task) error) error {
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	p, err := lockProposal(ctx, tx, id)
	if err != nil {
		return err
	}
	t, err := scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks t WHERE t.id = $1`, p.TaskID))
	if err != nil {
		return fmt.Errorf("reading the proposal's task: %w", err)
	}
	if err := fn(tx, p, t); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// closeWindow clears an approval whose window passed, so the next approver opens a fresh one over a fresh digest.
func closeWindow(ctx context.Context, tx pgx.Tx, p *Proposal, now time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM task_action_approvals WHERE proposal_id = $1`, p.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		UPDATE task_action_proposals SET status = 'pending', approval_expires_at = NULL, approval_digest = NULL, updated_at = $2
		WHERE id = $1`, p.ID, now); err != nil {
		return err
	}
	p.Status, p.ApprovalExpiresAt, p.approvalDigest = ProposalPending, nil, nil
	return appendEvent(ctx, tx, now, logEntry{ProposalID: p.ID, TaskID: p.TaskID, Kind: EventApprovalWindowClosed, Actor: "marmot"})
}

// execute signs the collected approval and sends the action to the runner, then records what came back. It is only called for a proposal this call moved to executing, so it runs once.
func (s *Service) executeProposal(parent context.Context, id string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), executeTimeout)
	defer cancel()
	p, err := s.store.getProposal(ctx, id)
	if err != nil || p.Status != ProposalExecuting {
		return
	}
	t, _ := s.store.getTask(ctx, p.TaskID)
	finish := func(st, code, msg string, result *ProposalResult, receipt any) {
		s.finishProposal(ctx, p, t, st, code, msg, result, receipt)
	}
	// The switches are checked again at the last moment: one thrown while people were approving stops the action.
	if err := s.actionsAllowed(ctx, t); err != nil {
		finish(ProposalRefused, ActionCodeRefused, err.Error(), nil, nil)
		return
	}
	call := p.call()
	// A proposal that needs no approval is sent with none: the runner's own policy decides whether the tool may run that way, and refuses it otherwise.
	if p.ApprovalsRequired > 0 {
		approvers := make([]pluginserve.Approver, 0, len(p.Approvals))
		for _, a := range p.Approvals {
			approvers = append(approvers, pluginserve.Approver{UserID: a.UserID, Name: a.Username, ApprovedAt: a.ApprovedAt.Truncate(time.Second)})
		}
		if p.ApprovalExpiresAt == nil || !p.ApprovalExpiresAt.After(s.now()) {
			finish(ProposalRefused, ActionCodeRefused, "The approval window closed before the action was sent.", nil, nil)
			return
		}
		call.Approval = &pluginserve.Approval{ExpiresAt: *p.ApprovalExpiresAt, Approvers: approvers}
		if err := s.hub.SignApproval(call, call.Approval); err != nil {
			finish(ProposalRefused, ActionCodeUnavailable, "The approval could not be signed: "+err.Error(), nil, nil)
			return
		}
	}
	result, receipt, err := s.hub.ExecuteTool(ctx, call)
	switch {
	case err == nil:
		finish(ProposalSucceeded, "", "", resultOf(result), receipt)
	case errors.Is(err, pluginserve.ErrReceiptNotVerified):
		// The action probably ran, but nothing vouches for what it did. It is failed, honestly worded, so nobody builds on an unverified success.
		finish(ProposalFailed, ActionCodeReceiptUnverified, "The action may have run, but the runner's receipt did not verify.", resultOf(result), receipt)
	case status.Code(err) == codes.FailedPrecondition:
		finish(ProposalStale, ActionCodeStale, "The target changed after it was planned: "+truncate(status.Convert(err).Message(), 500), nil, receipt)
	case status.Code(err) == codes.PermissionDenied:
		finish(ProposalRefused, ActionCodeRefused, "It was "+truncate(status.Convert(err).Message(), 500), nil, receipt)
	case status.Code(err) == codes.Unavailable:
		finish(ProposalFailed, ActionCodeUnavailable, "The source's runner could not be reached; nothing was run.", nil, receipt)
	default:
		finish(ProposalFailed, ActionCodeFailed, truncate(status.Convert(err).Message(), 500), nil, receipt)
	}
}

func resultOf(r *pluginsdk.ToolResult) *ProposalResult {
	if r == nil {
		return nil
	}
	out := &ProposalResult{
		Target: truncate(r.Target, 512), TargetKind: truncate(string(r.TargetKind), 100), Summary: truncate(sanitizeLine(r.Summary), 1000),
		Before: r.Before, After: r.After, Warnings: r.Warnings,
	}
	if r.Undo != nil {
		out.Undo = &ProposalUndo{Action: r.Undo.Tool, Params: r.Undo.Params}
	}
	return out
}

var finishEvents = map[string]string{
	ProposalSucceeded: EventSucceeded, ProposalFailed: EventFailed, ProposalStale: EventStale, ProposalRefused: EventRefused,
}

func (s *Service) finishProposal(ctx context.Context, p *Proposal, t *Task, st, code, msg string, result *ProposalResult, receipt any) {
	now := s.now().UTC()
	resultJSON, _ := json.Marshal(result)
	if result == nil {
		resultJSON = nil
	}
	receiptJSON, _ := json.Marshal(receipt)
	err := func() error {
		tx, err := s.store.db.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
		tag, err := tx.Exec(ctx, `
			UPDATE task_action_proposals SET status = $2, error_code = $3, error = $4, result = $5, execute_receipt = $6,
				finished_at = $7, updated_at = $7
			WHERE id = $1 AND status = 'executing'`, p.ID, st, code, msg, resultJSON, receiptJSON, now)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		detail := map[string]any{"error_code": code, "error": msg}
		if result != nil {
			detail["summary"], detail["target"] = result.Summary, result.Target
		}
		if err := appendEvent(ctx, tx, now, logEntry{ProposalID: p.ID, TaskID: p.TaskID, Kind: finishEvents[st], Actor: "marmot", Detail: detail}); err != nil {
			return err
		}
		if st == ProposalSucceeded && p.UndoOf != "" {
			if _, err := tx.Exec(ctx, `
				UPDATE task_action_proposals SET status = 'undone', undone_by = $2, updated_at = $3 WHERE id = $1 AND status = 'succeeded'`,
				p.UndoOf, p.ID, now); err != nil {
				return err
			}
			if err := appendEvent(ctx, tx, now, logEntry{ProposalID: p.UndoOf, TaskID: p.TaskID, Kind: EventUndone, Actor: "marmot",
				Detail: map[string]any{"undone_by": p.ID}}); err != nil {
				return err
			}
		}
		return tx.Commit(ctx)
	}()
	if err != nil {
		log.Error().Err(err).Str("proposal_id", p.ID).Msg("Recording an action's outcome failed")
		return
	}
	if st != ProposalSucceeded {
		s.notifyOwner(ctx, t, "A task's action did not run as planned",
			fmt.Sprintf("%s on %s ended %s: %s", cmp.Or(p.ToolTitle, "The change"), p.Where(), st, msg),
			map[string]any{"task_id": p.TaskID, "proposal_id": p.ID, "status": st, "link": ProposalPath(p)})
	}
}

// Reject closes a proposal without running it.
func (s *Service) Reject(ctx context.Context, actor ApproverActor, id, reason string) (*Proposal, error) {
	now := s.now().UTC()
	reason = truncate(sanitizeLine(strings.TrimSpace(reason)), 1000)
	var closed bool
	err := s.proposalTx(ctx, id, func(tx pgx.Tx, p *Proposal, _ *Task) error {
		if !isOpen(p.Status) {
			closed = true
			return nil
		}
		if _, err := tx.Exec(ctx, `
			UPDATE task_action_proposals SET status = 'rejected', decided_by = $2, decided_at = $3, error = $4, updated_at = $3
			WHERE id = $1`, p.ID, "user:"+actor.Username, now, reason); err != nil {
			return err
		}
		return appendEvent(ctx, tx, now, logEntry{ProposalID: p.ID, TaskID: p.TaskID, Kind: EventRejected, Actor: "user:" + actor.Username,
			Detail: map[string]any{"reason": reason}})
	})
	if err != nil {
		return nil, err
	}
	if closed {
		return nil, ErrProposalClosed
	}
	return s.GetProposal(ctx, id, true, &Approver{UserID: actor.UserID, Username: actor.Username})
}

// Replan plans a stale or waiting proposal again against the target as it is now. Its approvals are cleared: people approved the old plan, not this one.
func (s *Service) Replan(ctx context.Context, actor ApproverActor, id string) (*Proposal, error) {
	if !s.mayAct {
		return nil, ErrActionsDisabled
	}
	p, err := s.store.getProposal(ctx, id)
	if err != nil {
		return nil, err
	}
	if p.Status != ProposalStale && !isOpen(p.Status) {
		return nil, ErrNotReplannable
	}
	t, err := s.taskWithBindings(ctx, p.TaskID)
	if err != nil {
		return nil, err
	}
	if err := s.actionsAllowed(ctx, t); err != nil {
		return nil, err
	}
	if t.RunAs != p.RunAs {
		return nil, fmt.Errorf("%w: the task now runs as someone else", ErrProposalClosed)
	}
	i := slices.IndexFunc(t.Actions, func(b ActionBinding) bool { return b.Source == p.Source && b.Action == p.Action })
	if p.UndoOf == "" && i < 0 {
		return nil, fmt.Errorf("%w: the task is no longer bound to %s", ErrProposalClosed, p.Action)
	}
	sa, err := s.lookupServed(ctx, p.Source, p.Action)
	if err != nil {
		return nil, err
	}
	call := p.call()
	call.ManifestDigest, call.Request.Precondition = sa.digest, ""
	plan, receipt, err := s.hub.PlanTool(ctx, call)
	if err != nil {
		return nil, fmt.Errorf("planning again: %w", err)
	}
	pp := planOf(plan)
	if pp.Precondition == "" {
		return nil, errors.New("the runner's plan has no precondition")
	}
	if p.TriggerTarget != nil && (i < 0 || !t.Actions[i].AnyTarget) {
		if err := checkPlanTarget(pp, p.TriggerTarget); err != nil {
			return nil, err
		}
	}
	now := s.now().UTC()
	planJSON, _ := json.Marshal(pp)
	receiptJSON, _ := json.Marshal(receipt)
	var replanned bool
	err = s.proposalTx(ctx, id, func(tx pgx.Tx, cur *Proposal, _ *Task) error {
		// Planned outside the lock, since the runner is a network call; the proposal must still be in a state that may be replanned.
		if cur.Status != ProposalStale && !isOpen(cur.Status) {
			return nil
		}
		if _, err := tx.Exec(ctx, `DELETE FROM task_action_approvals WHERE proposal_id = $1`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE task_action_proposals SET status = 'pending', plan = $2, target = $3, target_kind = $4, manifest_digest = $5,
				plan_receipt = $6, approval_expires_at = NULL, approval_digest = NULL, error_code = '', error = '',
				expires_at = $7, execute_receipt = NULL, executed_at = NULL, finished_at = NULL, decided_by = '', decided_at = NULL, updated_at = $8
			WHERE id = $1`, id, planJSON, pp.Target, pp.TargetKind, sa.digest, receiptJSON, now.Add(s.cfg.Actions.ProposalTTL), now); err != nil {
			return err
		}
		replanned = true
		return appendEvent(ctx, tx, now, logEntry{ProposalID: id, TaskID: cur.TaskID, Kind: EventReplanned, Actor: "user:" + actor.Username,
			Detail: map[string]any{"summary": pp.Summary, "target": pp.Target, "was": cur.Status}})
	})
	if err != nil {
		return nil, err
	}
	if !replanned {
		return nil, ErrNotReplannable
	}
	if p.ApprovalsRequired == 0 {
		// Planned again by a person, it runs as it would have, without approval.
		s.runWithoutApproval(ctx, id, "user:"+actor.Username)
		return s.GetProposal(ctx, id, true, &Approver{UserID: actor.UserID, Username: actor.Username})
	}
	out, err := s.GetProposal(ctx, id, true, &Approver{UserID: actor.UserID, Username: actor.Username})
	if err == nil {
		s.notifyApprovers(ctx, t, out)
	}
	return out, err
}

// Undo proposes the inverse of a succeeded action, as its plugin returned it, planned against the target as it is now. It is a write like any other and needs at least as many approvals as the action it undoes.
func (s *Service) Undo(ctx context.Context, actor ApproverActor, id string) (*Proposal, error) {
	if !s.mayAct {
		return nil, ErrActionsDisabled
	}
	orig, err := s.store.getProposal(ctx, id)
	if err != nil {
		return nil, err
	}
	switch {
	case orig.Status != ProposalSucceeded, orig.UndoneBy != "":
		return nil, fmt.Errorf("%w: only a succeeded action that has not been undone can be", ErrNotUndoable)
	case orig.Reversibility == string(pluginsdk.ReversibilityIrreversible):
		return nil, fmt.Errorf("%w: its plugin declares it irreversible", ErrNotUndoable)
	case orig.Reversibility == string(pluginsdk.ReversibilitySelfHealing):
		return nil, fmt.Errorf("%w: it heals itself, so there is nothing to undo", ErrNotUndoable)
	case orig.Reversibility != string(pluginsdk.ReversibilityReversible), orig.Result == nil, orig.Result.Undo == nil:
		return nil, fmt.Errorf("%w: its plugin returned no undo", ErrNotUndoable)
	}
	if NeedsRecentSignIn(orig.Risk, orig.Reversibility) && !auth.SignedInRecently(actor.AuthenticatedAt, s.now().UTC()) {
		return nil, ErrReauthRequired
	}
	t, err := s.taskWithBindings(ctx, orig.TaskID)
	if err != nil {
		return nil, err
	}
	if err := s.actionsAllowed(ctx, t); err != nil {
		return nil, err
	}
	if t.RunAs != orig.RunAs {
		return nil, fmt.Errorf("%w: the task now runs as someone else", ErrNotUndoable)
	}
	undo := orig.Result.Undo
	sa, err := s.lookupServed(ctx, orig.Source, undo.Action)
	if err != nil {
		return nil, err
	}
	if sa.spec.ReadOnly() {
		return nil, fmt.Errorf("%w: its undo only reads", ErrNotUndoable)
	}
	// The undo comes from the plugin, not the model, and is held to the inverse's own manifest entry all the same.
	params, err := checkCallParams(sa.spec, ActionBinding{}, undo.Params)
	if err != nil {
		return nil, fmt.Errorf("%w: its undo's parameters do not fit the manifest: %v", ErrNotUndoable, err)
	}
	newID := uuid.NewString()
	call := pluginserve.ToolCall{Source: orig.Source, ID: newID, ManifestDigest: sa.digest,
		Request: pluginsdk.ToolRequest{Tool: undo.Action, Params: params, Identity: orig.actor, Origin: orig.origin}}
	plan, receipt, err := s.hub.PlanTool(ctx, call)
	if err != nil {
		return nil, fmt.Errorf("planning the undo: %w", err)
	}
	pp := planOf(plan)
	if pp.Precondition == "" {
		return nil, errors.New("the runner's plan has no precondition")
	}
	now := s.now().UTC()
	required := max(orig.ApprovalsRequired, minApprovals(int(sa.spec.Risk), string(sa.spec.Reversibility), sa.policy.Approvals))
	// The undo waits on whoever the action's binding names now, or on who the action waited on; failing both, on the person asking for it.
	approvers := orig.Approvers
	if i := slices.IndexFunc(t.Actions, func(b ActionBinding) bool { return b.Source == orig.Source && b.Action == orig.Action }); i >= 0 && len(t.Actions[i].Approvers) > 0 {
		approvers = t.Actions[i].Approvers
	}
	if len(approvers) == 0 {
		approvers = []ApproverRef{{Type: ApproverUser, ID: actor.UserID}}
	}
	np := newProposal{
		ID: newID, TaskID: orig.TaskID, RunID: orig.RunID, Source: orig.Source, Action: undo.Action, Params: params,
		Risk: max(int(sa.spec.Risk), orig.Risk), Reversibility: string(sa.spec.Reversibility), ManifestDigest: sa.digest,
		RunAs: orig.RunAs, Actor: orig.actor, Origin: orig.origin,
		Reason: truncate("Undo of "+orig.Action+" on "+orig.Target+", asked for by "+actor.Username+".", 1000),
		Plan:   pp, TriggerTarget: orig.TriggerTarget, ApprovalsRequired: required, Approvers: approvers,
		ExpiresAt: now.Add(s.cfg.Actions.ProposalTTL), PlanReceipt: receipt, UndoOf: orig.ID,
	}
	err = s.store.insertProposal(ctx, np, now, logEntry{ProposalID: newID, TaskID: orig.TaskID, Kind: EventUndoProposed, Actor: "user:" + actor.Username,
		Detail: map[string]any{"undo_of": orig.ID, "action": undo.Action, "params": params, "summary": pp.Summary}})
	if err != nil {
		if strings.Contains(err.Error(), "task_action_proposals_undo_key") {
			return nil, fmt.Errorf("%w: an undo of it is already waiting or done", ErrNotUndoable)
		}
		return nil, err
	}
	if required == 0 {
		// Undoing a change that ran without approval is asked for by a person, and runs the same way.
		s.runWithoutApproval(ctx, newID, "user:"+actor.Username)
		return s.GetProposal(ctx, newID, true, &Approver{UserID: actor.UserID, Username: actor.Username})
	}
	out, err := s.GetProposal(ctx, newID, true, &Approver{UserID: actor.UserID, Username: actor.Username})
	if err == nil {
		s.notifyApprovers(ctx, t, out)
	}
	return out, err
}

// closeOpenProposals refuses a task's open proposals inside tx, when the task is saved: they were made under a definition that no longer exists.
func closeOpenProposals(ctx context.Context, tx pgx.Tx, taskID, reason, actor string) error {
	rows, err := tx.Query(ctx, `
		UPDATE task_action_proposals SET status = 'refused', error_code = $2, error = $3, finished_at = NOW(), updated_at = NOW()
		WHERE task_id = $1 AND status IN ('pending', 'approving') RETURNING id`, taskID, ActionCodeDefinitionChanged, reason)
	if err != nil {
		return fmt.Errorf("closing open proposals: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := appendEvent(ctx, tx, time.Now(), logEntry{ProposalID: id, TaskID: taskID, Kind: EventRefused, Actor: actor,
			Detail: map[string]any{"error_code": ActionCodeDefinitionChanged, "reason": reason}}); err != nil {
			return err
		}
	}
	return nil
}

// expireProposals is the scheduler's upkeep: proposals past their expiry expire, approval windows that closed are cleared, and an execute whose replica went away is failed, since nobody knows whether it ran.
func (s *Service) expireProposals(ctx context.Context, now time.Time) error {
	tx, err := s.store.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	type row struct{ id, taskID string }
	collect := func(sql string, args ...any) ([]row, error) {
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
			var out row
			return out, r.Scan(&out.id, &out.taskID)
		})
	}
	expired, err := collect(`
		UPDATE task_action_proposals SET status = 'expired', finished_at = $1, updated_at = $1
		WHERE status IN ('pending', 'approving') AND expires_at <= $1 RETURNING id, task_id`, now)
	if err != nil {
		return fmt.Errorf("expiring proposals: %w", err)
	}
	for _, r := range expired {
		if err := appendEvent(ctx, tx, now, logEntry{ProposalID: r.id, TaskID: r.taskID, Kind: EventExpired, Actor: "marmot"}); err != nil {
			return err
		}
	}
	closed, err := collect(`
		WITH closed AS (
			UPDATE task_action_proposals SET status = 'pending', approval_expires_at = NULL, approval_digest = NULL, updated_at = $1
			WHERE status = 'approving' AND approval_expires_at <= $1 RETURNING id, task_id)
		SELECT id, task_id FROM closed`, now)
	if err != nil {
		return fmt.Errorf("closing approval windows: %w", err)
	}
	for _, r := range closed {
		if _, err := tx.Exec(ctx, `DELETE FROM task_action_approvals WHERE proposal_id = $1`, r.id); err != nil {
			return err
		}
		if err := appendEvent(ctx, tx, now, logEntry{ProposalID: r.id, TaskID: r.taskID, Kind: EventApprovalWindowClosed, Actor: "marmot"}); err != nil {
			return err
		}
	}
	lost, err := collect(`
		UPDATE task_action_proposals SET status = 'failed', error_code = 'interrupted',
			error = 'Marmot stopped while this action was being sent; it may or may not have run. Check the target.', finished_at = $1, updated_at = $1
		WHERE status = 'executing' AND executed_at <= $2 RETURNING id, task_id`, now, now.Add(-executingStale))
	if err != nil {
		return fmt.Errorf("failing lost executes: %w", err)
	}
	for _, r := range lost {
		if err := appendEvent(ctx, tx, now, logEntry{ProposalID: r.id, TaskID: r.taskID, Kind: EventFailed, Actor: "marmot",
			Detail: map[string]any{"error_code": "interrupted"}}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// notifyOwner tells the principal a task runs as, when it is a user, that a change did not go as planned.
func (s *Service) notifyOwner(ctx context.Context, t *Task, title, message string, data map[string]any) {
	if s.notifier == nil || t == nil || t.RunAs.Type != RunAsUser {
		return
	}
	data["task_name"] = t.Name
	err := s.notifier.Create(context.WithoutCancel(ctx), notification.CreateNotificationInput{
		Recipients: []notification.Recipient{{Type: notification.RecipientTypeUser, ID: t.RunAs.ID}},
		Type:       notification.TypeSystem, Title: truncate(title, 255), Message: message, Data: data,
	})
	if err != nil {
		log.Warn().Err(err).Str("task_id", t.ID).Msg("Notifying a task's owner failed")
	}
}
