package runs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
)

// linksAtOnce is how many links are written in one transaction, with the run's record of them.
const linksAtOnce = lineage.MaxDeclared

// linkWriter is what a run knows while it writes its links.
type linkWriter struct {
	run             *plugin.Run
	runID, pipeline string
	community       *communityRun
	owned           map[string]bool
	before          map[string]*plugin.RunCheckpoint
	// current collects the checkpoint keys of every link the run sent.
	current map[string]bool
	assets  []AssetResult
	// full collects the links whose two assets have too many of unknown types so far. They are tried again once those that the run no longer sends are gone.
	full *[]*link
	// at is how many links of the run came before those being written.
	at int
}

// link is one link of a run on its way into the catalog.
type link struct {
	LineageInput
	source, target, key, hash string
	// at is the link's place among the run's results.
	at     int
	result LineageResult
}

// writeLinks writes some of a run's links together, and each that this leaves over by itself. A run that is cut stops between two writes.
func (s *service) writeLinks(ctx context.Context, w *linkWriter, inputs []LineageInput) ([]LineageResult, error) {
	cut, ctx := ctx, lineage.WithSender(context.WithoutCancel(ctx), w.run.Owner)
	n := len(inputs)
	mrns := make([]string, 3*n)
	for i, lin := range inputs {
		mrns[i], mrns[n+i], mrns[2*n+i] = lin.Source, lin.Target, lin.JobMRN
	}
	refs, unresolved := s.assetService.ResolveMRNs(ctx, mrns)
	if unresolved != nil {
		// A job that cannot be read fails its own link only, so each link then resolves its job by itself.
		var err error
		if refs, err = s.assetService.ResolveMRNs(ctx, mrns[:2*n]); err != nil {
			return nil, fmt.Errorf("resolving lineage MRNs: %w", err)
		}
		refs = append(refs, make([]string, n)...)
	}

	links, sent, edges := make([]*link, 0, len(inputs)), make([]*link, 0, len(inputs)), make([]lineage.Declared, 0, len(inputs))
	for i, lin := range inputs {
		source, target, job := refs[i], refs[n+i], refs[2*n+i]
		if source != "" && source == target {
			// A link of an asset to itself, such as a table whose foreign key points at its own rows, says nothing in a lineage graph.
			continue
		}
		l := &link{LineageInput: lin, source: source, target: target, key: lineageCheckpointKey(lin.Type, source, target), hash: hashLineage(lin)}
		l.result = LineageResult{Source: source, Target: target, Type: lin.Type}
		links = append(links, l)
		// Every edge the run sent counts as still sent, refused or failed ones too, so none of them reads as withdrawn.
		w.current[l.key] = true
		if w.community != nil && !s.ownsMRN(ctx, w.community, w.owned, source) && !s.ownsMRN(ctx, w.community, w.owned, target) {
			// An edge between two assets the plugin does not own would rewire another system's lineage, so one end must be the plugin's own.
			l.result.Status = StatusFailed
			l.result.Error = fmt.Sprintf("community plugin %s may only add lineage to or from an asset its own pipeline describes", w.community.source)
			continue
		}
		sent = append(sent, l)
		edges = append(edges, lineage.Declared{Source: source, Target: target, Type: lin.Type, JobMRN: job, ColumnLineage: lin.ColumnLineage})
	}

	// Every run writes its edges, whatever the checkpoints say. An edge is rejected when either end is missing, which happens routinely: a plugin emits an edge to a table another source has not been ingested yet. The failure is still checkpointed, and a checkpoint alone used to be taken as proof the edge was already there, so the edge was never written again under that pipeline name. Writing an edge that exists returns the existing one.
	var written []lineage.Declaration
	if len(edges) > 0 && unresolved == nil {
		var err error
		written, err = s.lineageService.DeclareLineages(ctx, edges, w.pipeline, func(b *pgx.Batch, done []lineage.Declaration) {
			for i, l := range sent {
				if done[i].Written {
					l.result.Status = w.status(l, done[i].DeclareOutcome)
					entity, checkpoint := w.record(l)
					s.repo.QueueRecord(b, w.run.ID, entity, checkpoint)
				}
			}
		})
		if err != nil {
			log.Warn().Err(err).Str("run_id", w.runID).Int("links", len(edges)).Msg("Failed to write links together, so each is written by itself")
		}
	}
	for i, l := range sent {
		if written != nil && written[i].Refused {
			*w.full = append(*w.full, l)
		} else if written == nil || !written[i].Written {
			if err := cut.Err(); err != nil {
				return nil, fmt.Errorf("writing to the catalog was cut short: %w", err)
			}
			s.writeLink(ctx, w, l)
		}
	}

	results := make([]LineageResult, len(links))
	for i, l := range links {
		l.at = w.at + i
		results[i] = l.result
	}
	return results, nil
}

// writeLink writes one link by itself, with its MRNs resolved anew.
func (s *service) writeLink(ctx context.Context, w *linkWriter, l *link) {
	outcome, err := s.lineageService.DeclareLineage(ctx, l.source, l.target, l.Type, l.JobMRN, w.pipeline, l.ColumnLineage)
	switch {
	case err != nil && waitsForAsset(err, w.assets):
		log.Debug().Str("source", l.source).Str("target", l.target).Str("type", l.Type).Msg("Lineage waits for an asset the catalog does not hold yet")
		l.result.Status = StatusWaiting
	case errors.Is(err, lineage.ErrManyRelations):
		if w.full != nil {
			*w.full = append(*w.full, l)
			return
		}
		l.result.Status, l.result.Error = StatusFailed, err.Error()
	case err != nil:
		log.Error().Err(err).Str("source", l.source).Str("target", l.target).Str("type", l.Type).Msg("Failed to create lineage")
		l.result.Status = StatusFailed
	default:
		l.result.Status = w.status(l, outcome)
	}
	entity, checkpoint := w.record(l)
	if err := s.repo.AddRunEntity(ctx, w.run.ID, entity); err != nil {
		log.Error().Err(err).Str("run_id", w.runID).Str("entity_mrn", l.key).Msg("Failed to add lineage run entity")
	}
	if err := s.repo.AddCheckpoint(ctx, w.run.ID, checkpoint); err != nil {
		log.Error().Err(err).Str("run_id", w.runID).Str("entity_mrn", l.key).Msg("Failed to add lineage checkpoint")
	}
}

// status says what writing a link changed. The checkpoint records what the last run declared, not what the catalog holds, so an edge is unchanged only when it was still there and this pipeline was still the one that declared it.
func (w *linkWriter) status(l *link, outcome lineage.DeclareOutcome) string {
	checkpoint := w.before[l.key]
	switch {
	case checkpoint == nil || checkpoint.Operation == StatusDeleted:
		return StatusCreated
	case checkpoint.Operation != StatusFailed && len(checkpoint.SourceFields) > 0 && checkpoint.SourceFields[0] == l.hash && outcome.Existed && !outcome.TookOver:
		return StatusUnchanged
	}
	return StatusUpdated
}

// record is what the run notes of a link it wrote or failed to.
func (w *linkWriter) record(l *link) (*RunEntity, *plugin.RunCheckpoint) {
	now := time.Now()
	// A checkpoint only has to say the edge was not written, in the word earlier releases know.
	operation := l.result.Status
	if operation == StatusWaiting {
		operation = StatusFailed
	}
	return &RunEntity{
		ID: uuid.New().String(), RunID: w.runID, EntityType: "lineage", EntityMRN: l.key,
		EntityName: fmt.Sprintf("%s -> %s", l.source, l.target), Status: l.result.Status, ErrorMessage: l.result.Error, CreatedAt: now,
	}, &plugin.RunCheckpoint{
		ID: uuid.New().String(), RunID: w.run.RunID, EntityType: "lineage", EntityMRN: l.key,
		Operation: operation, SourceFields: []string{l.hash}, CreatedAt: now,
	}
}

// writeFull tries once more to write the links that were too many before, now that those the run no longer sends are gone.
func (s *service) writeFull(ctx context.Context, w *linkWriter, results []LineageResult) {
	ctx = lineage.WithSender(context.WithoutCancel(ctx), w.run.Owner)
	links := *w.full
	w.full = nil
	for _, l := range links {
		s.writeLink(ctx, w, l)
		results[l.at] = l.result
	}
}

// leftOut says how many links weren't kept because their two assets have too many of types that Marmot doesn't know, and of which assets.
func leftOut(results []LineageResult) []string {
	n := 0
	var pairs []string
	seen := map[string]bool{}
	for _, l := range results {
		if l.Error != lineage.ErrManyRelations.Error() {
			continue
		}
		n++
		if pair := l.Source + " and " + l.Target; !seen[pair] {
			seen[pair] = true
			pairs = append(pairs, pair)
		}
	}
	if n == 0 {
		return nil
	}
	between := strings.Join(pairs[:min(len(pairs), 3)], ", ")
	if more := len(pairs) - 3; more > 0 {
		between += fmt.Sprintf(" and %d more pairs", more)
	}
	return []string{fmt.Sprintf("%s of lineage left out, between %s: %s. Send a type that Marmot knows, such as FEEDS, DEPENDS_ON or REFERENCES", countItems(n), between, lineage.ErrManyRelations)}
}
