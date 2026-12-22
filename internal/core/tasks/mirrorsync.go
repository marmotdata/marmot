package tasks

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

// Keeping each task's asset in step with it. The asset follows the task and never holds it up: what fails is logged, the task forgets its asset and the scheduler makes it again.

const (
	// mirrorTimeout bounds one change to a task's asset, made while someone waits for the task to be saved.
	mirrorTimeout = 10 * time.Second
	// mirrorInterval is how often the scheduler compares the tasks with their assets.
	mirrorInterval = 5 * time.Minute
)

// mirrorTask makes t's asset, or brings it up to date, and sets t.AssetID.
func (s *Service) mirrorTask(ctx context.Context, t *Task) {
	if s.mirror == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mirrorTimeout)
	defer cancel()
	id, err := s.mirror.Ensure(ctx, agentAsset(t))
	if err != nil {
		log.Warn().Err(err).Str("task_id", t.ID).Msg("Bringing a task's asset up to date failed; it is tried again later")
		id = ""
	}
	if id == t.AssetID {
		return
	}
	if err := s.store.setAsset(ctx, t.ID, id); err != nil {
		log.Warn().Err(err).Str("task_id", t.ID).Msg("Recording a task's asset failed")
		return
	}
	t.AssetID = id
}

// searchType is what a task is called in the search index.
const searchType = "task"

// published brings what stands for a task that just changed up to date: its entry in an outside search index and its asset.
func (s *Service) published(ctx context.Context, t *Task) {
	if s.search != nil {
		s.search.OnEntityChanged(context.WithoutCancel(ctx), searchType, t.ID)
	}
	s.mirrorTask(ctx, t)
}

// unpublished takes away what stood for a task that was deleted.
func (s *Service) unpublished(ctx context.Context, taskID string) {
	if s.search != nil {
		s.search.OnEntityDeleted(context.WithoutCancel(ctx), searchType, taskID)
	}
	s.unmirrorTask(ctx, taskID)
}

// getMirrored reads a task that just changed, with its asset and search entry up to date.
func (s *Service) getMirrored(ctx context.Context, id string) (*Task, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	s.published(ctx, t)
	return t, nil
}

// unmirrorTask takes away the asset of a task that was deleted.
func (s *Service) unmirrorTask(ctx context.Context, taskID string) {
	if s.mirror == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), mirrorTimeout)
	defer cancel()
	if err := s.mirror.Remove(ctx, taskID); err != nil {
		log.Warn().Err(err).Str("task_id", taskID).Msg("Removing a deleted task's asset failed; it is tried again later")
	}
}

// reconcileMirror makes the assets that are missing and removes those whose task is gone, every mirrorInterval.
func (s *Service) reconcileMirror(ctx context.Context, now time.Time) error {
	if s.mirror == nil || now.Sub(s.mirroredAt) < mirrorInterval {
		return nil
	}
	s.mirroredAt = now
	// Read before the tasks, so one saved in between is never taken for gone
	mirrored, err := s.mirror.TaskIDs(ctx)
	if err != nil {
		return fmt.Errorf("listing the tasks that have an asset: %w", err)
	}
	assets, err := s.store.taskAssets(ctx)
	if err != nil {
		return err
	}
	has := make(map[string]bool, len(mirrored))
	for _, id := range mirrored {
		has[id] = true
		if _, ok := assets[id]; !ok {
			s.unmirrorTask(ctx, id)
		}
	}
	for id, assetID := range assets {
		if has[id] && assetID != "" {
			continue
		}
		t, err := s.taskWithBindings(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		s.mirrorTask(ctx, t)
	}
	return ctx.Err()
}

// taskAssets maps every task to its asset's id, empty for one that has none.
func (s *store) taskAssets(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.Query(ctx, `SELECT id::text, COALESCE(asset_id, '') FROM tasks`)
	if err != nil {
		return nil, fmt.Errorf("listing tasks' assets: %w", err)
	}
	out := map[string]string{}
	var id, assetID string
	_, err = pgx.ForEachRow(rows, []any{&id, &assetID}, func() error {
		out[id] = assetID
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing tasks' assets: %w", err)
	}
	return out, nil
}

// setAsset records which asset stands for a task, or none when assetID is empty.
func (s *store) setAsset(ctx context.Context, taskID, assetID string) error {
	var id any
	if assetID != "" {
		id = assetID
	}
	if _, err := s.db.Exec(ctx, `UPDATE tasks SET asset_id = $2 WHERE id = $1`, taskID, id); err != nil {
		return fmt.Errorf("recording a task's asset: %w", err)
	}
	return nil
}
