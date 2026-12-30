package actions

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

// Approve records a person's approval of a change and, once enough different people have approved, sends it and returns how it ended. version is the Proposal.Version the person was shown, and ErrPlanChanged says it has been planned again since. typed is what a sole admin typed for Proposal.ConfirmName, and is ignored otherwise.
//
// A ChatPerson may approve, in a direct message, only what one approval lets run, with no recent sign-in and no typed name, and only while Deps.ChatApprovals says so. ErrDecideInMarmot is the answer to anything else, and says why.
//
// The first approval fixes the digest and the window, so everyone approves exactly the same thing. How many must approve is worked out again on each approval, in the same transaction, from who may approve at that moment.
func (s *Service) Approve(ctx context.Context, who Person, id, version, typed string) (*Proposal, error) {
	return s.ApproveWith(ctx, who, id, version, ApproveOptions{Typed: typed})
}

// ApproveOptions is what an approval can say besides yes.
type ApproveOptions struct {
	// Typed is what a sole admin typed for Proposal.ConfirmName.
	Typed string
	// Reason is why, in the person's own words. A change that goes round what manages its target needs one from the first who approves it, and the others approve knowing it.
	Reason string
	// DontAskAgain says not to ask again about this tool on this target, for 30 days. When Marmot has to ask each time the answer is ErrNotInAdvance and nothing is approved.
	DontAskAgain bool
}

// ApproveWith is Approve with more to say.
func (s *Service) ApproveWith(ctx context.Context, who Person, id, version string, with ApproveOptions) (*Proposal, error) {
	with.Reason = cleanLine(with.Reason, 1000)
	if err := s.mayGive(ctx, s.db, who); err != nil {
		return nil, err
	}
	p, err := s.load(ctx, id)
	if err != nil {
		return nil, err
	}
	// Asked outside the transaction, since it may take a while: where the tool runs, whether it is still the tool that was planned and whether anything stops it.
	sa, err := s.facts().mayApprove(ctx, who, p)
	switch {
	case errors.Is(err, ErrNotFound):
		_ = s.refuseApproval(ctx, p, who, errors.New("they did not ask for it and may not approve it"))
		return nil, err
	case errors.Is(err, ErrClosed):
		return nil, err
	case err != nil:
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
		ready, err = s.approve(ctx, tx, p, sa, who, version, with, now)
		var r *approvalRefusal
		if errors.As(err, &r) {
			refusal = r.error
			if r.silent {
				return nil
			}
			return Append(ctx, tx, now, p.entry(EventApprovalRefused, who.subject(), map[string]any{"reason": r.Error(), "via": who.via()}))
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
	} else {
		s.settled(ctx, id, false)
	}
	return s.viewed(ctx, who, id)
}

// approvalRefusal is a refusal to log beside whatever else the transaction did. silent leaves it out of the log: the person is only asked for one more thing.
type approvalRefusal struct {
	error
	silent bool
}

func (r *approvalRefusal) Unwrap() error { return r.error }

func (s *Service) refuseApproval(ctx context.Context, p *Proposal, who Person, why error) error {
	if err := s.logEvent(ctx, p.entry(EventApprovalRefused, who.subject(), map[string]any{"reason": cleanLine(why.Error(), 500), "via": who.via()})); err != nil {
		return errors.Join(why, err)
	}
	return why
}

// approve is Approve's transaction, with p locked. It reports whether p may now be sent.
func (s *Service) approve(ctx context.Context, tx pgx.Tx, p *Proposal, sa *servedTool, who Person, version string, with ApproveOptions, now time.Time) (bool, error) {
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
	// Asked again now that the change is locked, since they may have lost it after their press was read.
	if who.chat != "" {
		if err := s.mayGive(ctx, tx, who); err != nil {
			return no(err)
		}
	}
	st, err := standingOf(p, voters, sa, who, now)
	if err != nil {
		return no(err)
	}
	if err := st.chatRefuses(who); err != nil {
		return ask(err)
	}
	if slices.Contains(st.needs, NeedsRecentSignInAgain) {
		return ask(ErrReauthRequired)
	}
	if slices.Contains(st.needs, NeedsConfirmName) && with.Typed != confirmName(p) {
		return ask(ErrConfirmTarget)
	}
	if slices.Contains(st.needs, NeedsReason) && with.Reason == "" {
		return ask(ErrReasonRequired)
	}
	if with.DontAskAgain {
		if err := inAdvance(p, sa); err != nil {
			return ask(err)
		}
	}
	me, pool, rule, floor := st.me, st.pool, st.rule, st.floor
	// Nothing is refused from here on, so every row changed below is logged with the events it causes.
	var events []Entry
	if st.lapsed {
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
		if err := openWindow(p, sa, now, p.ExpiresAt); err != nil {
			return false, err
		}
		events = append(events, p.entry(EventApprovalOpened, who.subject(), map[string]any{
			"approval_expires_at": p.ApprovalExpiresAt.Format(time.RFC3339), "digest": hex.EncodeToString(p.approvalDigest)}))
	}
	p.approvalsFloor, p.ApprovalRule = floor, rule
	if _, err := tx.Exec(ctx, `
		INSERT INTO task_action_approvals (proposal_id, user_id, username, digest, authenticated_at, approved_at, reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7)`, p.ID, who.userID, me.Username, p.approvalDigest, who.signInOnRecord(), now, with.Reason); err != nil {
		return false, fmt.Errorf("recording the approval: %w", err)
	}
	given, need := len(p.Approvals)+1, needed(rule, floor)
	detail := map[string]any{
		"user_id": who.userID, "via": who.via(), "digest": hex.EncodeToString(p.approvalDigest),
		"rule": rule, "given": given, "needed": need, "may_approve": usernames(pool),
	}
	if with.Reason != "" {
		detail["reason"] = with.Reason
	}
	if who.chat == "" {
		detail["authenticated_at"] = who.authenticatedAt.UTC().Format(time.RFC3339)
	}
	if destructive {
		if p.ApproverRecord, err = approverRecord(ctx, tx, p, voters.all); err != nil {
			return false, err
		}
		detail["approvers"] = p.ApproverRecord
	}
	if rule == RuleSoleAdmin {
		detail["typed_target"] = true
	}
	events = append(events, p.entry(EventApproved, who.subject(), detail))
	if with.DontAskAgain {
		set, err := setAllow(ctx, tx, p, sa, who, now)
		if err != nil {
			return false, err
		}
		events = append(events, set...)
	}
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

// openWindow fixes what is being approved and until when, which is never after last.
func openWindow(p *Proposal, sa *servedTool, now, last time.Time) error {
	until := now.Add(sa.window())
	if last.Before(until) {
		until = last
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
	return knownTo(p, voters, who, func() error { return stillActive(ctx, q, who) })
}

func knownTo(p *Proposal, voters *electorate, who Person, isActive func() error) error {
	if m, ok := find(active(voters.all), who.userID); ok && (m.counts || m.Admin) {
		return nil
	}
	if !askedFor(p, who) {
		return ErrNotFound
	}
	return isActive()
}

func stillActive(ctx context.Context, q Queryer, who Person) error {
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
	return s.facts().askerMayStill(ctx, p)
}

func (f *facts) askerMayStill(ctx context.Context, p *Proposal) error {
	by := p.AskedBy()
	err := f.mayStillUse(ctx, by.Type, by.ID)
	var r *Refusal
	if errors.As(err, &r) {
		return denied("whoever asked for it is no longer active or may no longer use tools")
	}
	return err
}

// Reject closes a change without running it, however many people have approved it. Whoever may approve it can, and so can whoever asked for it, with no permission to approve and whatever has changed since. It takes a ChatPerson too, since it only ever stops something.
func (s *Service) Reject(ctx context.Context, who Person, id, reason string) (*Proposal, error) {
	// Asked first, so that nobody else can have a change locked.
	if err := s.stopping(ctx, who); err != nil {
		return nil, err
	}
	if !who.approves {
		p, err := s.load(ctx, id)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		// The same answer whether there is no such change or it is someone else's.
		if err != nil || !askedFor(p, who) {
			return nil, errMayNotApprove
		}
	}
	now := s.now().UTC()
	reason = cleanLine(reason, 1000)
	err := s.locked(ctx, id, func(tx pgx.Tx, p *Proposal) error {
		// Said after the fact, which moves the decision's time so that whoever was told of it hears why
		explains := p.Status == StatusRejected && p.Error == "" && reason != "" && p.DecidedBy == cleanLine(who.subject(), 255)
		if err := s.facts().mayReject(ctx, tx, who, p); err != nil && (!explains || !errors.Is(err, ErrClosed)) {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE task_action_proposals SET status = 'rejected', decided_by = $2, decided_at = $3, finished_at = $3, error = $4, updated_at = $3
			WHERE id = $1`, p.ID, cleanLine(who.subject(), 255), now, reason); err != nil {
			return fmt.Errorf("rejecting the change: %w", err)
		}
		return Append(ctx, tx, now, p.entry(EventRejected, who.subject(), map[string]any{"reason": reason, "via": who.via()}))
	})
	if err != nil {
		return nil, err
	}
	s.settled(ctx, id, false)
	return s.viewed(ctx, who, id)
}

// Replan plans a waiting change, one that was declined or one whose target moved on, against the target as it is now. Its approvals are cleared, since people approved the old plan.
func (s *Service) Replan(ctx context.Context, who Person, id string) (*Proposal, error) {
	if err := s.mayPlan(ctx, who); err != nil {
		return nil, err
	}
	p, err := s.load(ctx, id)
	if err != nil {
		return nil, err
	}
	sa, err := s.facts().mayReplan(ctx, who, p)
	if err != nil {
		return nil, err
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
	evidence, err := evidenceJSON(p)
	if err != nil {
		return nil, err
	}
	now := s.now().UTC()
	err = s.locked(ctx, id, func(tx pgx.Tx, cur *Proposal) error {
		// The plan was made outside the lock, since the runner is a network call away.
		if !plannable(cur) {
			return ErrNotPlannable
		}
		// Who may take a no back was asked of the one there was then
		if cur.Status == StatusRejected && (was != StatusRejected || p.DecidedAt == nil || cur.DecidedAt == nil || !cur.DecidedAt.Equal(*p.DecidedAt)) {
			return ErrClosed
		}
		if err := clearApprovals(ctx, tx, cur); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			UPDATE task_action_proposals SET status = 'pending', approval_expires_at = NULL, approval_digest = NULL, updated_at = $14, params = $2, plan = $3, target = $4, target_kind = $5, manifest_digest = $6, plan_receipt = $7,
				risk = $8, reversibility = $9, approvals_required = $10, approval_rule = $11, version = $12, approver_record = NULL, standing_rule_id = NULL, planned_approvers = $15, expires_at = $13, source = $16, config_hash = $17, path = $18, path_evidence = $19, target_mrn = $20, approval_reason = $21,
				error_code = '', error = '', execute_receipt = NULL, result = NULL, executed_at = NULL, finished_at = NULL, decided_by = '', decided_at = NULL
			WHERE id = $1`, id, p.Params, plan, p.Target, p.TargetKind, p.ManifestDigest, receiptJSON(receipt),
			p.Risk, p.Reversibility, p.approvalsFloor, p.ApprovalRule, p.Version, now.Add(s.cfg.ProposalTTL), now, planned, p.Source, configHash(p), p.Path, evidence, p.TargetMRN, p.ApprovalReason)
		if isUndoTaken(err) {
			return errUndoTaken
		}
		if err != nil {
			return fmt.Errorf("saving the new plan: %w", err)
		}
		return Append(ctx, tx, now, cur.entry(EventReplanned, who.subject(), map[string]any{
			"source": p.Source, "summary": p.Plan.Summary, "target": p.Target, "path": p.Path, "path_evidence": p.PathEvidence, "target_mrn": p.TargetMRN, "was": was, planReceiptKey: receiptHash(receiptJSON(receipt)), "approvals_required": p.approvalsFloor, "approval_rule": p.ApprovalRule, "may_approve": may}))
	})
	if err != nil {
		return nil, err
	}
	return s.settleFor(ctx, who, p)
}

// FollowedUp says that the same change was made where p's target is defined, or that it need not be. Whoever asked for it or may approve it can say so.
func (s *Service) FollowedUp(ctx context.Context, who Person, id string) (*Proposal, error) {
	if err := s.deciding(ctx, who); err != nil {
		return nil, err
	}
	err := s.locked(ctx, id, func(tx pgx.Tx, p *Proposal) error {
		if err := s.facts().mayFollowUp(ctx, tx, who, p); err != nil {
			return err
		}
		return followedUp(ctx, tx, p, who.subject(), s.now().UTC())
	})
	if err != nil {
		return nil, err
	}
	return s.viewed(ctx, who, id)
}

func followedUp(ctx context.Context, tx pgx.Tx, p *Proposal, by string, now time.Time) error {
	if _, err := tx.Exec(ctx, `UPDATE task_action_proposals SET follow_up = 'done', updated_at = $2 WHERE id = $1`, p.ID, now); err != nil {
		return fmt.Errorf("saving that a change was followed up on: %w", err)
	}
	return Append(ctx, tx, now, p.entry(EventFollowUpDone, by, nil))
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
	if err := s.mayPlan(ctx, who); err != nil {
		return nil, err
	}
	orig, err := s.load(ctx, id)
	if err != nil {
		return nil, err
	}
	p, sa, needs, err := s.facts().mayUndo(ctx, who, orig)
	if err != nil {
		return nil, err
	}
	if len(needs) > 0 {
		return nil, ErrReauthRequired
	}
	now := s.now().UTC()
	receipt, may, err := s.plan(ctx, p, sa)
	if err != nil {
		return nil, err
	}
	p.ProposedAt, p.ExpiresAt = now, now.Add(s.cfg.ProposalTTL)
	if err := s.insert(ctx, p, receipt, 0, p.entry(EventUndoProposed, who.subject(), map[string]any{
		"undo_of": orig.ID, "source": p.Source, "pipeline_id": p.PipelineID, "action": p.Action, "params": p.Params, "target": p.Target, "summary": p.Plan.Summary, "path": p.Path, "path_evidence": p.PathEvidence, "target_mrn": p.TargetMRN,
		"approvals_required": p.approvalsFloor, "approval_rule": p.ApprovalRule, "may_approve": may})); err != nil {
		return nil, err
	}
	return s.settleFor(ctx, who, p)
}

// mayAskUndo checks that who, whom orig is known to, is someone its undo would be known to: being named for a change is no say in undoing it.
func (f *facts) mayAskUndo(ctx context.Context, orig *Proposal, who Person) error {
	undo := *orig
	undo.UndoOf = orig.ID
	err := f.known(ctx, f.s.db, &undo, who)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: undoing it is for whoever asked for it and those who may approve changes to %s without being named", ErrNotAllowed, orig.Source)
	}
	return err
}

// isInverse checks that tool is what the plugin declares undoes orig's, so what a plugin returned in an answer cannot be some other change under the name of an undo.
func (f *facts) isInverse(ctx context.Context, orig *Proposal, tool string) error {
	served, _, err := f.report(ctx, orig.Source)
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
	case p.UndoUnknown:
		return fmt.Errorf("%w: an undo of it may already have run, and nobody can say. Look at the target", ErrNotUndoable)
	case p.Status == StatusUndone || p.UndoneBy != "":
		return fmt.Errorf("%w: it has been undone already", ErrNotUndoable)
	case p.UndoWaiting != "":
		return fmt.Errorf("%w: an undo of it is already waiting", ErrNotUndoable)
	case p.Status != StatusSucceeded:
		return fmt.Errorf("%w: only a change that ran can be", ErrNotUndoable)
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
