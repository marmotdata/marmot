package search

import (
	"context"
	"errors"
	"hash/fnv"
	"sync"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/fault"
)

// SearchObserver is notified when non-asset entities change.
type SearchObserver interface {
	OnEntityChanged(ctx context.Context, entityType, entityID string)
	OnEntityDeleted(ctx context.Context, entityType, entityID string)
}

// IndexSyncService keeps an external search index in sync with the
// search_index table. It implements SearchObserver for all entity types
// and is wired as an asset observer adapter in server.go.
type IndexSyncService struct {
	indexer SearchIndexer
	repo    IndexRepository
	// turns bounds how many entities are read and sent at once, since a pipeline can save thousands. An entity always has the same turn, so that its changes go one after another.
	turns    [syncsAtOnce]sync.Mutex
	stopWait time.Duration

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// IndexRepository provides read access to the search_index table for syncing.
type IndexRepository interface {
	GetSearchDocument(ctx context.Context, entityType, entityID string) (*SearchDocument, error)
	ScanSearchDocuments(ctx context.Context, afterType, afterID string, limit int) ([]SearchDocument, error)
	CountSearchDocuments(ctx context.Context) (int, error)
	// Version is the version of what is read from now on; see SearchDocument.
	Version(ctx context.Context) (int64, error)
	// WithoutDocument returns those of the entries that have no row in search_index.
	WithoutDocument(ctx context.Context, refs []EntityRef) ([]EntityRef, error)
	// MarkMissed remembers that the external index missed a change. Missed returns the mark of the last one, empty when there is none, and ClearMissed forgets it unless another came since.
	MarkMissed(ctx context.Context) error
	Missed(ctx context.Context) (string, error)
	ClearMissed(ctx context.Context, mark string) error
	// SendPartitions sends the documents of tables whose place as a partition changed, and returns how many there were.
	SendPartitions(ctx context.Context, limit int, send func([]SearchDocument) error) (int, error)
}

const syncsAtOnce = 8

// Lineage says what is a partition and is saved after the assets, so the index is told by looking for changes every partitionsEvery.
const (
	partitionsEvery  = 5 * time.Second
	partitionsAtOnce = 500
)

// NewIndexSyncService creates a new sync service.
func NewIndexSyncService(indexer SearchIndexer, repo IndexRepository) *IndexSyncService {
	return &IndexSyncService{
		indexer: indexer,
		repo:    repo,

		stopWait: 5 * time.Second,
	}
}

// Start begins processing sync events.
func (s *IndexSyncService) Start(ctx context.Context) {
	s.ctx, s.cancel = context.WithCancel(ctx) //nolint:gosec // G118: cancel is called in Stop()
	s.wg.Go(func() {
		tick := time.NewTicker(partitionsEvery)
		defer tick.Stop()
		for {
			select {
			case <-s.ctx.Done():
				return
			case <-tick.C:
				s.syncPartitions(s.ctx)
			}
		}
	})
}

// syncPartitions sends the index what became or ceased to be a partition. What it does not take for want of an answer is sent again the next time.
func (s *IndexSyncService) syncPartitions(ctx context.Context) {
	defer fault.Caught(nil, "Failed to send partitions to the search index")
	for {
		sent, err := s.repo.SendPartitions(ctx, partitionsAtOnce, func(docs []SearchDocument) error {
			err := s.indexer.BulkIndex(ctx, docs)
			if err != nil && !errors.Is(err, ErrIndexUnavailable) {
				log.Warn().Err(err).Msg("The search index refused a partition")
				return nil
			}
			return err
		})
		if err != nil && ctx.Err() == nil {
			log.Warn().Err(err).Msg("Failed to send partitions to the search index, trying again")
		}
		if err != nil || sent < partitionsAtOnce {
			return
		}
	}
}

// Stop stops processing sync events and waits for in-flight operations, but
// not for long: what an index that does not answer holds up is left to a
// reindex.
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
		s.missed()
	}
}

// missed remembers in Postgres that the index lacks a change, so that any
// server can mend it, also after a restart.
func (s *IndexSyncService) missed() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.repo.MarkMissed(ctx); err != nil {
		log.Error().Err(err).Msg("Failed to remember that the search index missed a change - it needs a reindex")
	}
}

// OnEntityChanged implements SearchObserver. It reads the entity from
// the search_index table and pushes it to the external index.
func (s *IndexSyncService) OnEntityChanged(ctx context.Context, entityType, entityID string) {
	s.syncEntity(ctx, entityType, entityID)
}

// OnEntityDeleted implements SearchObserver. It looks at search_index again
// rather than trust the order of events, so that a deletion and a save that
// cross leave the index as Postgres is.
func (s *IndexSyncService) OnEntityDeleted(ctx context.Context, entityType, entityID string) {
	s.syncEntity(ctx, entityType, entityID)
}

func (s *IndexSyncService) remove(ctx context.Context, entityType, entityID string, version int64) {
	if err := s.indexer.Delete(ctx, entityType, entityID, version); err != nil {
		log.Warn().Err(err).
			Str("type", entityType).
			Str("id", entityID).
			Msg("Failed to delete entity from search index")
		if errors.Is(err, ErrIndexUnavailable) {
			s.missed()
		}
	}
}

// SyncAsset syncs an asset by ID. Called by the adapter in server.go.
func (s *IndexSyncService) SyncAsset(ctx context.Context, assetID string) {
	s.syncEntity(ctx, string(ResultTypeAsset), assetID)
}

// DeleteAsset deletes an asset from the index.
func (s *IndexSyncService) DeleteAsset(ctx context.Context, assetID string) {
	s.OnEntityDeleted(ctx, string(ResultTypeAsset), assetID)
}

// inBackground runs one piece of work when it is its turn, apart from the
// request that asked for it: neither a cancelled request nor an index that
// does not answer holds up the other.
func (s *IndexSyncService) inBackground(entityType, entityID string, work func(ctx context.Context)) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(entityType + ":" + entityID))
	turn := &s.turns[h.Sum32()%syncsAtOnce]

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		turn.Lock()
		defer turn.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		defer fault.Caught(fault.About{"type": entityType, "id": entityID}, "Failed to sync entity to search index", s.missed)
		work(ctx)
	}()
}

// syncEntity reads the entity from search_index and pushes it to ES.
func (s *IndexSyncService) syncEntity(_ context.Context, entityType, entityID string) {
	s.inBackground(entityType, entityID, func(ctx context.Context) {
		// Before the document is read, so that one saved in between counts as newer than a deletion
		version, err := s.repo.Version(ctx)
		var doc *SearchDocument
		if err == nil {
			doc, err = s.repo.GetSearchDocument(ctx, entityType, entityID)
		}
		if err != nil {
			log.Warn().Err(err).
				Str("type", entityType).
				Str("id", entityID).
				Msg("Failed to read entity from search_index for sync")
			s.missed()
			return
		}
		if doc == nil {
			// Entity not in search_index (might have been deleted), remove from ES
			s.remove(ctx, entityType, entityID, version)
			return
		}

		if err := s.indexer.Index(ctx, *doc); err != nil {
			log.Warn().Err(err).
				Str("type", entityType).
				Str("id", entityID).
				Msg("Failed to index entity to search index")
			if errors.Is(err, ErrIndexUnavailable) {
				s.missed()
			}
		}
	})
}
