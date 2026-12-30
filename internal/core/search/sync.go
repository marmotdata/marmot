package search

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/marmotdata/marmot/internal/fault"
	"github.com/rs/zerolog/log"
)

// SearchObserver is notified when entities change.
type SearchObserver interface {
	OnEntityChanged(ctx context.Context, entityType, entityID string)
	OnEntityDeleted(ctx context.Context, entityType, entityID string)
}

// IndexSyncService sends an external search index what changed. Postgres lists each change in search_unsent, in the change's own transaction, so an index that takes no writes gets it later and so does one whose server was killed. It is a SearchObserver only so as not to wait for the next look at the list.
type IndexSyncService struct {
	indexer  SearchIndexer
	repo     IndexRepository
	stopWait time.Duration
	// checkEvery is how often it sees to it that changes are listed.
	checkEvery time.Duration
	// wake holds one token at most, as one look finds all that changed.
	wake chan struct{}

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// IndexRepository provides read access to the search_index table for syncing.
type IndexRepository interface {
	ScanSearchDocuments(ctx context.Context, afterType, afterID string, limit int) ([]SearchDocument, error)
	CountSearchDocuments(ctx context.Context) (int, error)
	// Version is the version of what is read from now on; see SearchDocument.
	Version(ctx context.Context) (int64, error)
	// WithoutDocument returns those of the entries that have no row in search_index.
	WithoutDocument(ctx context.Context, refs []EntityRef) ([]EntityRef, error)
	// MarkMissed remembers that the external index needs a reindex. Missed returns the mark of the last one, empty when there is none, and ClearMissed forgets it unless another came since.
	MarkMissed(ctx context.Context) error
	Missed(ctx context.Context) (string, error)
	ClearMissed(ctx context.Context, mark string) error
	// ListUnsent has changes listed for SendUnsent from now on, and marks that the index needs a reindex when they were not.
	ListUnsent(ctx context.Context, on bool) error
	// SendUnsent sends what changed since the index was last told, and returns how many changes that were.
	SendUnsent(ctx context.Context, limit int, send func(docs []SearchDocument, gone []EntityRef, version int64) error) (int, error)
}

const (
	// unsentEvery is how often the list is looked at without being woken, for changes that no observer hears of and those of a server that stopped.
	unsentEvery  = 5 * time.Second
	unsentAtOnce = 500
	// maxUnsentWait is the longest wait after an index that took nothing several times.
	maxUnsentWait = time.Minute
	sendTimeout   = time.Minute
	seeingFailed  = "Failed to see that changes are listed for the search index"
)

// NewIndexSyncService creates a new sync service.
func NewIndexSyncService(indexer SearchIndexer, repo IndexRepository) *IndexSyncService {
	return &IndexSyncService{indexer: indexer, repo: repo, stopWait: 5 * time.Second, checkEvery: unsentEvery, wake: make(chan struct{}, 1)}
}

// Start begins sending changes.
func (s *IndexSyncService) Start(ctx context.Context) {
	ctx, s.cancel = context.WithCancel(ctx) //nolint:gosec // G118: cancel is called in Stop()
	s.wg.Go(func() {
		wait, checked := unsentEvery, time.Now()
		for {
			next := time.NewTimer(wait)
			wake := s.wake
			if wait > unsentEvery {
				// An index that takes nothing is not asked again for each save
				wake = nil
			}
			select {
			case <-ctx.Done():
				next.Stop()
				return
			case <-wake:
				next.Stop()
			case <-next.C:
			}
			// A server that starts without the index in its config ends the list, also when others still use it
			if time.Since(checked) >= s.checkEvery {
				checked = time.Now()
				if err := fault.Try(nil, seeingFailed, func() error { return s.repo.ListUnsent(ctx, true) }); err != nil && ctx.Err() == nil {
					log.Warn().Err(err).Msg(seeingFailed)
				}
			}
			if err := fault.Try(nil, "Failed to send changes to the search index", func() error { return s.sendUnsent(ctx) }); err == nil {
				wait = unsentEvery
			} else if ctx.Err() == nil {
				wait = min(2*wait, maxUnsentWait)
				log.Warn().Err(err).Dur("again_in", wait).Msg("The search index did not take the latest changes, they are sent again")
			}
		}
	})
}

// sendUnsent sends the index all that changed, until it takes no more.
func (s *IndexSyncService) sendUnsent(ctx context.Context) error {
	for {
		sent, err := s.repo.SendUnsent(ctx, unsentAtOnce, func(docs []SearchDocument, gone []EntityRef, version int64) error {
			ctx, cancel := context.WithTimeout(ctx, sendTimeout)
			defer cancel()
			if err := s.index(ctx, docs); err != nil {
				return err
			}
			return taken(s.indexer.BulkDelete(ctx, gone, version))
		})
		if err != nil || sent < unsentAtOnce {
			return err
		}
	}
}

// index sends documents. One that breaks Marmot is found by halves and given up, so that it does not hold up the others.
func (s *IndexSyncService) index(ctx context.Context, docs []SearchDocument) error {
	err := fault.Try(nil, "Failed to send entries to the search index", func() error { return s.indexer.BulkIndex(ctx, docs) })
	if half := len(docs) / 2; half > 0 && errors.Is(err, fault.Err) {
		return errors.Join(s.index(ctx, docs[:half]), s.index(ctx, docs[half:]))
	}
	return taken(err)
}

// taken is an error only where sending the same again can help. A document that the index refuses is logged and given up.
func taken(err error) error {
	if err == nil || errors.Is(err, ErrIndexUnavailable) {
		return err
	}
	log.Warn().Err(err).Msg("The search index refused an entry")
	return nil
}

// Stop stops sending and waits for what is under way, but not for long. What is not sent stays on the list.
func (s *IndexSyncService) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(s.stopWait):
	}
}

// OnEntityChanged implements SearchObserver.
func (s *IndexSyncService) OnEntityChanged(context.Context, string, string) {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// OnEntityDeleted implements SearchObserver.
func (s *IndexSyncService) OnEntityDeleted(ctx context.Context, entityType, entityID string) {
	s.OnEntityChanged(ctx, entityType, entityID)
}

// SyncAsset is OnEntityChanged for an asset.
func (s *IndexSyncService) SyncAsset(ctx context.Context, assetID string) {
	s.OnEntityChanged(ctx, string(ResultTypeAsset), assetID)
}
