package runs

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/rs/zerolog/log"
)

// removeWithdrawn removes the lineage edges and documents this owner's last run sent and this run did not. It follows removeStale: it runs only after a harvest that succeeded, only against the owner's own baseline, and leaves alone an edge another pipeline still sends or declared since, an edge someone added by hand and a document a person wrote. A removal that fails on an error stays in this run's baseline so the next run tries again, and so does what belongs to a part the run could not read. With remove unset nothing is removed, which is how a run that took over another owner's baseline keeps its unread parts.
func (s *service) removeWithdrawn(ctx context.Context, run *plugin.Run, baseline map[string]*plugin.RunCheckpoint, current map[string]bool, kept *keptParts, remove bool, response *ProcessAssetsResponse) {
	if kept != nil {
		for key := range kept.places {
			if err := s.addCheckpoint(ctx, run, placeEntity, key, StatusUnchanged, nil); err != nil {
				log.Error().Err(err).Str("entity_mrn", key).Msg("Failed to remember where an unread asset belongs")
			}
		}
	}
	for key, cp := range baseline {
		if cp.Operation == StatusDeleted || current[key] {
			continue
		}
		if kept.keeps(cp, key) {
			s.keepInBaseline(ctx, run, cp, key)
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
		var samePipelineSource bool
		switch cp.EntityType {
		case "lineage":
			// Another pipeline may send the same relation, which is one row whoever declares it.
		case "documentation":
			// Each pipeline stores its documents under its own source, so only another owner of this pipeline and source shares them.
			samePipelineSource = true
		default:
			continue
		}
		elsewhere, err := s.repo.CheckpointedElsewhere(ctx, cp.EntityType, key, run.PipelineName, run.SourceName, run.Owner, samePipelineSource)
		if err == nil && !elsewhere && renamed != key {
			// Another run may have sent it since its assets moved, such as to a zone.
			elsewhere, err = s.repo.CheckpointedElsewhere(ctx, cp.EntityType, renamed, run.PipelineName, run.SourceName, run.Owner, samePipelineSource)
		}
		if err != nil {
			log.Warn().Err(err).Str("entity_mrn", key).Msg("Failed to check whether another run still sends a withdrawn entity, keeping it")
			s.keepInBaseline(ctx, run, cp, key)
			continue
		}
		if elsewhere {
			s.forgetSender(ctx, cp.EntityType, renamed, run.Owner)
			continue
		}

		var deleted bool
		if cp.EntityType == "lineage" {
			deleted, err = s.deleteDeclaredEdge(ctx, key, run.PipelineName, run.Owner)
		} else {
			deleted, err = s.deleteCheckpointedDocumentation(ctx, run.PipelineName, run.SourceName, key)
		}
		if err != nil {
			log.Error().Err(err).Str("entity_mrn", key).Msg("Failed to remove a withdrawn entity, keeping it for the next run")
			s.keepInBaseline(ctx, run, cp, key)
			continue
		}
		// Nothing to record when it was already gone, such as an edge that went with an asset this run withdrew.
		if !deleted {
			s.forgetSender(ctx, cp.EntityType, renamed, run.Owner)
			continue
		}
		if cp.EntityType == "lineage" {
			response.LineageDeleted++
		} else {
			response.DocumentationDeleted++
		}

		entity := &RunEntity{ID: uuid.New().String(), RunID: run.RunID, EntityType: cp.EntityType, EntityMRN: key, Status: StatusDeleted, CreatedAt: time.Now()}
		if err := s.repo.AddRunEntity(ctx, run.ID, entity); err != nil {
			log.Error().Err(err).Str("run_id", run.RunID).Str("entity_mrn", key).Msg("Failed to add deleted run entity")
		}
		if err := s.addCheckpoint(ctx, run, cp.EntityType, key, StatusDeleted, []string{}); err != nil {
			log.Error().Err(err).Str("run_id", run.RunID).Str("entity_mrn", key).Msg("Failed to add deleted checkpoint")
		}
	}
}

// forgetSender takes a run's owner off a link that it no longer sends and others still say.
func (s *service) forgetSender(ctx context.Context, entityType, key, owner string) {
	lineageType, source, target, ok := parseLineageCheckpointKey(key)
	if entityType != "lineage" || !ok || owner == "" || s.lineageService == nil {
		return
	}
	if err := s.lineageService.ForgetSender(ctx, source, target, lineageType, owner); err != nil {
		log.Warn().Err(err).Str("entity_mrn", key).Msg("Failed to take the sender off a link it no longer sends")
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

// deleteDeclaredEdge deletes the edge a lineage checkpoint names when this pipeline is still the one that declared it. An edge another pipeline declared since, one that a pipeline Marmot runs reads too, one a person added and one OpenLineage observed are left alone, and an edge whose source asset is gone went with it.
func (s *service) deleteDeclaredEdge(ctx context.Context, key, pipelineName, owner string) (bool, error) {
	lineageType, source, target, ok := parseLineageCheckpointKey(key)
	if !ok || s.lineageService == nil {
		return false, nil
	}
	_, err := s.assetService.GetByMRN(ctx, source)
	if errors.Is(err, asset.ErrAssetNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	edge, err := s.lineageService.FindEdge(ctx, source, target, lineageType)
	if err != nil || edge == nil {
		return false, err
	}
	if edge.Origin != "declared" || edge.DeclaredBy != pipelineName {
		return false, nil
	}
	// The other's last run may still be going or have ended badly, so what it recorded doesn't say it.
	if edge.SentBySchedule != "" && edge.SentBySchedule != owner {
		return false, nil
	}
	if err := s.lineageService.DeleteDirectLineage(ctx, edge.ID); err != nil {
		return false, err
	}
	return true, nil
}
