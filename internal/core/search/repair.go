package search

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog/log"
)

// RepairInterval is how often a server looks whether the external index needs a reindex.
const RepairInterval = time.Minute

// maxRepairWait is the longest that a server waits after reindexes that failed one after another.
const maxRepairWait = time.Hour

// Repairer runs a reindex by itself when the external index may miss changes that search_unsent does not list, as when a server started while it did not answer, or when no reindex by this release has filled it yet, as after an upgrade or when it is new or was deleted. Run it on one server at a time.
type Repairer struct {
	indexer   SearchIndexer
	repo      IndexRepository
	reindexer *Reindexer
	// unmarkable is set when an index does not keep the mark of being filled, so that it is not filled again and again.
	unmarkable bool
	failures   int
	notBefore  time.Time
	now        func() time.Time
}

// NewRepairer creates a repairer that uses the reindexer administrators use too.
func NewRepairer(indexer SearchIndexer, repo IndexRepository, reindexer *Reindexer) *Repairer {
	return &Repairer{indexer: indexer, repo: repo, reindexer: reindexer, now: time.Now}
}

// Run looks once and reindexes if it has to. A reindex that fails is tried again, each time after a longer wait.
func (r *Repairer) Run(ctx context.Context) error {
	if r.now().Before(r.notBefore) {
		return nil
	}
	mark, err := r.repo.Missed(ctx)
	if err != nil {
		return err
	}
	if (mark == "" && r.unmarkable) || !r.indexer.Healthy(ctx) {
		return nil
	}
	if mark == "" {
		if current, err := r.indexer.Current(ctx); err != nil || current {
			return err
		}
		log.Info().Msg("The search index is new or was filled by an earlier release, reindexing")
	} else {
		log.Info().Msg("The search index may miss changes from before, reindexing")
	}

	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	if err := r.reindexer.RunOnce(ctx); errors.Is(err, ErrReindexInProgress) {
		return nil
	} else if err != nil {
		r.failures++
		r.notBefore = r.now().Add(min(RepairInterval<<min(r.failures, 10), maxRepairWait))
		return err
	}
	r.failures = 0
	current, err := r.indexer.Current(ctx)
	r.unmarkable = err == nil && !current
	if mark == "" {
		return nil
	}
	return r.repo.ClearMissed(ctx, mark)
}
