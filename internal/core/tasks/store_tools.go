package tasks

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/actions"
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
	if err := actions.Append(ctx, tx, at, actions.Entry{TaskID: taskID, Kind: kind, Actor: actor, Detail: map[string]any{"reason": reason}}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// undoAskers returns the name of whoever asked for each of these undos, by the undo's id. Someone since deleted is left out.
func (s *store) undoAskers(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := s.db.Query(ctx, `
		SELECT p.id::text, COALESCE(NULLIF(u.name, ''), u.username)
		  FROM task_action_proposals p JOIN users u ON u.id::text = p.undo_asked_by
		 WHERE p.id = ANY($1::uuid[])`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading who asked for an undo: %w", err)
	}
	var id, name string
	if _, err := pgx.ForEachRow(rows, []any{&id, &name}, func() error { out[id] = name; return nil }); err != nil {
		return nil, fmt.Errorf("reading who asked for an undo: %w", err)
	}
	return out, nil
}
