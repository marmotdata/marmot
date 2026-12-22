package actions

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Approve records a person's approval of a change and, once enough different people have approved, sends it and returns how it ended. version is the Proposal.Version the person was shown, and ErrPlanChanged says it has been planned again since. typed is what a sole admin typed for Proposal.ConfirmName, and is ignored otherwise.
//
// The first approval fixes the digest and the window, so everyone approves exactly the same thing. How many must approve is worked out again on each approval, in the same transaction, from who may approve at that moment.
func (s *Service) Approve(ctx context.Context, who Person, id, version, typed string) (*Proposal, error) {
	if err := s.deciding(ctx, who); err != nil {
		return nil, err
	}
	p, err := s.load(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.known(ctx, s.db, p, who); err != nil {
		if errors.Is(err, ErrNotFound) {
			_ = s.refuseApproval(ctx, p, who, errors.New("they did not ask for it and may not approve it"))
		}
		return nil, err
	}
	if !isOpen(p.Status) || !p.ExpiresAt.After(s.now()) {
		return nil, ErrClosed
	}
	// Asked outside the transaction, since it may take a while: where the tool runs, whether it is still the tool that was planned and whether anything stops it.
	sa, err := s.beforeApproval(ctx, p)
	if err != nil {
		return nil, s.refuseApproval(ctx, p, who, err)
	}
	now := s.now().UTC()
	var (
		refusal error
		ready   bool
	)
	err = s.locked(ctx, id, func(tx pgx.Tx, p *Proposal) error {
		if err := changed(p, sa); err != nil {
			refusal = err
			return nil
		}
		ready, err = s.approve(ctx, tx, p, sa, who, version, typed, now)
		var r *approvalRefusal
		if errors.As(err, &r) {
			refusal = r.error
			if r.silent {
				return nil
			}
			return Append(ctx, tx, now, p.entry(EventApprovalRefused, who.subject(), map[string]any{"reason": r.Error()}))
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	if refusal != nil {
		return nil, refusal
	}
	if ready {
		s.execute(ctx, id)
	}
	return s.viewed(ctx, who, id)
}

// approvalRefusal is a refusal to log beside whatever else the transaction did. silent leaves it out of the log: the person is only asked for one more thing.
type approvalRefusal struct {
	error
	silent bool
}

func (r *approvalRefusal) Unwrap() error { return r.error }

func (s *Service) beforeApproval(ctx context.Context, p *Proposal) (*servedTool, error) {
	if err := s.unchanged(ctx, p); err != nil {
		return nil, err
	}
	if err := s.mayRun(ctx, p); err != nil {
		return nil, err
	}
	sa, err := s.lookup(ctx, p.Source, p.Action)
	if err != nil {
		return nil, err
	}
	if !sa.connected {
		return nil, ErrRunnerOffline
	}
	if err := changed(p, sa); err != nil {
		return nil, err
	}
	return sa, nil
}

func (s *Service) refuseApproval(ctx context.Context, p *Proposal, who Person, why error) error {
	if err := s.logEvent(ctx, p.entry(EventApprovalRefused, who.subject(), map[string]any{"reason": cleanLine(why.Error(), 500)})); err != nil {
		return errors.Join(why, err)
	}
	return why
}

// approve is Approve's transaction, with p locked. It reports whether p may now be sent.
func (s *Service) approve(ctx context.Context, tx pgx.Tx, p *Proposal, sa *servedTool, who Person, version, typed string, now time.Time) (bool, error) {
	no := func(err error) (bool, error) { return false, &approvalRefusal{error: err} }
	ask := func(err error) (bool, error) { return false, &approvalRefusal{error: err, silent: true} }
	if !isOpen(p.Status) || !p.ExpiresAt.After(now) {
		return no(ErrClosed)
	}
	// A change planned before plans had a version has none, and is planned again to get one.
	if version == "" || version != p.Version {
		return no(ErrPlanChanged)
	}
	destructive := p.Risk >= int(pluginsdk.RiskDestructive)
	if destructive {
		if err := s.deps.People.Lock(ctx, tx); err != nil {
			return false, err
		}
	}
	voters, err := s.electorate(ctx, tx, p)
	if err != nil {
		return false, err
	}
	all, pool := voters.all, active(voters.all)
	me, ok := find(pool, who.userID)
	if !ok {
		return no(ErrNotAllowed)
	}
	floor := max(p.approvalsFloor, minApprovals(sa.spec, sa.policy.Approvals), 1)
	rule := ruleFor(p.Risk, floor, pool)
	if rule == RuleSoleAdmin && p.ApprovalRule != RuleSoleAdmin {
		return no(fmt.Errorf("%w: fewer people may approve it than when it was planned", ErrPlanAgain))
	}
	if err := decider(p, me, rule, sa.policy); err != nil {
		return no(err)
	}
	if NeedsRecentSignIn(p.Risk, p.Reversibility) && !auth.SignedInRecently(who.authenticatedAt, now) {
		return ask(ErrReauthRequired)
	}
	if rule == RuleSoleAdmin {
		if err := soleAdminAccepted(floor, sa); err != nil {
			return no(err)
		}
		if name := confirmName(p); name == "" || typed != name {
			return ask(ErrConfirmTarget)
		}
	}

	lapsed := p.Status == StatusApproving && (p.ApprovalExpiresAt == nil || !p.ApprovalExpiresAt.After(now))
	if !lapsed && slices.ContainsFunc(p.Approvals, func(a Approval) bool { return a.UserID == who.userID }) {
		return no(ErrAlreadyApproved)
	}
	// Nothing is refused from here on, so every row changed below is logged with the events it causes.
	var events []Entry
	if lapsed {
		if err := clearApprovals(ctx, tx, p); err != nil {
			return false, err
		}
		events = append(events, p.entry(EventApprovalWindowClosed, byMarmot, nil))
	}
	// An approval counts only while its person may still give one.
	for _, a := range slices.Clone(p.Approvals) {
		m, ok := find(pool, a.UserID)
		if ok && decider(p, m, rule, sa.policy) == nil {
			continue
		}
		if _, err := tx.Exec(ctx, `DELETE FROM task_action_approvals WHERE proposal_id = $1 AND user_id = $2`, p.ID, a.UserID); err != nil {
			return false, fmt.Errorf("dropping an approval: %w", err)
		}
		p.Approvals = slices.DeleteFunc(p.Approvals, func(b Approval) bool { return b.UserID == a.UserID })
		events = append(events, p.entry(EventApprovalDropped, byMarmot, map[string]any{"user": a.Username, "reason": "they may no longer approve it"}))
	}
	if p.Status == StatusPending {
		if err := openWindow(p, sa, now); err != nil {
			return false, err
		}
		events = append(events, p.entry(EventApprovalOpened, who.subject(), map[string]any{
			"approval_expires_at": p.ApprovalExpiresAt.Format(time.RFC3339), "digest": hex.EncodeToString(p.approvalDigest)}))
	}
	p.approvalsFloor, p.ApprovalRule = floor, rule
	if _, err := tx.Exec(ctx, `
		INSERT INTO task_action_approvals (proposal_id, user_id, username, digest, authenticated_at, approved_at)
		VALUES ($1, $2, $3, $4, $5, $6)`, p.ID, who.userID, me.Username, p.approvalDigest, who.authenticatedAt, now); err != nil {
		return false, fmt.Errorf("recording the approval: %w", err)
	}
	given, need := len(p.Approvals)+1, needed(rule, floor)
	detail := map[string]any{
		"user_id": who.userID, "authenticated_at": who.authenticatedAt.UTC().Format(time.RFC3339), "digest": hex.EncodeToString(p.approvalDigest),
		"rule": rule, "given": given, "needed": need, "may_approve": usernames(pool),
	}
	if destructive {
		if p.ApproverRecord, err = approverRecord(ctx, tx, p, all); err != nil {
			return false, err
		}
		detail["approvers"] = p.ApproverRecord
	}
	if rule == RuleSoleAdmin {
		detail["typed_target"] = true
	}
	events = append(events, p.entry(EventApproved, who.subject(), detail))
	ready := given >= need
	if ready {
		if err := s.start(ctx, tx, p, who.subject(), now); err != nil {
			return false, err
		}
		events = append(events, p.entry(EventExecuting, who.subject(), map[string]any{"approvals": given, "rule": rule}))
	} else if err := saveApproval(ctx, tx, p, now); err != nil {
		return false, err
	}
	for _, e := range events {
		if err := Append(ctx, tx, now, e); err != nil {
			return false, err
		}
	}
	return ready, nil
}

// openWindow fixes what is being approved and until when.
func openWindow(p *Proposal, sa *servedTool, now time.Time) error {
	until := now.Add(sa.window())
	if p.ExpiresAt.Before(until) {
		until = p.ExpiresAt
	}
	until = until.Truncate(time.Second)
	digest, err := digestOf(p, until)
	if err != nil {
		return err
	}
	p.ApprovalExpiresAt, p.approvalDigest = &until, digest
	return nil
}

func digestOf(p *Proposal, until time.Time) ([]byte, error) {
	subject, err := pluginserve.ApprovalSubjectFor(p.call(), until)
	if err != nil {
		return nil, err
	}
	return pluginserve.ApprovalDigest(subject)
}

// clearApprovals forgets every approval of p and makes it pending in memory. Its caller saves the row, once: see saveApproval.
func clearApprovals(ctx context.Context, tx pgx.Tx, p *Proposal) error {
	if _, err := tx.Exec(ctx, `DELETE FROM task_action_approvals WHERE proposal_id = $1`, p.ID); err != nil {
		return fmt.Errorf("clearing approvals: %w", err)
	}
	p.Status, p.ApprovalExpiresAt, p.approvalDigest, p.Approvals = StatusPending, nil, nil, []Approval{}
	return nil
}

// saveApproval saves a proposal still collecting approvals. A transaction writes a proposal once, here or in start: Postgres checks a row's foreign keys again when it is written twice, which would make an approval wait for a task that is being deleted while the deletion waits for the approval.
func saveApproval(ctx context.Context, tx pgx.Tx, p *Proposal, now time.Time) error {
	if _, err := tx.Exec(ctx, `
		UPDATE task_action_proposals SET status = 'approving', approval_expires_at = $2, approval_digest = $3, approvals_required = $4, approval_rule = $5, updated_at = $6, approver_record = $7
		WHERE id = $1`, p.ID, p.ApprovalExpiresAt, p.approvalDigest, p.approvalsFloor, p.ApprovalRule, now, p.ApproverRecord); err != nil {
		return fmt.Errorf("saving the approval: %w", err)
	}
	return nil
}

// known checks that who asked for p or may approve it, which is what turning it down, planning it again and undoing it take, and ErrNotFound otherwise: anyone else learns nothing about a change, not even that it exists. It comes before anything that depends on p.
func (s *Service) known(ctx context.Context, q Queryer, p *Proposal, who Person) error {
	voters, err := s.electorate(ctx, q, p)
	if err != nil {
		return err
	}
	if m, ok := find(active(voters.all), who.userID); ok && (m.counts || m.Admin) {
		return nil
	}
	if (p.RunAs.Type != ApproverUser || p.RunAs.ID != who.userID) && p.undoAskedBy != who.userID {
		return ErrNotFound
	}
	var isActive bool
	if err := q.QueryRow(ctx, `SELECT COALESCE((SELECT active FROM users WHERE id = $1), false)`, who.userID).Scan(&isActive); err != nil {
		return fmt.Errorf("reading the person's account: %w", err)
	}
	if !isActive {
		return ErrNotFound
	}
	return nil
}

// mayStillUse is mayUse for an account as it stands now, rather than as it stood when its request was authenticated.
func (s *Service) mayStillUse(ctx context.Context, kind, id string) error {
	for _, need := range [][2]string{{"tool", "use"}, {"assets", "view"}} {
		ok, err := s.deps.People.Holds(ctx, s.db, kind, id, need[0], need[1])
		if err != nil {
			return err
		}
		if !ok {
			return denied("You need permission to use tools and to view assets.")
		}
	}
	return nil
}

// askerMayStill checks whoever asked for p: the person who asked for an undo, so a change can be undone after whoever made it has left, and otherwise who it acts as.
func (s *Service) askerMayStill(ctx context.Context, p *Proposal) error {
	kind, id := p.RunAs.Type, p.RunAs.ID
	if p.undoAskedBy != "" {
		kind, id = ApproverUser, p.undoAskedBy
	}
	err := s.mayStillUse(ctx, kind, id)
	var r *Refusal
	if errors.As(err, &r) {
		return denied("whoever asked for it is no longer active or may no longer use tools")
	}
	return err
}

// Reject closes a change without running it, however many people have approved it. Whoever may approve it can, and so can whoever asked for it.
func (s *Service) Reject(ctx context.Context, who Person, id, reason string) (*Proposal, error) {
	if err := s.deciding(ctx, who); err != nil {
		return nil, err
	}
	now := s.now().UTC()
	reason = cleanLine(reason, 1000)
	err := s.locked(ctx, id, func(tx pgx.Tx, p *Proposal) error {
		if err := s.known(ctx, tx, p, who); err != nil {
			return err
		}
		if !isOpen(p.Status) {
			return ErrClosed
		}
		if _, err := tx.Exec(ctx, `
			UPDATE task_action_proposals SET status = 'rejected', decided_by = $2, decided_at = $3, finished_at = $3, error = $4, updated_at = $3
			WHERE id = $1`, p.ID, cleanLine(who.subject(), 255), now, reason); err != nil {
			return fmt.Errorf("rejecting the change: %w", err)
		}
		return Append(ctx, tx, now, p.entry(EventRejected, who.subject(), map[string]any{"reason": reason}))
	})
	if err != nil {
		return nil, err
	}
	return s.viewed(ctx, who, id)
}

// Replan plans a waiting change, or one whose target moved on, against the target as it is now. Its approvals are cleared, since people approved the old plan.
func (s *Service) Replan(ctx context.Context, who Person, id string) (*Proposal, error) {
	if err := s.deciding(ctx, who); err != nil {
		return nil, err
	}
	p, err := s.load(ctx, id)
	if err != nil {
		return nil, err
	}
	plannable := func(p *Proposal) bool { return p.Status == StatusStale || isOpen(p.Status) }
	if err := s.known(ctx, s.db, p, who); err != nil {
		return nil, err
	}
	if err := s.mayStillUse(ctx, ApproverUser, who.userID); err != nil {
		return nil, err
	}
	if !plannable(p) {
		return nil, ErrNotPlannable
	}
	if err := s.follow(ctx, p); err != nil {
		return nil, err
	}
	if err := s.mayRun(ctx, p); err != nil {
		return nil, err
	}
	if err := s.askerMayStill(ctx, p); err != nil {
		return nil, refused("It cannot be planned again: %v.", err)
	}
	sa, err := s.lookup(ctx, p.Source, p.Action)
	if err != nil {
		return nil, err
	}
	if sa.spec.ReadOnly() {
		return nil, denied("%s only reads now, so there is nothing to approve.", p.Action)
	}
	if p.Params, err = checkParams(sa.spec, p.Params); err != nil {
		return nil, refused("It cannot be planned again: %v.", err)
	}
	risk := int(sa.spec.Risk)
	if p.UndoOf != "" {
		risk = max(risk, p.Risk)
	}
	was := p.Status
	p.Risk, p.Reversibility = risk, string(sa.spec.Reversibility)
	p.approvalsFloor = max(p.approvalsFloor, minApprovals(sa.spec, sa.policy.Approvals))
	if risk >= int(pluginsdk.RiskDestructive) {
		p.approvalsFloor = max(p.approvalsFloor, 2)
	}
	receipt, may, err := s.plan(ctx, p, sa)
	if err != nil {
		return nil, err
	}
	plan, err := jsonOf(p.Plan)
	if err != nil {
		return nil, err
	}
	planned, err := jsonOf(p.planned)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	err = s.locked(ctx, id, func(tx pgx.Tx, cur *Proposal) error {
		// The plan was made outside the lock, since the runner is a network call away.
		if !plannable(cur) {
			return ErrNotPlannable
		}
		if err := clearApprovals(ctx, tx, cur); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE task_action_proposals SET status = 'pending', approval_expires_at = NULL, approval_digest = NULL, updated_at = $14, params = $2, plan = $3, target = $4, target_kind = $5, manifest_digest = $6, plan_receipt = $7,
				risk = $8, reversibility = $9, approvals_required = $10, approval_rule = $11, version = $12, approver_record = NULL, planned_approvers = $15, expires_at = $13, source = $16, config_hash = $17,
				error_code = '', error = '', execute_receipt = NULL, result = NULL, executed_at = NULL, finished_at = NULL, decided_by = '', decided_at = NULL
			WHERE id = $1`, id, p.Params, plan, p.Target, p.TargetKind, p.ManifestDigest, receiptJSON(receipt),
			p.Risk, p.Reversibility, p.approvalsFloor, p.ApprovalRule, p.Version, now.Add(s.cfg.ProposalTTL), now, planned, p.Source, configHash(p))
		if isUndoTaken(err) {
			return fmt.Errorf("%w: an undo of it is already waiting or done", ErrNotUndoable)
		}
		if err != nil {
			return fmt.Errorf("saving the new plan: %w", err)
		}
		return Append(ctx, tx, now, cur.entry(EventReplanned, who.subject(), map[string]any{
			"source": p.Source, "summary": p.Plan.Summary, "target": p.Target, "was": was, "approvals_required": p.approvalsFloor, "approval_rule": p.ApprovalRule, "may_approve": may}))
	})
	if err != nil {
		return nil, err
	}
	return s.settleFor(ctx, who, p)
}

// settleFor is settle for a person's own request.
func (s *Service) settleFor(ctx context.Context, who Person, p *Proposal) (*Proposal, error) {
	if p.approvalsFloor == 0 {
		if err := s.runWithoutApproval(ctx, p.ID, who.subject()); err != nil {
			return nil, err
		}
	} else {
		s.announceWaiting(ctx, p.ID)
	}
	return s.viewed(ctx, who, p.ID)
}

// Undo plans the inverse of a change that ran, as its plugin returned it, against the target as it is now. It is a change like any other and needs at least as many approvals as the one it undoes.
func (s *Service) Undo(ctx context.Context, who Person, id string) (*Proposal, error) {
	if err := s.deciding(ctx, who); err != nil {
		return nil, err
	}
	orig, err := s.load(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := s.known(ctx, s.db, orig, who); err != nil {
		return nil, err
	}
	if err := s.mayAskUndo(ctx, orig, who); err != nil {
		return nil, err
	}
	if err := s.mayStillUse(ctx, ApproverUser, who.userID); err != nil {
		return nil, err
	}
	if err := undoable(orig); err != nil {
		return nil, err
	}
	now := s.now().UTC()
	if NeedsRecentSignIn(orig.Risk, orig.Reversibility) && !auth.SignedInRecently(who.authenticatedAt, now) {
		return nil, ErrReauthRequired
	}
	undo := orig.Result.Undo
	p := &Proposal{
		ID: uuid.NewString(), TaskID: orig.TaskID, TaskName: orig.TaskName, RunID: orig.RunID, Origin: orig.Origin, PipelineID: orig.PipelineID, Source: orig.Source, binding: orig.binding, Action: undo.Action, Params: undo.Params,
		RunAs: orig.RunAs, actor: orig.actor, Approvers: orig.Approvers, TriggerTarget: orig.TriggerTarget, UndoOf: orig.ID, undoAskedBy: who.userID,
		Reason: Reason{Text: cleanLine("Undo of "+orig.Action+" on "+orig.Target+", asked for by "+who.username+".", 1000), WrittenBy: AuthorMarmot},
	}
	if err := s.follow(ctx, p); err != nil {
		return nil, err
	}
	if err := s.mayRun(ctx, p); err != nil {
		return nil, err
	}
	if err := s.isInverse(ctx, orig, undo.Action); err != nil {
		return nil, err
	}
	sa, err := s.lookup(ctx, p.Source, p.Action)
	if err != nil {
		return nil, err
	}
	if sa.spec.ReadOnly() {
		return nil, fmt.Errorf("%w: its undo only reads", ErrNotUndoable)
	}
	// The undo comes from the plugin rather than a model, and is held to its own manifest entry all the same.
	if p.Params, err = checkParams(sa.spec, undo.Params); err != nil {
		return nil, fmt.Errorf("%w: its undo does not fit the plugin's own rules: %v", ErrNotUndoable, err)
	}
	p.Risk, p.Reversibility, p.ManifestDigest = max(int(sa.spec.Risk), orig.Risk), string(sa.spec.Reversibility), sa.digest
	p.approvalsFloor = max(orig.approvalsFloor, minApprovals(sa.spec, sa.policy.Approvals))
	receipt, may, err := s.plan(ctx, p, sa)
	if err != nil {
		return nil, err
	}
	p.ProposedAt, p.ExpiresAt = now, now.Add(s.cfg.ProposalTTL)
	if err := s.insert(ctx, p, receipt, 0, p.entry(EventUndoProposed, who.subject(), map[string]any{
		"undo_of": orig.ID, "source": p.Source, "pipeline_id": p.PipelineID, "action": p.Action, "params": p.Params, "target": p.Target, "summary": p.Plan.Summary,
		"approvals_required": p.approvalsFloor, "approval_rule": p.ApprovalRule, "may_approve": may})); err != nil {
		return nil, err
	}
	return s.settleFor(ctx, who, p)
}

// mayAskUndo checks that who, whom orig is known to, is someone its undo would be known to: being named for a change is no say in undoing it.
func (s *Service) mayAskUndo(ctx context.Context, orig *Proposal, who Person) error {
	undo := *orig
	undo.UndoOf = orig.ID
	err := s.known(ctx, s.db, &undo, who)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: undoing it is for whoever asked for it and those who may approve changes to %s without being named", ErrNotAllowed, orig.Source)
	}
	return err
}

// isInverse checks that tool is what the plugin declares undoes orig's, so what a plugin returned in an answer cannot be some other change under the name of an undo.
func (s *Service) isInverse(ctx context.Context, orig *Proposal, tool string) error {
	served, _, err := s.report(ctx, orig.Source)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(served.Manifest, func(t pluginsdk.ToolSpec) bool { return t.Name == orig.Action })
	if i < 0 || served.Manifest[i].Inverse != tool {
		return fmt.Errorf("%w: its plugin does not say that %s undoes %s", ErrNotUndoable, tool, orig.Action)
	}
	return nil
}

func undoable(p *Proposal) error {
	switch {
	case p.undoUnknown:
		return fmt.Errorf("%w: an undo of it may already have run, and nobody can say. Look at the target", ErrNotUndoable)
	case p.Status != StatusSucceeded || p.UndoneBy != "":
		return fmt.Errorf("%w: only a change that ran and has not been undone can be", ErrNotUndoable)
	case p.Reversibility == string(pluginsdk.ReversibilityIrreversible):
		return fmt.Errorf("%w: its plugin says it is irreversible", ErrNotUndoable)
	case p.Reversibility == string(pluginsdk.ReversibilitySelfHealing):
		return fmt.Errorf("%w: it heals itself, so there is nothing to undo", ErrNotUndoable)
	case p.Result != nil && p.Result.Undo == nil && p.Result.UndoDropped != "":
		return fmt.Errorf("%w: %s", ErrNotUndoable, p.Result.UndoDropped)
	case p.Reversibility != string(pluginsdk.ReversibilityReversible) || p.Result == nil || p.Result.Undo == nil:
		return fmt.Errorf("%w: its plugin returned no undo", ErrNotUndoable)
	}
	return nil
}

// CloseOpen refuses a task's waiting changes inside tx, for when the task they were made under changes or goes, with why and who did it. One already sent is left to end as it does.
//
// To delete a task, lock its row FOR UPDATE, call this, then delete it: afterwards nothing says which changes were its own. The lock keeps a change from being added meanwhile, and every change of the task is locked here before the log is, since deleting the task then clears the link on all of them.
func CloseOpen(ctx context.Context, tx pgx.Tx, taskID, reason, actor string, at time.Time) error {
	reason = cleanLine(reason, 500)
	if _, err := tx.Exec(ctx, `SELECT 1 FROM task_action_proposals WHERE task_id = $1 ORDER BY id FOR NO KEY UPDATE`, taskID); err != nil {
		return fmt.Errorf("locking a task's changes: %w", err)
	}
	rows, err := tx.Query(ctx, `
		UPDATE task_action_proposals SET status = 'refused', error_code = $2, error = $3, finished_at = $4, updated_at = $4
		WHERE task_id = $1 AND status IN ('pending', 'approving') RETURNING id::text`, taskID, CodeDefinitionChanged, reason, at)
	if err != nil {
		return fmt.Errorf("closing waiting changes: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("closing waiting changes: %w", err)
	}
	for _, id := range ids {
		if err := Append(ctx, tx, at, Entry{ProposalID: id, TaskID: taskID, Kind: EventRefused, Actor: actor,
			Detail: map[string]any{"error_code": CodeDefinitionChanged, "reason": reason}}); err != nil {
			return err
		}
	}
	return nil
}

// MarkRefired records inside tx that a target went wrong again within window of a task's action on it succeeding: the newest such action not yet marked, for a circuit breaker to count. target_kind and the last part of the target must match. It reports whether there was one.
func MarkRefired(ctx context.Context, tx pgx.Tx, taskID, targetKind, name string, window time.Duration, now time.Time) (bool, error) {
	tag, err := tx.Exec(ctx, `
		UPDATE task_action_proposals SET refired_at = $5::timestamptz
		WHERE id = (SELECT id FROM task_action_proposals
			WHERE task_id = $1 AND status = 'succeeded' AND target_kind = $2
				AND split_part(target, '/', array_length(string_to_array(target, '/'), 1)) = $3
				AND executed_at >= $5::timestamptz - make_interval(secs => $4) AND refired_at IS NULL
			ORDER BY executed_at DESC LIMIT 1)`, taskID, targetKind, name, window.Seconds(), now)
	if err != nil {
		return false, fmt.Errorf("marking an action whose target went wrong again: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
