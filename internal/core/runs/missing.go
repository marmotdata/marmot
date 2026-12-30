package runs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/plugin"
)

// StatusKept is an asset a run found none of the type of, or one that was in such an asset, which stays until a person says that it is gone.
const StatusKept = "kept"

// ErrNotLatest refuses to remove what a run kept once a later run has looked, or while one does, since that run may find it.
var ErrNotLatest = errors.New("a later run has looked again or is looking now, so nothing was removed. See what the latest run says")

// RemoveMissingResponse is what became of the assets a run kept because it found none of their type.
type RemoveMissingResponse struct {
	// AssetsDeleted are the assets nobody else describes. The others only lost what this pipeline said of them.
	AssetsDeleted int                   `json:"assets_deleted"`
	Missing       *plugin.MissingAssets `json:"missing"`
	// Warnings are what a person should know of it, such as assets kept because people wrote on them.
	Warnings []string `json:"warnings,omitempty"`
} // @name RemoveMissingResponse

// noteMissing completes a summary with what the run kept of the types it found none of. It is read from the record, as a client may send the summary.
func (s *service) noteMissing(ctx context.Context, run *plugin.Run) error {
	if run.Summary != nil {
		run.Summary.Missing = nil
	}
	if run.Status != plugin.StatusCompleted {
		return nil
	}
	types, err := s.repo.KeptTypes(ctx, run.ID)
	if err != nil || len(types) == 0 {
		return err
	}
	if run.Summary == nil {
		run.Summary = &plugin.RunSummary{}
	}
	run.Summary.Missing = &plugin.MissingAssets{Types: types, Warning: slices.IndexFunc(run.Summary.Warnings, isKindsWarning)}
	return nil
}

// RemoveMissing removes what the warning of a run counted, because a person says that it is really gone. It is the removal the run would have done, so the same guards hold and the same record is written, and a run that finds an asset again brings it back.
func (s *service) RemoveMissing(ctx context.Context, id, by string) (*RemoveMissingResponse, error) {
	run, err := s.GetRun(ctx, id)
	if err != nil {
		return nil, err
	}
	switch {
	case run.Summary == nil || run.Summary.Missing == nil:
		return nil, fmt.Errorf("%w: this run kept nothing that can be removed", ErrInvalidInput)
	case run.Summary.Missing.RemovedAt != nil:
		return &RemoveMissingResponse{Missing: run.Summary.Missing}, nil
	}
	// Half of a removal would only be finished by the next run.
	ctx = context.WithoutCancel(ctx)
	claimed, err := s.repo.ClaimMissing(ctx, run.ID, by)
	if err != nil {
		return nil, err
	}
	if !claimed {
		return nil, ErrNotLatest
	}
	if run, err = s.GetRun(ctx, id); err != nil {
		return nil, err
	}

	kept, err := s.repo.KeptAssets(ctx, run.ID)
	if err != nil {
		return nil, err
	}
	before, _, err := s.repo.GetLastRunCheckpoints(ctx, run.PipelineName, run.SourceName, run.Owner, run.ID)
	if err != nil {
		return nil, fmt.Errorf("getting last run checkpoints: %w", err)
	}
	assets, err := s.currentAssetCheckpoints(ctx, before)
	if err != nil {
		return nil, err
	}
	today, err := s.assetService.ResolveMRNs(ctx, kept)
	if err != nil {
		return nil, fmt.Errorf("resolving the assets a run kept: %w", err)
	}
	stale, gone := map[string]*plugin.RunCheckpoint{}, map[string]bool{}
	for i, m := range kept {
		if today[i] != "" {
			m = today[i]
		}
		gone[m], gone[kept[i]] = true, true
		if cp := assets[m]; cp != nil {
			stale[m] = cp
		}
	}
	result := &ProcessAssetsResponse{}
	s.removeStale(ctx, run, run.RunID, WriterKey(run.PipelineName, run.SourceName, run.Owner), stale, nil, nil, result)

	links := map[string]*plugin.RunCheckpoint{}
	for key, cp := range before {
		if _, source, target, ok := parseLineageCheckpointKey(key); ok && (gone[source] || gone[target]) {
			links[key] = cp
		}
		if _, m, ok := parseDocumentationCheckpointKey(key); ok && gone[m] {
			links[key] = cp
		}
	}
	s.removeWithdrawn(ctx, run, links, nil, nil, true, result)

	run.Summary.Warnings = slices.DeleteFunc(run.Summary.Warnings, isKindsWarning)
	run.Summary.FoundNothing = len(run.Summary.Warnings) > 0 && strings.HasPrefix(run.Summary.Warnings[0], foundNo)
	run.Summary.Warnings = append(run.Summary.Warnings, result.Warnings...)
	run.Summary.Missing.Warning = -1
	if err := s.repo.Update(ctx, run); err != nil {
		return nil, fmt.Errorf("updating run: %w", err)
	}
	log.Info().Str("run_id", run.RunID).Str("pipeline", run.PipelineName).Str("by", by).Int("kept", len(kept)).Int("assets_deleted", len(result.StaleEntitiesRemoved)).Msg("Removed what a run did not find, as a person asked")
	return &RemoveMissingResponse{AssetsDeleted: len(result.StaleEntitiesRemoved), Missing: run.Summary.Missing, Warnings: result.Warnings}, nil
}

// recordKept writes down which assets the warning about whole types counts, so that a person can have just those removed.
func (s *service) recordKept(ctx context.Context, run *plugin.Run, mrns []string, name func(string) string) error {
	for _, m := range mrns {
		entity := &RunEntity{ID: uuid.New().String(), RunID: run.RunID, EntityType: "asset", EntityMRN: m, EntityName: name(m), Status: StatusKept, CreatedAt: time.Now()}
		if err := s.repo.AddRunEntity(ctx, run.ID, entity); err != nil {
			return fmt.Errorf("recording an asset the run kept: %w", err)
		}
	}
	return nil
}

func (r *PostgresRepository) KeptTypes(ctx context.Context, runDBID string) ([]plugin.MissingType, error) {
	rows, err := r.db.Query(ctx, `
		SELECT a.type, count(*) FROM run_entities e JOIN assets a ON a.mrn = e.entity_mrn
		WHERE e.run_id = $1 AND e.entity_type = 'asset' AND e.status = 'kept'
		GROUP BY a.type ORDER BY a.type`, runDBID)
	if err != nil {
		return nil, fmt.Errorf("counting what a run kept: %w", err)
	}
	types, err := pgx.CollectRows(rows, pgx.RowToStructByPos[plugin.MissingType])
	if err != nil {
		return nil, fmt.Errorf("counting what a run kept: %w", err)
	}
	return types, nil
}

func (r *PostgresRepository) KeptAssets(ctx context.Context, runDBID string) ([]string, error) {
	rows, err := r.db.Query(ctx, `SELECT entity_mrn FROM run_entities WHERE run_id = $1 AND entity_type = 'asset' AND status = 'kept' ORDER BY entity_mrn`, runDBID)
	if err != nil {
		return nil, fmt.Errorf("reading what a run kept: %w", err)
	}
	kept, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reading what a run kept: %w", err)
	}
	return kept, nil
}

func (r *PostgresRepository) ClaimMissing(ctx context.Context, runDBID, by string) (bool, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE runs r SET summary = jsonb_set(summary, '{missing}', summary->'missing' || jsonb_build_object('removed_by', $2::text, 'removed_at', now()))
		WHERE id = $1 AND status = 'completed' AND NOT summary->'missing' ? 'removed_at'
		  AND NOT EXISTS (
			SELECT 1 FROM runs l
			WHERE l.pipeline_name = r.pipeline_name AND l.source_name = r.source_name AND l.owner = r.owner AND l.id <> r.id
			  AND (l.status = 'running'
			    OR l.status = 'completed' AND (l.started_at > r.started_at OR l.completed_at > r.completed_at)
			    -- One that was cut short may have found some before.
			    OR l.started_at > r.started_at AND EXISTS (
				SELECT 1 FROM run_entities f JOIN run_entities k ON k.run_id = r.id AND k.entity_type = f.entity_type AND k.entity_mrn = f.entity_mrn
				WHERE f.run_id = l.id AND f.entity_type = 'asset' AND f.status IN ('created', 'updated', 'unchanged') AND k.status = 'kept')))`, runDBID, by)
	if err != nil {
		return false, fmt.Errorf("claiming what a run kept: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}
