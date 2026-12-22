package tasks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// --- bindings ---

// replaceBindings swaps a task's bindings for bs inside tx.
func replaceBindings(ctx context.Context, tx pgx.Tx, taskID string, bs []ActionBinding) error {
	if _, err := tx.Exec(ctx, `DELETE FROM task_action_bindings WHERE task_id = $1`, taskID); err != nil {
		return fmt.Errorf("clearing action bindings: %w", err)
	}
	for _, b := range bs {
		params, err := json.Marshal(b.Params)
		if err != nil {
			return err
		}
		if b.Params == nil {
			params = []byte("{}")
		}
		approvers, err := savedApprovers(b.Approvers)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO task_action_bindings (task_id, source, action, params, approvals, approvers, any_target, risk, reversibility, title, manifest_digest)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
			taskID, b.Source, b.Action, params, b.Approvals, approvers, b.AnyTarget, b.Risk, b.Reversibility, b.Title, b.ManifestDigest)
		if err != nil {
			return fmt.Errorf("saving action binding %s on %s: %w", b.Action, b.Source, err)
		}
	}
	return nil
}

// bindings returns the bindings of each task, in source and action order.
func (s *store) bindings(ctx context.Context, taskIDs []string) (map[string][]ActionBinding, error) {
	out := map[string][]ActionBinding{}
	if len(taskIDs) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT b.task_id, b.source, b.action, b.params, b.approvals, b.approvers, b.any_target, b.risk, b.reversibility, b.title, b.manifest_digest,
			COALESCE((SELECT sc.plugin_id FROM ingestion_schedules sc WHERE sc.name = b.source), '')
		FROM task_action_bindings b WHERE b.task_id = ANY($1::uuid[])
		ORDER BY b.task_id, b.source, b.action`, taskIDs)
	if err != nil {
		return nil, fmt.Errorf("reading action bindings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			taskID    string
			b         ActionBinding
			params    []byte
			approvers []byte
		)
		if err := rows.Scan(&taskID, &b.Source, &b.Action, &params, &b.Approvals, &approvers, &b.AnyTarget, &b.Risk, &b.Reversibility, &b.Title, &b.ManifestDigest, &b.Provider); err != nil {
			return nil, fmt.Errorf("reading action binding: %w", err)
		}
		if err := json.Unmarshal(params, &b.Params); err != nil {
			return nil, fmt.Errorf("decoding action binding parameters: %w", err)
		}
		if b.Approvers, err = decodeApprovers(approvers); err != nil {
			return nil, err
		}
		out[taskID] = append(out[taskID], b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var lists [][]ApproverRef
	for _, bs := range out {
		for _, b := range bs {
			lists = append(lists, b.Approvers)
		}
	}
	return out, s.fillApproverNames(ctx, lists...)
}

// --- kill switches ---

func (s *store) actionSettings(ctx context.Context) (*ActionSettings, error) {
	var set ActionSettings
	err := s.db.QueryRow(ctx, `
		SELECT actions_paused, reason, updated_by, updated_at FROM task_action_settings WHERE id`).
		Scan(&set.Paused, &set.Reason, &set.UpdatedBy, &set.UpdatedAt)
	if err != nil {
		// The row is inserted by the migration and can never be deleted by the application; a missing row is a fault, not "not paused".
		return nil, fmt.Errorf("reading the action settings: %w", err)
	}
	set.UpdatedAt = set.UpdatedAt.UTC()
	return &set, nil
}

func (s *store) setActionSettings(ctx context.Context, paused bool, reason, actor string, at time.Time) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	tag, err := tx.Exec(ctx, `
		UPDATE task_action_settings SET actions_paused = $1, reason = $2, updated_by = $3, updated_at = $4 WHERE id`,
		paused, reason, actor, at)
	if err != nil {
		return fmt.Errorf("saving the action settings: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return errors.New("the action settings row is missing")
	}
	kind := EventInstanceResumed
	if paused {
		kind = EventInstancePaused
	}
	if err := appendEvent(ctx, tx, at, logEntry{Kind: kind, Actor: actor, Detail: map[string]any{"reason": reason}}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *store) setTaskActionsPaused(ctx context.Context, taskID string, paused bool, reason, actor, kind string, at time.Time) error {
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	var pausedAt *time.Time
	if paused {
		pausedAt = &at
	}
	tag, err := tx.Exec(ctx, `
		UPDATE tasks SET actions_paused = $2, actions_paused_reason = $3, actions_paused_by = $4, actions_paused_at = $5
		WHERE id = $1`, taskID, paused, reason, actor, pausedAt)
	if invalidUUID(err) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("pausing the task's actions: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	if err := appendEvent(ctx, tx, at, logEntry{TaskID: taskID, Kind: kind, Actor: actor, Detail: map[string]any{"reason": reason}}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// --- proposals ---

const proposalColumns = `p.id, p.task_id, t.name, COALESCE(p.run_id::text, ''), p.source, p.action, p.params,
	p.risk, p.reversibility, p.manifest_digest, p.run_as_type, p.run_as_id, p.run_as_name, p.actor, p.origin,
	p.reason, p.plan, p.target, p.target_kind, p.trigger_target, p.evidence, p.status, p.approvals_required,
	p.proposed_at, p.expires_at, p.approval_expires_at, p.approval_digest, p.plan_receipt, p.execute_receipt,
	p.result, p.error_code, p.error, COALESCE(p.undo_of::text, ''), COALESCE(p.undone_by::text, ''),
	p.decided_by, p.decided_at, p.executed_at, p.finished_at, p.approvers, p.approval_reason,
	COALESCE((SELECT b.title FROM task_action_bindings b WHERE b.task_id = p.task_id AND b.source = p.source AND b.action = p.action), ''),
	COALESCE((SELECT sc.plugin_id FROM ingestion_schedules sc WHERE sc.name = p.source), '')`

func scanProposal(row pgx.Row) (*Proposal, error) {
	var (
		p                                    Proposal
		params, plan, trig, evidence, result []byte
		planReceipt, execReceipt             []byte
		approvers                            []byte
	)
	err := row.Scan(&p.ID, &p.TaskID, &p.TaskName, &p.RunID, &p.Source, &p.Action, &params,
		&p.Risk, &p.Reversibility, &p.ManifestDigest, &p.RunAs.Type, &p.RunAs.ID, &p.RunAs.Name, &p.actor, &p.origin,
		&p.Reason, &plan, &p.Target, &p.TargetKind, &trig, &evidence, &p.Status, &p.ApprovalsRequired,
		&p.ProposedAt, &p.ExpiresAt, &p.ApprovalExpiresAt, &p.approvalDigest, &planReceipt, &execReceipt,
		&result, &p.ErrorCode, &p.Error, &p.UndoOf, &p.UndoneBy,
		&p.DecidedBy, &p.DecidedAt, &p.ExecutedAt, &p.FinishedAt, &approvers, &p.ApprovalReason, &p.ToolTitle, &p.Provider)
	if err != nil {
		return nil, err
	}
	if p.Approvers, err = decodeApprovers(approvers); err != nil {
		return nil, err
	}
	p.ProviderName = providerName(p.Provider)
	utc(&p.ProposedAt, &p.ExpiresAt, p.ApprovalExpiresAt, p.DecidedAt, p.ExecutedAt, p.FinishedAt)
	if p.Params, err = decodeParamsJSON(params); err != nil {
		return nil, err
	}
	if len(plan) > 0 {
		p.Plan = &ProposalPlan{}
		if err := json.Unmarshal(plan, p.Plan); err != nil {
			return nil, fmt.Errorf("decoding plan: %w", err)
		}
		p.Summary = p.Plan.Summary
		p.precondition = p.Plan.Precondition
	}
	if len(trig) > 0 {
		p.TriggerTarget = &agent.AlertTarget{}
		if err := json.Unmarshal(trig, p.TriggerTarget); err != nil {
			return nil, fmt.Errorf("decoding trigger target: %w", err)
		}
	}
	if err := json.Unmarshal(evidence, &p.Evidence); err != nil {
		return nil, fmt.Errorf("decoding evidence: %w", err)
	}
	if len(result) > 0 {
		p.Result = &ProposalResult{}
		if err := json.Unmarshal(result, p.Result); err != nil {
			return nil, fmt.Errorf("decoding result: %w", err)
		}
	}
	p.PlanReceipt, p.ExecuteReceipt = rawOrNil(planReceipt), rawOrNil(execReceipt)
	p.Approvals = []ProposalApproval{}
	return &p, nil
}

func rawOrNil(b []byte) json.RawMessage {
	if len(b) == 0 {
		return nil
	}
	return b
}

// decodeParamsJSON reads stored parameters with whole numbers as int64, so the approval digest is computed from exactly the values that were planned.
func decodeParamsJSON(data []byte) (map[string]any, error) {
	out := map[string]any{}
	if len(data) == 0 {
		return out, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("decoding parameters: %w", err)
	}
	for k, v := range out {
		if n, ok := v.(json.Number); ok {
			i, err := n.Int64()
			if err != nil {
				return nil, fmt.Errorf("parameter %s is not a whole number", k)
			}
			out[k] = i
		}
	}
	return out, nil
}

// newProposal is a proposal to insert.
type newProposal struct {
	ID, TaskID, RunID, Source, Action string
	Params                            map[string]any
	Risk                              int
	Reversibility                     string
	ManifestDigest                    string
	RunAs                             RunAs
	Actor, Origin, Reason             string
	Plan                              *ProposalPlan
	TriggerTarget                     *agent.AlertTarget
	Evidence                          []agent.Evidence
	ApprovalsRequired                 int
	// Approvers are who it waits on, and ApprovalReason why a write that could have run without approval waits on them.
	Approvers      []ApproverRef
	ApprovalReason string
	ExpiresAt      time.Time
	PlanReceipt    any
	UndoOf         string
	// MaxPerRun, when above zero, refuses the insert once the run has that many proposals, counted under a lock so concurrent calls cannot pass it.
	MaxPerRun int
}

var errRunProposalCap = errors.New("the run has made its proposals")

func (s *store) insertProposal(ctx context.Context, np newProposal, at time.Time, event logEntry) error {
	params, err := json.Marshal(np.Params)
	if err != nil {
		return err
	}
	plan, err := json.Marshal(np.Plan)
	if err != nil {
		return err
	}
	var trig []byte
	if np.TriggerTarget != nil {
		if trig, err = json.Marshal(np.TriggerTarget); err != nil {
			return err
		}
	}
	evidence := np.Evidence
	if evidence == nil {
		evidence = []agent.Evidence{}
	}
	ev, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	receipt, err := json.Marshal(np.PlanReceipt)
	if err != nil {
		return err
	}
	approvers, err := savedApprovers(np.Approvers)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // rollback after commit is a no-op
	if np.MaxPerRun > 0 && np.RunID != "" {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('task_run_proposals:' || $1))`, np.RunID); err != nil {
			return fmt.Errorf("taking the run's proposal lock: %w", err)
		}
		var n int
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM task_action_proposals WHERE run_id = $1`, np.RunID).Scan(&n); err != nil {
			return fmt.Errorf("counting the run's proposals: %w", err)
		}
		if n >= np.MaxPerRun {
			return errRunProposalCap
		}
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO task_action_proposals (id, task_id, run_id, source, action, params, risk, reversibility,
			manifest_digest, run_as_type, run_as_id, run_as_name, actor, origin, reason, plan, target, target_kind,
			trigger_target, evidence, status, approvals_required, proposed_at, expires_at, plan_receipt, undo_of, updated_at,
			approvers, approval_reason)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20,
			'pending', $21, $22, $23, $24, $25, $22, $26, $27)`,
		np.ID, np.TaskID, nullUUID(np.RunID), np.Source, np.Action, params, np.Risk, np.Reversibility,
		np.ManifestDigest, np.RunAs.Type, np.RunAs.ID, np.RunAs.Name, np.Actor, np.Origin, np.Reason, plan,
		truncate(np.Plan.Target, 512), truncate(np.Plan.TargetKind, 100), trig, ev, np.ApprovalsRequired, at,
		np.ExpiresAt, receipt, nullUUID(np.UndoOf), approvers, truncate(np.ApprovalReason, 300))
	if err != nil {
		return fmt.Errorf("saving the proposal: %w", err)
	}
	if err := appendEvent(ctx, tx, at, event); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *store) getProposal(ctx context.Context, id string) (*Proposal, error) {
	p, err := scanProposal(s.db.QueryRow(ctx, `
		SELECT `+proposalColumns+` FROM task_action_proposals p JOIN tasks t ON t.id = p.task_id
		WHERE p.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) || invalidUUID(err) {
		return nil, ErrProposalNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading proposal: %w", err)
	}
	if err := s.loadApprovals(ctx, []*Proposal{p}); err != nil {
		return nil, err
	}
	return p, nil
}

// lockProposal reads a proposal for update inside tx.
func lockProposal(ctx context.Context, tx pgx.Tx, id string) (*Proposal, error) {
	p, err := scanProposal(tx.QueryRow(ctx, `
		SELECT `+proposalColumns+` FROM task_action_proposals p JOIN tasks t ON t.id = p.task_id
		WHERE p.id = $1 FOR UPDATE OF p`, id))
	if errors.Is(err, pgx.ErrNoRows) || invalidUUID(err) {
		return nil, ErrProposalNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading proposal: %w", err)
	}
	return p, nil
}

func (s *store) loadApprovals(ctx context.Context, ps []*Proposal) error {
	if len(ps) == 0 {
		return nil
	}
	ids := make([]string, 0, len(ps))
	byID := map[string]*Proposal{}
	for _, p := range ps {
		ids = append(ids, p.ID)
		byID[p.ID] = p
	}
	rows, err := s.db.Query(ctx, `
		SELECT proposal_id, user_id, username, authenticated_at, approved_at
		FROM task_action_approvals WHERE proposal_id = ANY($1::uuid[]) ORDER BY approved_at, user_id`, ids)
	if err != nil {
		return fmt.Errorf("reading approvals: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			pid string
			a   ProposalApproval
		)
		if err := rows.Scan(&pid, &a.UserID, &a.Username, &a.AuthenticatedAt, &a.ApprovedAt); err != nil {
			return fmt.Errorf("reading approval: %w", err)
		}
		a.ApprovedAt, a.AuthenticatedAt = a.ApprovedAt.UTC(), a.AuthenticatedAt.UTC()
		byID[pid].Approvals = append(byID[pid].Approvals, a)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	lists := make([][]ApproverRef, 0, len(ps))
	for _, p := range ps {
		lists = append(lists, p.Approvers)
	}
	return s.fillApproverNames(ctx, lists...)
}

// proposalWhere builds the WHERE clause of a proposal list.
func proposalWhere(f ProposalFilter) (string, []any) {
	var (
		conds []string
		args  []any
	)
	add := func(cond string, a ...any) {
		conds = append(conds, cond)
		args = append(args, a...)
	}
	if f.TaskID != "" {
		add(fmt.Sprintf(`p.task_id::text = $%d`, len(args)+1), f.TaskID)
	}
	if len(f.Status) > 0 {
		add(fmt.Sprintf(`p.status = ANY($%d)`, len(args)+1), f.Status)
	}
	if search := strings.TrimSpace(f.Search); search != "" {
		add(fmt.Sprintf(`(p.plan->>'summary' ILIKE $%[1]d OR p.target ILIKE $%[1]d)`, len(args)+1), "%"+likeEscaper.Replace(search)+"%")
	}
	if f.WaitingFor != nil {
		n := len(args)
		// Open, not expired, not already approved by them, for risk 3 not their own task's, and named to approve it: the same rules approval itself applies.
		add(fmt.Sprintf(`p.status IN ('pending', 'approving') AND p.expires_at > NOW()
			AND NOT EXISTS (SELECT 1 FROM task_action_approvals a WHERE a.proposal_id = p.id AND a.user_id::text = $%d)
			AND NOT (p.risk >= 3 AND p.run_as_type = 'user' AND p.run_as_id = $%d)
			AND %s`, n+1, n+1, namedApproverSQL(n+1)), f.WaitingFor.UserID)
	}
	if len(conds) == 0 {
		return "", nil
	}
	return "WHERE " + strings.Join(conds, " AND "), args
}

// proposalCounts counts the proposals matching f, whatever its status filter, by status.
func (s *store) proposalCounts(ctx context.Context, f ProposalFilter) (map[string]int, error) {
	f.Status = nil
	where, args := proposalWhere(f)
	rows, err := s.db.Query(ctx, `SELECT p.status, COUNT(*) FROM task_action_proposals p `+where+` GROUP BY p.status`, args...)
	if err != nil {
		return nil, fmt.Errorf("counting proposals by status: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var (
			status string
			n      int
		)
		if err := rows.Scan(&status, &n); err != nil {
			return nil, fmt.Errorf("reading proposal count: %w", err)
		}
		out[status] = n
	}
	return out, rows.Err()
}

func (s *store) listProposals(ctx context.Context, f ProposalFilter) ([]*Proposal, int, error) {
	where, args := proposalWhere(f)
	var total int
	if err := s.db.QueryRow(ctx, `SELECT COUNT(*) FROM task_action_proposals p `+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("counting proposals: %w", err)
	}
	n := len(args)
	rows, err := s.db.Query(ctx, `
		SELECT `+proposalColumns+` FROM task_action_proposals p JOIN tasks t ON t.id = p.task_id
		`+where+`
		ORDER BY p.proposed_at DESC, p.id`+fmt.Sprintf(`
		LIMIT $%d OFFSET $%d`, n+1, n+2), append(args, f.Limit, f.Offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("listing proposals: %w", err)
	}
	defer rows.Close()
	out := []*Proposal{}
	for rows.Next() {
		p, err := scanProposal(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("reading proposal: %w", err)
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	rows.Close()
	return out, total, s.loadApprovals(ctx, out)
}

// stepsBySeq returns a run's steps with the given sequence numbers. stepSources lists the sources steps name in their input, as observe steps do.
func stepSources(steps []Step) []string {
	var out []string
	for _, st := range steps {
		var in struct {
			Source string `json:"source"`
		}
		if len(st.Input) == 0 || json.Unmarshal(st.Input, &in) != nil || in.Source == "" || slices.Contains(out, in.Source) {
			continue
		}
		out = append(out, in.Source)
	}
	return out
}

// sourceLabels reads how the task's bound sources and actions read to people: the plugin behind each source and each binding's title.
func (s *store) sourceLabels(ctx context.Context, taskID string, sources []string) (map[string]SourceLabel, error) {
	if len(sources) == 0 {
		return nil, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT b.source, b.action, b.title, COALESCE(sc.plugin_id, '')
		FROM task_action_bindings b LEFT JOIN ingestion_schedules sc ON sc.name = b.source
		WHERE b.task_id = $1 AND b.source = ANY($2)`, taskID, sources)
	if err != nil {
		return nil, fmt.Errorf("reading source labels: %w", err)
	}
	defer rows.Close()
	out := map[string]SourceLabel{}
	for rows.Next() {
		var source, action, title, provider string
		if err := rows.Scan(&source, &action, &title, &provider); err != nil {
			return nil, fmt.Errorf("reading source label: %w", err)
		}
		l, ok := out[source]
		if !ok {
			l = SourceLabel{Provider: provider, ProviderName: providerName(provider), Actions: map[string]string{}}
		}
		if title != "" {
			l.Actions[action] = title
		}
		out[source] = l
	}
	return out, rows.Err()
}

func (s *store) stepsBySeq(ctx context.Context, runID string, seqs []int) ([]Step, error) {
	if runID == "" || len(seqs) == 0 {
		return []Step{}, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT seq, kind, tool, input, summary, status, COALESCE(query_id::text, ''), duration_ms, created_at, COALESCE(output, '')
		FROM task_run_steps WHERE run_id = $1 AND seq = ANY($2) ORDER BY seq`, runID, seqs)
	if err != nil {
		return nil, fmt.Errorf("reading evidence steps: %w", err)
	}
	defer rows.Close()
	out := []Step{}
	for rows.Next() {
		var (
			st    Step
			input []byte
		)
		if err := rows.Scan(&st.Seq, &st.Kind, &st.Tool, &input, &st.Summary, &st.Status, &st.QueryID, &st.DurationMS, &st.CreatedAt, &st.Output); err != nil {
			return nil, fmt.Errorf("reading evidence step: %w", err)
		}
		utc(&st.CreatedAt)
		if len(input) > 0 {
			st.Input = input
		}
		out = append(out, st)
	}
	return out, rows.Err()
}
