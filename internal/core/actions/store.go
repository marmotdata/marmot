package actions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/marmotdata/marmot/internal/pluginserve"
)

func (s *Service) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Service) settings(ctx context.Context) (*Settings, error) {
	var set Settings
	err := s.db.QueryRow(ctx, `SELECT actions_paused, reason, updated_by, updated_at, CASE WHEN updated_by LIKE 'user:%' THEN COALESCE((SELECT NULLIF(u.name, '') FROM users u WHERE u.username = replace(substr(updated_by, 6), '%3A', ':')), replace(substr(updated_by, 6), '%3A', ':')) ELSE '' END FROM task_action_settings WHERE id`).
		Scan(&set.Paused, &set.Reason, &set.UpdatedBy, &set.UpdatedAt, &set.UpdatedByName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errSettingsMissing
	}
	if err != nil {
		return nil, fmt.Errorf("reading the action settings: %w", err)
	}
	set.UpdatedAt = set.UpdatedAt.UTC()
	return &set, nil
}

func (s *Service) setPaused(ctx context.Context, paused bool, reason, actor string, at time.Time) error {
	kind, stops := EventResumed, 0
	if paused {
		kind, stops = EventPaused, 1
	}
	return s.inTx(ctx, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE task_action_settings SET actions_paused = $1, reason = $2, updated_by = $3, updated_at = $4, stop_seq = stop_seq + $5 WHERE id`, paused, reason, cleanLine(actor, 255), at, stops)
		if err != nil {
			return fmt.Errorf("saving the action settings: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return errSettingsMissing
		}
		s.guardMu.RLock()
		agents, ok := s.guards[OriginTaskRun].(Stopper)
		s.guardMu.RUnlock()
		if paused && ok {
			if err := agents.StopAll(ctx, tx); err != nil {
				return err
			}
		}
		// Last, as it takes the log's lock: whoever saves an agent takes its runs first and the log after them too
		return Append(ctx, tx, at, Entry{Kind: kind, Actor: actor, Detail: map[string]any{"reason": reason}})
	})
}

// stopSeq is how many times everything was stopped.
func (s *Service) stopSeq(ctx context.Context) (seq int64, err error) {
	if err = s.db.QueryRow(ctx, `SELECT stop_seq FROM task_action_settings WHERE id`).Scan(&seq); err != nil {
		return 0, fmt.Errorf("reading the action settings: %w", err)
	}
	return seq, nil
}

const proposalColumns = `p.id, COALESCE(p.task_id::text, ''), p.task_name, COALESCE(p.run_id::text, ''), p.source, p.action, p.params,
	p.risk, p.reversibility, p.manifest_digest, p.run_as_type, p.run_as_id, p.run_as_name, p.actor, p.origin,
	p.reason, p.reason_by, p.plan, p.target, p.target_kind, p.trigger_target, p.evidence, p.status, p.approvals_required,
	p.proposed_at, p.expires_at, p.approval_expires_at, p.approval_digest, p.plan_receipt, p.execute_receipt,
	p.result, p.error_code, p.error, COALESCE(p.undo_of::text, ''), COALESCE(p.undone_by::text, ''),
	p.decided_by, p.decided_at, p.executed_at, p.finished_at, p.approvers, p.approval_reason, p.approval_rule, p.planned_approvers, p.version, p.approver_record, p.undo_asked_by,
	EXISTS (SELECT 1 FROM task_action_proposals u WHERE u.undo_of = p.id AND u.status = 'failed' AND u.error_code IN ('outcome_unknown', 'receipt_unverified', 'interrupted')),
	COALESCE(p.pipeline_id::text, ''), p.config_hash, p.tool_title, p.path, p.path_evidence, p.target_mrn, p.for_target, COALESCE(p.standing_rule_id::text, ''), p.follow_up, p.approval_reason_read,
	COALESCE((SELECT u.id::text FROM task_action_proposals u WHERE u.undo_of = p.id AND u.status IN ('pending', 'approving', 'executing') LIMIT 1), ''),
	p.undo_of IS NOT NULL AND EXISTS (SELECT 1 FROM task_action_proposals u WHERE u.undo_of = p.undo_of AND u.id <> p.id AND (u.status NOT IN ('failed', 'stale', 'rejected', 'expired', 'refused') OR u.error_code IN ('outcome_unknown', 'receipt_unverified', 'interrupted'))),
	COALESCE((SELECT COALESCE(NULLIF(u.name, ''), u.username) FROM users u WHERE u.id::text = p.undo_asked_by), ''),
	CASE WHEN p.decided_by LIKE 'user:%' THEN COALESCE((SELECT NULLIF(u.name, '') FROM users u WHERE u.username = replace(substr(p.decided_by, 6), '%3A', ':')), replace(substr(p.decided_by, 6), '%3A', ':')) ELSE '' END,
	p.status = 'rejected' AND (p.task_name = '' OR p.undo_of IS NOT NULL) AND p.decided_by <> '' AND p.decided_by = CASE WHEN p.undo_asked_by = '' THEN p.actor
		ELSE COALESCE((SELECT 'user:' || replace(u.username, ':', '%3A') FROM users u WHERE u.id::text = p.undo_asked_by), '') END`

func scanProposal(row pgx.Row) (*Proposal, error) {
	var (
		p                          Proposal
		params, plan, result       []byte
		trig, evidence             []byte
		planReceipt, execReceipt   []byte
		approvers, whenPlannedJSON []byte
		configHash                 []byte
		record, pathEvidence       []byte
	)
	err := row.Scan(&p.ID, &p.TaskID, &p.TaskName, &p.RunID, &p.Source, &p.Action, &params,
		&p.Risk, &p.Reversibility, &p.ManifestDigest, &p.RunAs.Type, &p.RunAs.ID, &p.RunAs.Name, &p.actor, &p.Origin,
		&p.Reason.Text, &p.Reason.WrittenBy, &plan, &p.Target, &p.TargetKind, &trig, &evidence, &p.Status, &p.approvalsFloor,
		&p.ProposedAt, &p.ExpiresAt, &p.ApprovalExpiresAt, &p.approvalDigest, &planReceipt, &execReceipt,
		&result, &p.ErrorCode, &p.Error, &p.UndoOf, &p.UndoneBy,
		&p.DecidedBy, &p.DecidedAt, &p.ExecutedAt, &p.FinishedAt, &approvers, &p.ApprovalReason, &p.ApprovalRule, &whenPlannedJSON, &p.Version, &record, &p.UndoAskedByID, &p.UndoUnknown,
		&p.PipelineID, &configHash, &p.ToolTitle, &p.Path, &pathEvidence, &p.TargetMRN, &p.ForTarget, &p.StandingRuleID, &p.FollowUp, &p.ApprovalReasonRead, &p.UndoWaiting, &p.undoTaken, &p.UndoAskedBy, &p.DecidedByName, &p.Cancelled)
	if err != nil {
		return nil, err
	}
	if len(configHash) > 0 {
		p.binding = &pluginserve.Binding{PipelineID: p.PipelineID, ConfigHash: configHash}
	}
	if p.Params, err = decodeParams(params); err != nil {
		return nil, err
	}
	for _, f := range []struct {
		data []byte
		into any
	}{{plan, &p.Plan}, {result, &p.Result}, {approvers, &p.Approvers}, {whenPlannedJSON, &p.planned}, {record, &p.ApproverRecord}, {pathEvidence, &p.PathEvidence}} {
		if len(f.data) == 0 {
			continue
		}
		if err := json.Unmarshal(f.data, f.into); err != nil {
			return nil, fmt.Errorf("decoding a saved change: %w", err)
		}
	}
	if p.Plan != nil {
		p.Summary, p.precondition = p.Plan.Summary, p.Plan.Precondition
	}
	p.TriggerTarget, p.Evidence, p.PlanReceipt, p.ExecuteReceipt = trig, evidence, planReceipt, execReceipt
	p.ApprovalsRequired = needed(p.ApprovalRule, p.approvalsFloor)
	p.OutcomeUnknown = mayHaveRun(p.ErrorCode)
	for _, t := range []*time.Time{&p.ProposedAt, &p.ExpiresAt, p.ApprovalExpiresAt, p.DecidedAt, p.ExecutedAt, p.FinishedAt} {
		if t != nil {
			*t = t.UTC()
		}
	}
	return &p, nil
}

func isInvalidUUID(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "22P02"
}

func (s *Service) load(ctx context.Context, id string) (*Proposal, error) {
	p, err := oneProposal(ctx, s.db, id, "")
	if err != nil {
		return nil, err
	}
	return p, loadApprovals(ctx, s.db, []*Proposal{p})
}

func oneProposal(ctx context.Context, q Queryer, id, suffix string) (*Proposal, error) {
	p, err := scanProposal(q.QueryRow(ctx, `SELECT `+proposalColumns+` FROM task_action_proposals p WHERE p.id = $1 `+suffix, id))
	if errors.Is(err, pgx.ErrNoRows) || isInvalidUUID(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading a change: %w", err)
	}
	return p, nil
}

// locked runs fn with the proposal locked for update and its approvals loaded.
func (s *Service) locked(ctx context.Context, id string, fn func(tx pgx.Tx, p *Proposal) error) error {
	return s.inTx(ctx, func(tx pgx.Tx) error {
		p, err := oneProposal(ctx, tx, id, "FOR UPDATE")
		if err != nil {
			return err
		}
		if err := loadApprovals(ctx, tx, []*Proposal{p}); err != nil {
			return err
		}
		return fn(tx, p)
	})
}

func loadApprovals(ctx context.Context, q Queryer, ps []*Proposal) error {
	if len(ps) == 0 {
		return nil
	}
	ids := make([]string, 0, len(ps))
	byID := map[string]*Proposal{}
	for _, p := range ps {
		ids, byID[p.ID] = append(ids, p.ID), p
		p.Approvals = []Approval{}
	}
	rows, err := q.Query(ctx, `
		SELECT a.proposal_id, a.user_id, a.username, COALESCE(NULLIF(u.name, ''), a.username), a.digest, a.authenticated_at, a.approved_at, a.reason
		FROM task_action_approvals a LEFT JOIN users u ON u.id = a.user_id WHERE a.proposal_id = ANY($1::uuid[]) ORDER BY a.approved_at, a.user_id`, ids)
	if err != nil {
		return fmt.Errorf("reading approvals: %w", err)
	}
	var (
		id string
		a  Approval
	)
	_, err = pgx.ForEachRow(rows, []any{&id, &a.UserID, &a.Username, &a.Name, &a.digest, &a.AuthenticatedAt, &a.ApprovedAt, &a.Reason}, func() error {
		got := a
		got.ApprovedAt, got.AuthenticatedAt = a.ApprovedAt.UTC(), a.AuthenticatedAt.UTC()
		byID[id].Approvals = append(byID[id].Approvals, got)
		a.digest = nil
		return nil
	})
	if err != nil {
		return fmt.Errorf("reading approvals: %w", err)
	}
	return nil
}

var errOriginCap = errors.New("this origin has asked for its changes")

// insert saves a planned proposal. most, when above zero, refuses it once its origin has that many, counted under a lock so calls at the same moment cannot pass it.
func (s *Service) insert(ctx context.Context, p *Proposal, receipt *pluginserve.ToolReceipt, most int, event Entry) error {
	params, err := json.Marshal(p.Params)
	if err != nil {
		return err
	}
	plan, err := json.Marshal(p.Plan)
	if err != nil {
		return err
	}
	approvers, err := refsJSON(p.Approvers)
	if err != nil {
		return err
	}
	planned, err := json.Marshal(p.planned)
	if err != nil {
		return err
	}
	pathEvidence, err := evidenceJSON(p)
	if err != nil {
		return err
	}
	evidence := cleanJSON(p.Evidence)
	if len(evidence) == 0 || evidence[0] != '[' {
		evidence = json.RawMessage(`[]`)
	}
	return s.inTx(ctx, func(tx pgx.Tx) error {
		if most > 0 {
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('tool_action_origin:' || $1, 0))`, p.Origin); err != nil {
				return fmt.Errorf("taking the origin's lock: %w", err)
			}
			var n int
			if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM task_action_proposals WHERE origin = $1 AND undo_of IS NULL`, p.Origin).Scan(&n); err != nil {
				return fmt.Errorf("counting the origin's changes: %w", err)
			}
			if n >= most {
				return errOriginCap
			}
		}
		if p.once {
			// Two calls at once each find nothing waiting before either is saved
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('tool_action_asker:' || $1 || ':' || $2, 0))`, p.RunAs.Type, p.RunAs.ID); err != nil {
				return fmt.Errorf("taking the asker's lock: %w", err)
			}
			first, err := waitingAlready(ctx, tx, p, p.ProposedAt)
			if err != nil {
				return err
			}
			if first != "" {
				return &alreadyWaits{first}
			}
		}
		_, err := tx.Exec(ctx, `
			INSERT INTO task_action_proposals (id, task_id, run_id, source, action, params, risk, reversibility,
				manifest_digest, run_as_type, run_as_id, run_as_name, actor, origin, reason, reason_by, plan, target, target_kind,
				trigger_target, evidence, status, approvals_required, approval_rule, approval_reason, approvers, planned_approvers,
				proposed_at, updated_at, expires_at, plan_receipt, undo_of, task_name, version, undo_asked_by, pipeline_id, config_hash, tool_title, path, path_evidence, target_mrn, for_target, approval_reason_read)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21,
				'pending', $22, $23, $24, $25, $26, $27, $27, $28, $29, $30, $31, $32, $33, $34, $35, $36, $37, $38, $39, $40, $41)`,
			p.ID, nullUUID(p.TaskID), nullUUID(p.RunID), p.Source, p.Action, params, p.Risk, p.Reversibility,
			p.ManifestDigest, p.RunAs.Type, p.RunAs.ID, cleanLine(p.RunAs.Name, 255), p.actor, p.Origin, p.Reason.Text, p.Reason.WrittenBy, plan, p.Target, p.TargetKind,
			cleanJSON(p.TriggerTarget), evidence, p.approvalsFloor, p.ApprovalRule, p.ApprovalReason, approvers, planned,
			p.ProposedAt, p.ExpiresAt, receiptJSON(receipt), nullUUID(p.UndoOf), p.TaskName, p.Version, p.UndoAskedByID, nullUUID(p.PipelineID), configHash(p), p.ToolTitle, p.Path, pathEvidence, p.TargetMRN, p.ForTarget, p.ApprovalReasonRead)
		if isUndoTaken(err) {
			return fmt.Errorf("%w: an undo of it is already waiting or done", ErrNotUndoable)
		}
		if err != nil {
			return fmt.Errorf("saving the change: %w", err)
		}
		event.Detail[planReceiptKey] = receiptHash(receiptJSON(receipt))
		return Append(ctx, tx, p.ProposedAt, event)
	})
}

// configHash is nil, and saved as NULL, for a pipeline a runner outside Marmot serves.
func configHash(p *Proposal) []byte {
	if p.binding == nil {
		return nil
	}
	return p.binding.ConfigHash
}

func isUndoTaken(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == "task_action_proposals_undo_key"
}

// refsJSON is refs as they are saved, without the names that are filled in on read.
func refsJSON(refs []ApproverRef) ([]byte, error) {
	out := make([]ApproverRef, 0, len(refs))
	for _, r := range refs {
		r.Name = ""
		out = append(out, r)
	}
	return json.Marshal(out)
}

func receiptJSON(r *pluginserve.ToolReceipt) json.RawMessage {
	if r == nil {
		return nil
	}
	data, err := json.Marshal(r)
	if err != nil {
		return nil
	}
	return cleanJSON(data)
}
