package runs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// StatusKept is an asset a run kept because it found nothing where there was something, which stays until a person says that it is gone.
const StatusKept = "kept"

// ErrNotLatest refuses to remove what a run kept once a later run has looked, or while one does, since that run may find it.
var ErrNotLatest = errors.New("a later run has looked again or is looking now, so nothing was removed. See what the latest run says")

var errNotAllRemoved = errors.New("not everything could be removed. Try again")

const (
	// removedAtOnce is how many assets go before Marmot looks again whether a later run has found some, and removers how many go at the same time.
	removedAtOnce = 100
	removers      = 4
	// lookAgain is how often a run looks whether a removal is done.
	lookAgain = 250 * time.Millisecond
)

// RemoveMissingResponse is what became of the assets a run kept because it found nothing where there was something.
type RemoveMissingResponse struct {
	// AssetsDeleted are the assets nobody else describes. The others only lost what this pipeline said of them.
	AssetsDeleted int                   `json:"assets_deleted"`
	Missing       *plugin.MissingAssets `json:"missing"`
	// Warnings are what a person should know of it, such as assets kept because people wrote on them.
	Warnings []string `json:"warnings,omitempty"`
} // @name RemoveMissingResponse

// wholeTypes gives the types a reason of unread parts is about when it is about nothing else and the run found none of any of them.
func wholeTypes(parts []NotReadInput, reason string, results []AssetResult) []string {
	var types []string
	for _, p := range parts {
		if p.Reason != reason {
			continue
		}
		segment := mrn.Asset(p.Type, "", "").Type
		if p.Under != "" || slices.ContainsFunc(results, func(a AssetResult) bool {
			return !a.isClosed() && (typeOf(a.MRN) == segment || strings.EqualFold(a.Type, p.Type))
		}) {
			return nil
		}
		types = append(types, p.Type)
	}
	return types
}

// mayBeGone notes assets that a person may say are gone, and the warning that tells of them.
func (k *keptParts) mayBeGone(line string, stored map[string]*asset.Asset, mrns []string) {
	if k.missing == nil {
		k.missing, k.may = &plugin.MissingAssets{}, map[string]*asset.Asset{}
	}
	k.missing.Warnings = append(k.missing.Warnings, line)
	for _, m := range mrns {
		k.may[m] = stored[m]
	}
}

// noneOf notes the types an unread part names, with how many of each it kept.
func (k *keptParts) noneOf(stored map[string]*asset.Asset, mrns, types []string) {
	for _, t := range types {
		n := 0
		for _, m := range mrns {
			if stored[m] != nil && strings.EqualFold(stored[m].Type, t) {
				n++
			}
		}
		if n > 0 {
			k.missing.NoneOf = append(k.missing.NoneOf, plugin.MissingType{Type: t, Count: n})
		}
	}
}

// runsOf lists the runs that some of the assets of a baseline were last in.
func runsOf(baseline map[string]*plugin.RunCheckpoint, mrns []string) []string {
	var out []string
	for _, m := range mrns {
		if id := baseline[m].RunID; !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// recordKept writes down which assets a person can say are gone, and what the page tells of them.
func (s *service) recordKept(ctx context.Context, run *plugin.Run, kept *keptParts) error {
	if kept == nil || kept.missing == nil || len(kept.may) == 0 && kept.missing.Others == 0 {
		return nil
	}
	missing, byType := kept.missing, map[string]int{}
	mrns, names := slices.Sorted(maps.Keys(kept.may)), make([]string, 0, len(kept.may))
	for _, m := range mrns {
		name := ""
		if a := kept.may[m]; a != nil {
			byType[a.Type]++
			if a.Name != nil {
				name = *a.Name
			}
		}
		names = append(names, name)
	}
	missing.Count, missing.Types = len(mrns), []plugin.MissingType{}
	for _, t := range slices.Sorted(maps.Keys(byType)) {
		missing.Types = append(missing.Types, plugin.MissingType{Type: t, Count: byType[t]})
	}
	return s.repo.RecordKept(ctx, run.ID, missing, mrns, names)
}

// noteMissing puts into the summary of a run that ends what Marmot itself noted of what the run kept, as a client may send the summary. A run that finds as little as the one whose assets a person said were gone has nothing to warn of.
func (s *service) noteMissing(ctx context.Context, run *plugin.Run, noted *plugin.MissingAssets) error {
	if run.Summary != nil {
		run.Summary.Missing = nil
	}
	if run.Status != plugin.StatusCompleted {
		return nil
	}
	if noted != nil {
		if run.Summary == nil {
			run.Summary = &plugin.RunSummary{}
		}
		run.Summary.Missing = noted
		return nil
	}
	if run.Summary == nil || !run.Summary.FoundNothing || len(run.Summary.Warnings) == 0 {
		return nil
	}
	settled, err := s.repo.SettledAsEmpty(ctx, run)
	if err != nil {
		return err
	}
	if settled != nil && !plugin.ReadsOtherwise(run.SourceName, settled.Config, run.Config) {
		run.Summary.Warnings, run.Summary.FoundNothing = run.Summary.Warnings[1:], false
	}
	return nil
}

// WaitForRemoval looks after the run is on record as running, so no removal starts once it has returned.
func (s *service) WaitForRemoval(ctx context.Context, runID string) error {
	for waited := false; ; waited = true {
		run, err := s.repo.GetByRunID(ctx, runID)
		if err != nil {
			return fmt.Errorf("getting run: %w", err)
		}
		if run.Status != plugin.StatusRunning {
			return fmt.Errorf("%w: this run has already ended. Run it again", ErrInvalidStatus)
		}
		going, err := s.repo.RemovalGoesOn(ctx, run)
		if err != nil || !going {
			return err
		}
		if !waited {
			log.Info().Str("run_id", run.RunID).Str("pipeline", run.PipelineName).Msg("Waiting until what an earlier run did not find is removed")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lookAgain):
		}
	}
}

// AlreadyEnded is what somebody hears who cancels a run that has ended.
func AlreadyEnded(missing *plugin.MissingAssets) string {
	if missing != nil && missing.Removing {
		return "This run has already ended. What it did not find is being removed, which can't be cancelled"
	}
	return "This run has already ended"
}

// RemoveMissing removes what the warnings of a run counted, because a person says that it is gone. It is the removal the run would have done, so the same guards hold and the same record is written, and a run that finds an asset again brings it back. One whose server stopped halfway goes on when somebody asks again.
func (s *service) RemoveMissing(ctx context.Context, id, by string) (*RemoveMissingResponse, error) {
	answer := func(run *plugin.Run) *RemoveMissingResponse {
		return &RemoveMissingResponse{AssetsDeleted: run.Summary.Missing.Removed, Missing: run.Summary.Missing}
	}
	var run *plugin.Run
	var hold RemovalHold
	for tries := 0; hold == nil; tries++ {
		var err error
		if run, err = s.GetRun(ctx, id); err != nil {
			return nil, err
		}
		switch {
		case run.Summary == nil || run.Summary.Missing == nil:
			return nil, fmt.Errorf("%w: this run kept nothing that can be removed", ErrInvalidInput)
		case run.Summary.Missing.RemovedAt != nil || run.Summary.Missing.Removing && tries > 0:
			return answer(run), nil
		case tries == 20:
			return nil, ErrNotLatest
		case tries > 0:
			time.Sleep(lookAgain)
		}
		// A run that looks whether it has to wait is in the way for an instant.
		if hold, err = s.repo.HoldRuns(ctx, run); err != nil {
			return nil, err
		}
	}
	defer hold.Release()
	// Half of a removal would only be finished by the next press.
	ctx = context.WithoutCancel(ctx)
	claimed, err := s.repo.ClaimMissing(ctx, run.ID, by)
	if err != nil {
		return nil, err
	}
	if run, err = s.GetRun(ctx, id); err != nil {
		return nil, err
	}
	switch {
	case claimed:
	case run.Summary.Missing.RemovedAt != nil:
		return answer(run), nil
	default:
		return nil, ErrNotLatest
	}
	return s.removeKept(ctx, run, hold)
}

func (s *service) removeKept(ctx context.Context, run *plugin.Run, hold RemovalHold) (*RemoveMissingResponse, error) {
	missing := run.Summary.Missing
	// Whatever stops this, somebody can ask again at once.
	defer func() {
		if missing.RemovedAt == nil {
			if err := s.repo.NoteRemoval(ctx, run.ID, missing, false); err != nil {
				log.Warn().Err(err).Str("run_id", run.RunID).Msg("Failed to note that a removal stopped")
			}
		}
	}()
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

	writer := WriterKey(run.PipelineName, run.SourceName, run.Owner)
	var warnings []string
	// went are those this pipeline no longer describes, and deleted those that are no more.
	went, deleted, stopped := map[string]bool{}, map[string]bool{}, false
	// Two that hold each other at the same time can keep one another from going, so what is left goes one by one.
	for _, atOnce := range []int{removers, 1} {
		left := slices.DeleteFunc(slices.Sorted(maps.Keys(stale)), func(m string) bool { return went[m] })
		for some := range slices.Chunk(left, removedAtOnce) {
			if stopped = s.lookedAgain(ctx, hold, run); stopped {
				break
			}
			parts, away := s.removeSome(ctx, run, writer, some, stale, atOnce)
			missing.PutAway += away
			for _, r := range parts {
				for _, m := range r.StaleEntitiesRemoved {
					deleted[m] = true
				}
				missing.Removed += len(r.StaleEntitiesRemoved)
				warnings = append(warnings, r.Warnings...)
			}
			stay, err := s.repo.NotRemoved(ctx, run.ID, some)
			if err != nil {
				return nil, err
			}
			for _, m := range some {
				if went[m] = !slices.Contains(stay, m); went[m] && !deleted[m] {
					missing.StillDescribed++
				}
			}
			if err := s.repo.NoteRemoval(ctx, run.ID, missing, true); err != nil {
				return nil, err
			}
		}
	}
	stopped = stopped || s.lookedAgain(ctx, hold, run)
	left := 0
	for m := range stale {
		if !went[m] {
			left++
		}
	}
	switch {
	case stopped && missing.Removed+missing.StillDescribed == 0:
		return nil, ErrNotLatest
	case stopped:
		warnings = append(warnings, fmt.Sprintf("A later run looked again meanwhile, so %d of the assets were left to it", left))
	case left > 0:
		return nil, fmt.Errorf("%w: %d of %d are left", errNotAllRemoved, left, missing.Count)
	default:
		result := &ProcessAssetsResponse{}
		links, forget := map[string]*plugin.RunCheckpoint{}, []string{}
		for key, cp := range before {
			_, source, target, isLink := parseLinkKey(key)
			_, documented, isDocument := parseDocumentationCheckpointKey(key)
			if !isLink && !isDocument || missing.Others == 0 && !gone[source] && !gone[target] && !gone[documented] {
				continue
			}
			forget = append(forget, key)
			// A link went with the asset at either end.
			if !deleted[source] && !deleted[target] {
				links[key] = cp
			}
		}
		// The next run compares with this one, so what is gone must not count as found by it. What can't be removed is put back.
		if err := s.repo.ForgetLinks(ctx, run.ID, forget); err != nil {
			return nil, err
		}
		s.signOfLife(ctx, run.ID, missing, func() {
			s.removeWithdrawn(ctx, run, links, nil, nil, true, result)
			if missing.Others > 0 && s.glossaryService != nil {
				s.trackTermWriters(ctx, writer, writer, false, false, nil, result)
			}
		})
		warnings = append(warnings, result.Warnings...)
	}

	warnings = append(warnings, awayWarnings(missing.PutAway, 0, 0)...)
	now := time.Now()
	missing.RemovedAt, missing.RemovingAt, missing.Removing = &now, nil, false
	run.Summary.Warnings = slices.DeleteFunc(run.Summary.Warnings, func(w string) bool { return slices.Contains(missing.Warnings, w) })
	run.Summary.Warnings = append(run.Summary.Warnings, warnings...)
	run.Summary.FoundNothing, missing.Warnings = false, nil
	run.Summary.AssetsDeleted += missing.Removed
	if err := s.repo.FinishRemoval(ctx, run); err != nil {
		missing.RemovedAt = nil
		return nil, err
	}
	log.Info().Str("run_id", run.RunID).Str("pipeline", run.PipelineName).Str("by", missing.RemovedBy).Int("kept", missing.Count).Int("assets_deleted", missing.Removed).Msg("Removed what a run did not find, as a person asked")
	return &RemoveMissingResponse{AssetsDeleted: missing.Removed, Missing: missing, Warnings: warnings}, nil
}

// signOfLife notes every now and then that a removal goes on while some of its work takes long.
func (s *service) signOfLife(ctx context.Context, runDBID string, missing *plugin.MissingAssets, work func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		defer fault.Caught(fault.About{"run_id": runDBID}, "Noting that a removal goes on failed")
		for {
			select {
			case <-done:
				return
			case <-time.After(20 * time.Second):
				if err := s.repo.NoteRemoval(ctx, runDBID, missing, true); err != nil {
					log.Warn().Err(err).Msg("Failed to note that a removal goes on")
				}
			}
		}
	}()
	work()
	close(done)
	<-stopped
}

// lookedAgain reports whether a later run has looked after all, or can't be kept from it any more. Runs wait for a removal, but not one on a server of an earlier release or once the connection that holds them up is lost.
func (s *service) lookedAgain(ctx context.Context, hold RemovalHold, run *plugin.Run) bool {
	again, err := hold.LookedAgain(ctx)
	if err != nil {
		log.Error().Err(err).Str("run_id", run.RunID).Msg("Stopped a removal, as later runs can't be held up any more")
	}
	return again || err != nil
}

// removeSome withdraws the pipeline from some assets, several at a time.
func (s *service) removeSome(ctx context.Context, run *plugin.Run, writer string, some []string, stale map[string]*plugin.RunCheckpoint, atOnce int) ([]*ProcessAssetsResponse, int) {
	parts := make([]map[string]*plugin.RunCheckpoint, atOnce)
	for i, m := range some {
		if parts[i%atOnce] == nil {
			parts[i%atOnce] = map[string]*plugin.RunCheckpoint{}
		}
		parts[i%atOnce][m] = stale[m]
	}
	out := make([]*ProcessAssetsResponse, atOnce)
	var away atomic.Int64
	var wg sync.WaitGroup
	for i, part := range parts {
		out[i] = &ProcessAssetsResponse{}
		if part != nil {
			wg.Go(func() {
				defer fault.Caught(fault.About{"run_id": run.RunID}, "Removing what a run did not find failed")
				n, _ := s.removeStale(ctx, run, run.RunID, writer, part, nil, nil, out[i])
				away.Add(int64(n))
			})
		}
	}
	wg.Wait()
	return out, int(away.Load())
}

// RemovalHold holds up the later runs of a pipeline, source and owner while what an earlier one kept is removed.
type RemovalHold interface {
	// LookedAgain reports whether a later run has completed or found one of the assets, and fails when the hold is lost.
	LookedAgain(ctx context.Context) (bool, error)
	Release()
}

type removalHold struct {
	tx    pgx.Tx
	run   string
	place chan struct{}
}

// removalsAtOnce is how many removals a server does at the same time. Each keeps a connection until it is done and needs others to get there, so with every connection held by one, none would ever end.
func removalsAtOnce(db *pgxpool.Pool) int {
	if db == nil {
		return 1
	}
	return max(1, min(4, int(db.Config().MaxConns)/4))
}

// removalLock is the lock that a removal holds and that runs look at. It goes with its connection, so a server that stops leaves nothing behind.
const removalLock = `hashtextextended(concat_ws(chr(10), 'marmot removes what a run did not find', $1::text, $2::text, $3::text), 0)`

// lookedAgain is true when a run, l, looked again after r. One that was cut short may have found some before.
const lookedAgain = `l.pipeline_name = r.pipeline_name AND l.source_name = r.source_name AND l.owner = r.owner AND l.id <> r.id
	AND (l.status = 'completed' AND (l.started_at > r.started_at OR l.completed_at > r.completed_at)
	  OR l.started_at > r.started_at AND EXISTS (
		SELECT 1 FROM run_entities f JOIN run_entities k ON k.run_id = r.id AND k.entity_type = f.entity_type AND k.entity_mrn = f.entity_mrn
		WHERE f.run_id = l.id AND f.entity_type = 'asset' AND f.status IN ('created', 'updated', 'unchanged') AND k.status IN ('kept', 'deleted')))`

func (r *PostgresRepository) HoldRuns(ctx context.Context, run *plugin.Run) (RemovalHold, error) {
	select {
	case r.removals <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	tx, err := r.db.Begin(context.WithoutCancel(ctx))
	if err != nil {
		<-r.removals
		return nil, fmt.Errorf("holding up runs: %w", err)
	}
	hold, got := &removalHold{tx, run.ID, r.removals}, false
	// A server that lost its network says no goodbye, and the runs would wait two hours until Postgres looks whether it is there.
	if _, err = tx.Exec(ctx, `SET LOCAL tcp_keepalives_idle = 30; SET LOCAL tcp_keepalives_interval = 10; SET LOCAL tcp_keepalives_count = 3`); err == nil {
		err = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(`+removalLock+`)`, run.PipelineName, run.SourceName, run.Owner).Scan(&got)
	}
	if err != nil || !got {
		hold.Release()
		if err != nil {
			err = fmt.Errorf("holding up runs: %w", err)
		}
		return nil, err
	}
	return hold, nil
}

func (h *removalHold) LookedAgain(ctx context.Context) (bool, error) {
	var again bool
	if err := h.tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs r JOIN runs l ON `+lookedAgain+` WHERE r.id = $1)`, h.run).Scan(&again); err != nil {
		return false, fmt.Errorf("looking for later runs: %w", err)
	}
	return again, nil
}

func (h *removalHold) Release() {
	_ = h.tx.Rollback(context.Background())
	<-h.place
}

func (r *PostgresRepository) RemovalGoesOn(ctx context.Context, run *plugin.Run) (bool, error) {
	var free bool
	if err := r.db.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock_shared(`+removalLock+`)`, run.PipelineName, run.SourceName, run.Owner).Scan(&free); err != nil {
		return false, fmt.Errorf("looking for a removal: %w", err)
	}
	return !free, nil
}

func (r *PostgresRepository) RecordKept(ctx context.Context, runDBID string, missing *plugin.MissingAssets, mrns, names []string) error {
	noted, err := json.Marshal(missing)
	if err != nil {
		return fmt.Errorf("marshaling what a run kept: %w", err)
	}
	_, err = r.db.Exec(ctx, `
		WITH noted AS (UPDATE runs SET summary = jsonb_build_object('missing', $2::jsonb) WHERE id = $1)
		INSERT INTO run_entities (id, run_id, entity_type, entity_mrn, entity_name, status, created_at)
		SELECT gen_random_uuid(), $1, 'asset', k.mrn, k.name, '`+StatusKept+`', now() FROM unnest($3::text[], $4::text[]) k(mrn, name)
		ON CONFLICT (run_id, entity_type, entity_mrn) DO UPDATE SET status = excluded.status, created_at = excluded.created_at`, runDBID, string(noted), mrns, names)
	if err != nil {
		return fmt.Errorf("recording what a run kept: %w", err)
	}
	return nil
}

func (r *PostgresRepository) KeptBefore(ctx context.Context, runIDs []string) (map[string]bool, error) {
	rows, err := r.db.Query(ctx, `
		SELECT e.entity_mrn, n->>'type' FROM runs r
		JOIN run_entities e ON e.run_id = r.id AND e.entity_type = 'asset' AND e.status = '`+StatusKept+`'
		CROSS JOIN LATERAL jsonb_array_elements(r.summary->'missing'->'none_of') n
		WHERE r.run_id = ANY($1) AND EXISTS (SELECT 1 FROM jsonb_array_elements_text(r.summary->'missing'->'warnings') w WHERE starts_with(w, $2))`, runIDs, foundNo)
	if err != nil {
		return nil, fmt.Errorf("reading what earlier runs kept: %w", err)
	}
	out := map[string]bool{}
	var m, noneOf string
	_, err = pgx.ForEachRow(rows, []any{&m, &noneOf}, func() error {
		if mrn.Asset(noneOf, "", "").Type == typeOf(m) {
			out[m] = true
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("reading what earlier runs kept: %w", err)
	}
	return out, nil
}

func (r *PostgresRepository) KeptAssets(ctx context.Context, runDBID string) ([]string, error) {
	kept, err := r.mrns(ctx, `SELECT entity_mrn FROM run_entities WHERE run_id = $1 AND entity_type = 'asset' AND status = '`+StatusKept+`' ORDER BY entity_mrn`, runDBID)
	if err != nil {
		return nil, fmt.Errorf("reading what a run kept: %w", err)
	}
	return kept, nil
}

func (r *PostgresRepository) NotRemoved(ctx context.Context, runDBID string, mrns []string) ([]string, error) {
	left, err := r.mrns(ctx, `SELECT m FROM unnest($2::text[]) m WHERE NOT EXISTS (SELECT 1 FROM run_checkpoints c WHERE c.run_id = $1 AND c.entity_type = 'asset' AND c.entity_mrn = m AND c.operation = 'deleted')`, runDBID, mrns)
	if err != nil {
		return nil, fmt.Errorf("reading what is left to remove: %w", err)
	}
	return left, nil
}

func (r *PostgresRepository) ForgetLinks(ctx context.Context, runDBID string, keys []string) error {
	if _, err := r.db.Exec(ctx, `UPDATE run_checkpoints SET operation = '`+StatusDeleted+`' WHERE run_id = $1 AND entity_type <> 'asset' AND entity_mrn = ANY($2)`, runDBID, keys); err != nil {
		return fmt.Errorf("forgetting the links of what was removed: %w", err)
	}
	return nil
}

func (r *PostgresRepository) mrns(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (r *PostgresRepository) SettledAsEmpty(ctx context.Context, run *plugin.Run) (*plugin.Run, error) {
	settled, err := r.scanSingleRun(ctx, `
		SELECT id, pipeline_name, source_name, run_id, status, started_at, completed_at, error_message, config, summary, created_by, owner
		FROM runs r WHERE pipeline_name = $1 AND source_name = $2 AND owner = $3 AND status = 'completed' AND summary->'missing' ? 'removed_at'
		  AND NOT EXISTS (SELECT 1 FROM runs l JOIN run_entities e ON e.run_id = l.id
			WHERE l.pipeline_name = r.pipeline_name AND l.source_name = r.source_name AND l.owner = r.owner AND l.started_at > r.started_at AND e.entity_type = 'asset' AND e.status = 'created')
		ORDER BY started_at DESC LIMIT 1`, run.PipelineName, run.SourceName, run.Owner)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return settled, err
}

func (r *PostgresRepository) ClaimMissing(ctx context.Context, runDBID, by string) (bool, error) {
	tag, err := r.db.Exec(ctx, `
		UPDATE runs r SET summary = jsonb_set(summary, '{missing}', summary->'missing' || jsonb_build_object('removed_by', $2::text, 'removing_at', $3::timestamptz))
		WHERE id = $1 AND status = 'completed' AND summary->'missing' IS NOT NULL AND NOT summary->'missing' ? 'removed_at'
		  AND NOT EXISTS (SELECT 1 FROM runs l WHERE l.pipeline_name = r.pipeline_name AND l.source_name = r.source_name AND l.owner = r.owner AND l.status = 'running')
		  AND NOT EXISTS (SELECT 1 FROM runs l WHERE `+lookedAgain+`)`, runDBID, by, time.Now())
	if err != nil {
		return false, fmt.Errorf("claiming what a run kept: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (r *PostgresRepository) NoteRemoval(ctx context.Context, runDBID string, missing *plugin.MissingAssets, going bool) error {
	var sign *time.Time
	if now := time.Now(); going {
		sign = &now
	}
	_, err := r.db.Exec(ctx, `UPDATE runs SET summary = jsonb_set(summary, '{missing}', summary->'missing' || jsonb_build_object('removed', $2::int, 'still_described', $3::int, 'put_away', $4::int, 'removing_at', $5::timestamptz)) WHERE id = $1`,
		runDBID, missing.Removed, missing.StillDescribed, missing.PutAway, sign)
	if err != nil {
		return fmt.Errorf("noting how far a removal is: %w", err)
	}
	return nil
}

func (r *PostgresRepository) FinishRemoval(ctx context.Context, run *plugin.Run) error {
	summary, err := json.Marshal(run.Summary)
	if err != nil {
		return fmt.Errorf("marshaling summary: %w", err)
	}
	_, err = r.db.Exec(ctx, `
		WITH ended AS (UPDATE runs SET summary = $2 WHERE id = $1)
		UPDATE ingestion_job_runs SET assets_deleted = assets_deleted + $3 WHERE plugin_run_id = $1`, run.ID, summary, run.Summary.Missing.Removed)
	if err != nil {
		return fmt.Errorf("finishing a removal: %w", err)
	}
	return nil
}
