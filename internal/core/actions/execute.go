package actions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/pluginserve"
)

func jsonOf(v any) (json.RawMessage, error) { return json.Marshal(v) }

// ending is how an action ended.
type ending struct {
	status  string
	code    string
	message string
	result  *Result
	receipt *pluginserve.ToolReceipt
	// notTaken is set when the runner turned it down before the plugin was asked.
	notTaken bool
}

// execute sends a change to its runner and records how it ended. It is called only by whoever moved the row to executing, and nothing moves a row there twice, so a change is sent at most once. It outlives the request that asked for it.
func (s *Service) execute(parent context.Context, id string) {
	base := context.WithoutCancel(parent)
	ctx, cancel := context.WithTimeout(base, executeTimeout)
	defer cancel()
	p, err := s.load(ctx, id)
	if err != nil {
		log.Error().Err(err).Str("proposal_id", id).Msg("A change that was about to be sent could not be read, so it was not sent")
		return
	}
	if p.Status != StatusExecuting {
		return
	}
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	end := s.send(ctx, stop, p)
	stopped := isStopped(ctx)
	if stopped && end.code == CodeOutcomeUnknown {
		end.message = "Everything was stopped while it was running, so it may or may not have happened. Check the target. Marmot will not send it again."
	}
	// Recording has time of its own: an execute may have used all of its.
	fctx, fcancel := context.WithTimeout(base, finishTimeout)
	defer fcancel()
	if err := s.finish(fctx, p, end); err != nil {
		log.Error().Err(err).Str("proposal_id", p.ID).Str("status", end.status).Msg("Recording how a change ended failed")
		return
	}
	// While everything is paused the runner turns down what it would otherwise take
	if end.notTaken && !stopped && p.StandingRuleID != "" && s.allowed(fctx) == nil {
		// It would turn down the next one too, and nobody would ever be asked
		if err := s.withdraw(fctx, p.StandingRuleID, byMarmot, end.message); err != nil && !errors.Is(err, ErrNoRule) {
			log.Warn().Err(err).Str("rule_id", p.StandingRuleID).Msg("Withdrawing an approval the runner does not take failed")
		}
	}
	s.settled(fctx, p.ID, true)
	if p.UndoOf != "" {
		s.settled(fctx, p.UndoOf, false)
	}
	if end.status != StatusSucceeded && s.deps.Announcer != nil {
		if p, err := s.load(fctx, id); err == nil {
			if by := p.AskedBy(); by.Type == ApproverUser {
				s.markUnopenable(fctx, p, by.ID)
			}
			s.deps.Announcer.Ended(fctx, p)
		}
	}
}

const pipelineChangedMessage = "Nothing was run: this pipeline has changed since the change was approved. Plan it again."

// stopPoll is how often a server that waits for a runner looks whether everything was stopped.
const stopPoll = time.Second

// isStopped reports whether ctx was ended by a stop of everything.
func isStopped(ctx context.Context) bool { return errors.Is(context.Cause(ctx), ErrPaused) }

// watchStop calls stop once everything is stopped after now, even when it was let go on again since. It looks until ctx ends.
func (s *Service) watchStop(ctx context.Context, stop context.CancelCauseFunc) (was int64, err error) {
	if was, err = s.stopSeq(ctx); err != nil {
		return 0, err
	}
	go func() {
		tick := time.NewTicker(stopPoll)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			now := was
			err := fault.Try(nil, "Looking whether everything was stopped failed", func() (err error) { now, err = s.stopSeq(ctx); return err })
			if err == nil && now != was {
				stop(ErrPaused)
				return
			}
		}
	}()
	return was, nil
}

// send makes the last checks, signs the approval and asks the runner to run p. stop ends ctx.
func (s *Service) send(ctx context.Context, stop context.CancelCauseFunc, p *Proposal) ending {
	notSent := func(code string, err error) ending {
		if isStopped(ctx) {
			code, err = CodeRefused, ErrPaused
		}
		return ending{status: StatusRefused, code: code, message: "Nothing was run: " + cleanLine(err.Error(), 500) + "."}
	}
	was, err := s.watchStop(ctx, stop)
	if err != nil {
		return notSent(CodeUnavailable, err)
	}
	// The switches are read again at the last moment, so one thrown while people were approving stops it.
	if err := s.mayRun(ctx, p); err != nil {
		return notSent(CodeRefused, err)
	}
	switch err := s.unchanged(ctx, p); {
	case errors.Is(err, ErrPlanAgain):
		return ending{status: StatusStale, code: CodeStale, message: pipelineChangedMessage}
	case errors.Is(err, ErrPipelineDeleted):
		return notSent(CodePipelineDeleted, err)
	case errors.Is(err, ErrNotUndoable):
		return notSent(CodeRefused, err)
	case err != nil:
		return notSent(CodeUnavailable, err)
	}
	if err := s.askerMayStill(ctx, p); err != nil {
		return notSent(CodeRefused, err)
	}
	sa, err := s.lookup(ctx, p.Source, p.Action)
	if err != nil {
		return notSent(CodeUnavailable, err)
	}
	if err := changed(p, sa); err != nil {
		return ending{status: StatusStale, code: CodeStale, message: "Nothing was run: the tool changed after it was planned."}
	}
	call := p.call()
	// A change that needs no approval is sent with none, and the runner's policy decides whether that will do.
	if p.approvalsFloor > 0 {
		approval, err := s.approval(ctx, p, sa)
		if err != nil {
			return notSent(CodeRefused, err)
		}
		if err := s.deps.Hub.SignApproval(call, approval); err != nil {
			return notSent(CodeUnavailable, fmt.Errorf("the approval could not be signed: %w", err))
		}
		call.Approval = approval
	}
	// The checks and the signing took a moment, in which everything may have been stopped
	if now, err := s.stopSeq(ctx); err != nil {
		return notSent(CodeUnavailable, err)
	} else if now != was {
		return notSent(CodeRefused, ErrPaused)
	}
	result, receipt, err := s.deps.Hub.ExecuteTool(ctx, call)
	if pluginserve.IsNotSent(err) {
		log.Error().Err(err).Str("proposal_id", p.ID).Msg("Sending a change to its runner failed")
	}
	if p.UndoOf != "" && receipt == nil && pluginserve.IsPipelineChanged(err) {
		// The runner saw the change first. Planning an undo again is no way out when it was the settings.
		if now := s.unchanged(ctx, p); errors.Is(now, ErrNotUndoable) {
			return notSent(CodeRefused, now)
		}
	}
	return ended(p.Origin, resultOf(result, sa.spec.Inverse), receipt, err)
}

// approval builds the approval to sign from what was saved, checking that every person approved exactly what is about to be sent and that there are enough of them.
func (s *Service) approval(ctx context.Context, p *Proposal, sa *servedTool) (*pluginserve.Approval, error) {
	if p.ApprovalExpiresAt == nil || !p.ApprovalExpiresAt.After(s.now()) {
		return nil, errors.New("the approvals ran out before it was sent")
	}
	digest, err := digestOf(p, *p.ApprovalExpiresAt)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(digest, p.approvalDigest) {
		return nil, errors.New("it is not what was approved")
	}
	out := &pluginserve.Approval{ExpiresAt: *p.ApprovalExpiresAt}
	for _, a := range p.Approvals {
		if !bytes.Equal(a.digest, digest) {
			return nil, errors.New("one of its approvals is for something else")
		}
		out.Approvers = append(out.Approvers, pluginserve.Approver{UserID: a.UserID, Name: a.Username, ApprovedAt: a.ApprovedAt.Truncate(time.Second)})
	}
	if len(out.Approvers) < max(1, p.ApprovalsRequired) {
		return nil, errors.New("too few people have approved it")
	}
	if p.ApprovalRule == RuleStanding {
		if out.Standing, err = s.signedInAdvance(ctx, p, sa); err != nil {
			return nil, err
		}
		out.Rule = pluginserve.ApprovalRuleStanding
	}
	if p.ApprovalRule == RuleSoleAdmin {
		if err := soleAdminAccepted(p.approvalsFloor, sa); err != nil {
			return nil, err
		}
		// Only where the runner asks for two is one person an exception it has to accept.
		if sa.policy.Approvals >= soleAdminReplaces {
			out.Rule = pluginserve.ApprovalRuleSoleAdmin
		}
	}
	return out, nil
}

// ended says what an answer from the hub means. Only a receipt proves the plugin answered, and only a refusal before the plugin was asked proves nothing ran. Everything else may have run.
func ended(origin string, result *Result, receipt *pluginserve.ToolReceipt, err error) ending {
	e := ending{result: result, receipt: receipt}
	msg := cleanLine(status.Convert(err).Message(), 500)
	set := func(st, code, message string) ending {
		e.status, e.code, e.message = st, code, message
		return e
	}
	code := status.Code(err)
	switch {
	case err == nil && receipt.Verified():
		return set(StatusSucceeded, "", "")
	case err == nil || errors.Is(err, pluginserve.ErrReceiptNotVerified) || (receipt != nil && !receipt.Verified()):
		return set(StatusFailed, CodeReceiptUnverified, "It may have run, but the runner's receipt did not verify. Check the target.")
	case receipt == nil && pluginserve.IsPipelineChanged(err):
		return set(StatusStale, CodeStale, pipelineChangedMessage)
	case receipt == nil && pluginserve.IsApprovedTooEarly(err):
		e.notTaken = true
		return set(StatusStale, CodeStale, "Nothing was run: it was approved before the runner's audit log was lost, damaged or left on another server, so the runner takes none of the approvals from before. Plan it again and approve it again.")
	case isOldPlugin(origin, err):
		return set(StatusRefused, CodePluginOutdated, oldPluginMessage)
	case receipt != nil && code == codes.FailedPrecondition:
		return set(StatusStale, CodeStale, "The target changed after it was planned: "+msg)
	case receipt != nil && code == codes.PermissionDenied:
		return set(StatusRefused, CodeRefused, "It was refused: "+msg)
	case receipt != nil && (code == codes.DeadlineExceeded || code == codes.Canceled):
		return set(StatusFailed, CodeOutcomeUnknown, "The plugin ran out of time, so it may or may not have run. Check the target.")
	case receipt != nil && (code == codes.Unavailable || code == codes.Unknown || code == codes.Internal):
		// A plugin that dies half way answers like this, and so does one that names no better reason.
		return set(StatusFailed, CodeOutcomeUnknown, "The plugin failed, so it may have run, in part or in full. Check the target. It said: "+msg)
	case receipt != nil && receipt.Error == "":
		return set(StatusFailed, CodeOutcomeUnknown, "The plugin answered, but its answer could not be read. Check the target.")
	case receipt != nil:
		return set(StatusFailed, CodeFailed, msg)
	case receipt == nil && pluginserve.IsNotSent(err):
		return set(StatusFailed, CodeUnavailable, "Nothing was run: Marmot could not send it to the runner. Its log says why.")
	case notConnected(err):
		return set(StatusFailed, CodeUnavailable, "The runner for this pipeline is not connected, so nothing was run.")
	case code == codes.PermissionDenied && receipt == nil:
		e.notTaken = true
		return set(StatusRefused, CodeRefused, "Nothing was run. It was "+msg)
	case code == codes.PermissionDenied, code == codes.InvalidArgument, code == codes.NotFound:
		return set(StatusRefused, CodeRefused, "Nothing was run. It was "+msg)
	}
	return set(StatusFailed, CodeOutcomeUnknown, "No answer came back, so it may or may not have run. Check the target. Marmot will not send it again.")
}

var endEvents = map[string]string{StatusSucceeded: EventSucceeded, StatusFailed: EventFailed, StatusStale: EventStale, StatusRefused: EventRefused}

func (s *Service) finish(ctx context.Context, p *Proposal, e ending) error {
	now := s.now().UTC()
	var result json.RawMessage
	if e.result != nil {
		var err error
		if result, err = jsonOf(e.result); err != nil {
			return err
		}
	}
	return s.inTx(ctx, func(tx pgx.Tx) error {
		// Both rows are locked in the order CloseOpen takes them, so neither waits on the other for ever.
		if p.UndoOf != "" {
			if _, err := tx.Exec(ctx, `SELECT 1 FROM task_action_proposals WHERE id IN ($1, $2) ORDER BY id FOR NO KEY UPDATE`, p.ID, p.UndoOf); err != nil {
				return fmt.Errorf("locking a change and its undo: %w", err)
			}
		}
		// An executing row closed as unknown while the answer was slow takes the answer, since it says more. Nothing else is overwritten.
		tag, err := tx.Exec(ctx, `
			UPDATE task_action_proposals SET status = $2, error_code = $3, error = $4, result = $5, execute_receipt = $6, finished_at = $7, updated_at = $7
			WHERE id = $1 AND (status = 'executing' OR (status = 'failed' AND error_code = $8 AND execute_receipt IS NULL))`,
			p.ID, e.status, e.code, e.message, result, receiptJSON(e.receipt), now, CodeOutcomeUnknown)
		if err != nil {
			return fmt.Errorf("saving how a change ended: %w", err)
		}
		if tag.RowsAffected() == 0 {
			return nil
		}
		undone := e.status == StatusSucceeded && p.UndoOf != ""
		var orig *Proposal
		if undone {
			if orig, err = oneProposal(ctx, tx, p.UndoOf, ""); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
				UPDATE task_action_proposals SET status = 'undone', undone_by = $2, updated_at = $3 WHERE id = $1 AND status = 'succeeded'`, p.UndoOf, p.ID, now); err != nil {
				return fmt.Errorf("marking a change undone: %w", err)
			}
		}
		detail := map[string]any{"error_code": e.code, "error": e.message, receiptKey: receiptHash(receiptJSON(e.receipt))}
		if e.result != nil {
			detail["summary"], detail["target"] = e.result.Summary, e.result.Target
		}
		if err := Append(ctx, tx, now, p.entry(endEvents[e.status], byMarmot, detail)); err != nil {
			return err
		}
		if e.status == StatusSucceeded || mayHaveRun(e.code) {
			if err := openFollowUp(ctx, tx, p, now); err != nil {
				return err
			}
		} else if err := closeFollowUp(ctx, tx, p, now); err != nil {
			return err
		}
		if undone {
			if err := Append(ctx, tx, now, Entry{ProposalID: p.UndoOf, TaskID: p.TaskID, Kind: EventUndone, Actor: byMarmot, Detail: map[string]any{"undone_by": p.ID}}); err != nil {
				return err
			}
			if orig.FollowUp == FollowUpOpen {
				return followedUp(ctx, tx, orig, byMarmot, now)
			}
		}
		return nil
	})
}

// mayHaveRun reports whether code is of a change that nobody can say ran or not.
func mayHaveRun(code string) bool {
	return code == CodeOutcomeUnknown || code == CodeReceiptUnverified || code == codeInterrupted
}

// openFollowUp leaves something to do after a break-glass change that ran, or may have. Undoing one before anyone followed up leaves nothing: the target is as it is defined again, or what was left is open still.
func openFollowUp(ctx context.Context, tx pgx.Tx, p *Proposal, now time.Time) error {
	if p.Path != PathBreakGlass {
		return nil
	}
	tag, err := tx.Exec(ctx, `
		UPDATE task_action_proposals p SET follow_up = 'open' WHERE p.id = $1 AND p.follow_up = ''
			AND NOT EXISTS (SELECT 1 FROM task_action_proposals o WHERE o.id = p.undo_of AND o.follow_up = 'open')`, p.ID)
	if err != nil {
		return fmt.Errorf("opening a change's follow-up: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return nil
	}
	return Append(ctx, tx, now, p.entry(EventFollowUpOpened, byMarmot, nil))
}

// closeFollowUp takes back what Sweep left to do after a change that turns out not to have run.
func closeFollowUp(ctx context.Context, tx pgx.Tx, p *Proposal, now time.Time) error {
	var open bool
	if err := tx.QueryRow(ctx, `SELECT follow_up = 'open' FROM task_action_proposals WHERE id = $1`, p.ID).Scan(&open); err != nil {
		return fmt.Errorf("reading a change's follow-up: %w", err)
	}
	if !open {
		return nil
	}
	return followedUp(ctx, tx, p, byMarmot, now)
}

// Run sweeps every minute until ctx ends. Every replica may run it.
func (s *Service) Run(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if err := fault.Try(nil, "Expiring changes failed", func() error { return s.Sweep(ctx) }); err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Msg("Expiring changes failed")
		}
		if err := fault.Try(nil, "Saying in notifications what became of changes failed", func() error { return s.settleNotices(ctx, "", false) }); err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Msg("Saying in notifications what became of changes failed")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// Sweep expires changes nobody decided, closes those whose pipeline was deleted, reopens approval windows that ran out and closes a change whose server went away while sending it, as outcome unknown.
func (s *Service) Sweep(ctx context.Context) error {
	now := s.now().UTC()
	return s.inTx(ctx, func(tx pgx.Tx) error {
		var events []Entry
		// SKIP LOCKED leaves a row someone is deciding for the next sweep.
		for _, step := range []struct {
			sql    string
			args   []any
			kind   string
			detail map[string]any
		}{
			{`UPDATE task_action_proposals SET status = 'expired', finished_at = $1, updated_at = $1
				WHERE id IN (SELECT id FROM task_action_proposals WHERE status IN ('pending', 'approving') AND expires_at <= $1 FOR UPDATE SKIP LOCKED)
				RETURNING id::text, COALESCE(task_id::text, '')`, []any{now}, EventExpired, nil},
			{`UPDATE task_action_proposals SET status = 'refused', error_code = $2, error = $3, finished_at = $1, updated_at = $1
				WHERE id IN (SELECT p.id FROM task_action_proposals p WHERE p.status IN ('pending', 'approving')
					AND NOT EXISTS (SELECT 1 FROM ingestion_schedules sc WHERE sc.id = p.pipeline_id) FOR UPDATE OF p SKIP LOCKED)
				RETURNING id::text, COALESCE(task_id::text, '')`, []any{now, CodePipelineDeleted, "Nothing was run: " + ErrPipelineDeleted.Error() + "."},
				EventRefused, map[string]any{"error_code": CodePipelineDeleted, "reason": ErrPipelineDeleted.Error()}},
			{`WITH closed AS (
					UPDATE task_action_proposals SET status = 'pending', approval_expires_at = NULL, approval_digest = NULL, updated_at = $1
					WHERE id IN (SELECT id FROM task_action_proposals WHERE status = 'approving' AND approval_expires_at <= $1 FOR UPDATE SKIP LOCKED)
					RETURNING id, task_id),
				gone AS (DELETE FROM task_action_approvals WHERE proposal_id IN (SELECT id FROM closed))
				SELECT id::text, COALESCE(task_id::text, '') FROM closed`, []any{now}, EventApprovalWindowClosed, nil},
			{`UPDATE task_action_proposals SET status = 'failed', error_code = $3, error = $4, finished_at = $1, updated_at = $1
				WHERE id IN (SELECT id FROM task_action_proposals WHERE status = 'executing' AND executed_at <= $2 FOR UPDATE SKIP LOCKED)
				RETURNING id::text, COALESCE(task_id::text, '')`,
				[]any{now, now.Add(-executingStale), CodeOutcomeUnknown, "Marmot stopped while this was being sent, so it may or may not have run. Check the target. Marmot will not send it again."},
				EventFailed, map[string]any{"error_code": CodeOutcomeUnknown, receiptKey: ""}},
		} {
			rows, err := tx.Query(ctx, step.sql, step.args...)
			if err != nil {
				return fmt.Errorf("sweeping changes: %w", err)
			}
			got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Entry, error) {
				e := Entry{Kind: step.kind, Actor: byMarmot, Detail: step.detail}
				return e, r.Scan(&e.ProposalID, &e.TaskID)
			})
			if err != nil {
				return fmt.Errorf("sweeping changes: %w", err)
			}
			events = append(events, got...)
		}
		for _, e := range events {
			if err := Append(ctx, tx, now, e); err != nil {
				return err
			}
			if e.Kind != EventFailed {
				continue
			}
			p, err := oneProposal(ctx, tx, e.ProposalID, "")
			if err != nil {
				return err
			}
			if err := openFollowUp(ctx, tx, p, now); err != nil {
				return err
			}
		}
		return nil
	})
}
