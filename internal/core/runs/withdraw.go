package runs

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/rs/zerolog/log"
)

// removeWithdrawn removes the lineage edges and documents this owner's last run sent and this run did not. It follows removeStale: it runs only after a harvest that succeeded, only against the owner's own baseline, and leaves alone an edge another pipeline still sends, an edge someone added by hand and a document a person wrote. A removal that fails on an error stays in this run's baseline so the next run tries again, and so does what belongs to a part the run could not read. With remove unset nothing is removed, which is how a run that took over another owner's baseline keeps its unread parts.
func (s *service) removeWithdrawn(ctx context.Context, run *plugin.Run, baseline map[string]*plugin.RunCheckpoint, current map[string]bool, kept *keptParts, remove bool, response *ProcessAssetsResponse) {
	if kept != nil {
		for key := range kept.places {
			if err := s.addCheckpoint(ctx, run, placeEntity, key, StatusUnchanged, nil); err != nil {
				log.Error().Err(err).Str("entity_mrn", key).Msg("Failed to remember where an unread asset belongs")
			}
		}
	}
	settled := &settledPairs{service: s, run: run, sent: current, response: response, done: map[string]error{}}
	for key, cp := range baseline {
		if cp.Operation == StatusDeleted || current[key] {
			continue
		}
		if kept.keeps(cp, key) {
			s.keepInBaseline(ctx, run, cp, key)
			if cp.EntityType == "documentation" {
				s.closeKeptDocumentation(ctx, run, key)
			}
			continue
		}
		if !remove {
			continue
		}
		// The run may have sent it under an MRN its assets have moved to since, and removing it under the old one would remove what was just written.
		renamed, err := s.keyToday(ctx, cp.EntityType, key)
		if err != nil {
			log.Warn().Err(err).Str("entity_mrn", key).Msg("Failed to look up a withdrawn entity, keeping it")
			s.keepInBaseline(ctx, run, cp, key)
			continue
		}
		if current[renamed] {
			continue
		}
		if cp.EntityType == "lineage" {
			if err := settled.settle(ctx, renamed); err != nil {
				log.Error().Err(err).Str("entity_mrn", key).Msg("Failed to remove a withdrawn link, keeping it for the next run")
				s.keepInBaseline(ctx, run, cp, key)
			}
			continue
		}
		if cp.EntityType != "documentation" {
			continue
		}
		// Each pipeline stores its documents under its own source, so only another owner of this pipeline and source shares them.
		elsewhere, err := s.repo.CheckpointedElsewhere(ctx, cp.EntityType, key, run.PipelineName, run.SourceName, run.Owner, true)
		if err == nil && !elsewhere && renamed != key {
			// Another run may have sent it since its assets moved, such as to a zone.
			elsewhere, err = s.repo.CheckpointedElsewhere(ctx, cp.EntityType, renamed, run.PipelineName, run.SourceName, run.Owner, true)
		}
		if err != nil {
			log.Warn().Err(err).Str("entity_mrn", key).Msg("Failed to check whether another run still sends a withdrawn document, keeping it")
			s.keepInBaseline(ctx, run, cp, key)
			continue
		}
		if elsewhere {
			continue
		}

		deleted, err := s.deleteCheckpointedDocumentation(ctx, run.PipelineName, run.SourceName, key)
		if err != nil {
			log.Error().Err(err).Str("entity_mrn", key).Msg("Failed to remove a withdrawn entity, keeping it for the next run")
			s.keepInBaseline(ctx, run, cp, key)
			continue
		}
		if !deleted {
			continue
		}
		response.DocumentationDeleted++
		s.recordDeleted(ctx, run, cp.EntityType, key)
	}
	if remove {
		if len(baseline) == 0 && kept == nil {
			settled.settleRenamed(ctx)
		}
		settled.settleLeft(ctx)
	}
}

// recordDeleted notes in a run that something the pipeline sent before is gone.
func (s *service) recordDeleted(ctx context.Context, run *plugin.Run, entityType, key string) {
	entity := &RunEntity{ID: uuid.New().String(), RunID: run.RunID, EntityType: entityType, EntityMRN: key, Status: StatusDeleted, CreatedAt: time.Now()}
	if err := s.repo.AddRunEntity(ctx, run.ID, entity); err != nil {
		log.Error().Err(err).Str("run_id", run.RunID).Str("entity_mrn", key).Msg("Failed to add deleted run entity")
	}
	if err := s.addCheckpoint(ctx, run, entityType, key, StatusDeleted, []string{}); err != nil {
		log.Error().Err(err).Str("run_id", run.RunID).Str("entity_mrn", key).Msg("Failed to add deleted checkpoint")
	}
}

// keyToday is the checkpoint key a link or document would have if it were sent now, with the MRNs its assets have today.
func (s *service) keyToday(ctx context.Context, entityType, key string) (string, error) {
	if entityType == "documentation" {
		docType, assetMRN, ok := parseDocumentationCheckpointKey(key)
		if !ok {
			return key, nil
		}
		resolved, err := s.assetService.ResolveMRN(ctx, assetMRN)
		if err != nil || resolved == "" {
			return key, err
		}
		return documentationCheckpointKey(docType, resolved), nil
	}
	lineageType, source, target, ok := parseLineageCheckpointKey(key)
	if !ok {
		return key, nil
	}
	resolved, err := s.assetService.ResolveMRNs(ctx, []string{source, target})
	if err != nil {
		return key, err
	}
	return lineageCheckpointKey(lineageType, resolved[0], resolved[1]), nil
}

// keepInBaseline copies a checkpoint from the last run into this one, so the next run sees the entity again.
func (s *service) keepInBaseline(ctx context.Context, run *plugin.Run, cp *plugin.RunCheckpoint, key string) {
	if err := s.addCheckpoint(ctx, run, cp.EntityType, key, cp.Operation, cp.SourceFields); err != nil {
		log.Error().Err(err).Str("entity_mrn", key).Msg("Failed to keep a withdrawn entity in the baseline")
	}
}
