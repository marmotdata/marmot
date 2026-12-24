package search

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog/log"
)

// RepairInterval is how often a server looks whether the external index needs a reindex.
const RepairInterval = time.Minute

// Repairer runs a reindex by itself when the external index missed a change while it did not answer, or when no reindex by this release has filled it yet, as after an upgrade or when it is new. Run it on one server at a time.
type Repairer struct {
	indexer   SearchIndexer
	repo      IndexRepository
	reindexer *Reindexer
	// filled is set once this server knows the index is not from before, so that it asks only once.
	filled bool
}

// NewRepairer creates a repairer that uses the reindexer administrators use too.
func NewRepairer(indexer SearchIndexer, repo IndexRepository, reindexer *Reindexer) *Repairer {
	return &Repairer{indexer: indexer, repo: repo, reindexer: reindexer}
}

// Run looks once and reindexes if it has to. What fails is tried again the next time.
func (r *Repairer) Run(ctx context.Context) error {
	mark, err := r.repo.Missed(ctx)
	if err != nil {
		return err
	}
	if mark == "" && r.filled {
		return nil
	}
	if !r.indexer.Healthy(ctx) {
		return nil
	}
	if mark == "" {
		if r.filled, err = r.indexer.Current(ctx); err != nil || r.filled {
			return err
		}
		log.Info().Msg("The search index was not filled by this release, reindexing")
	} else {
		log.Info().Msg("The search index answers again after it missed changes, reindexing")
	}

	ctx, cancel := context.WithTimeout(ctx, time.Hour)
	defer cancel()
	if err := r.reindexer.RunOnce(ctx); errors.Is(err, ErrReindexInProgress) {
		return nil
	} else if err != nil {
		return err
	}
	r.filled = true
	if mark == "" {
		return nil
	}
	return r.repo.ClearMissed(ctx, mark)
}
