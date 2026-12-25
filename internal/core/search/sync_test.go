package search

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type trackingIndexer struct {
	mu       sync.Mutex
	indexed  []SearchDocument
	deleted  []string // "type:id"
	searchFn func(ctx context.Context, filter Filter) ([]*Result, int, *Facets, error)
}

func (t *trackingIndexer) Index(ctx context.Context, doc SearchDocument) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.indexed = append(t.indexed, doc)
	return nil
}

func (t *trackingIndexer) BulkIndex(ctx context.Context, docs []SearchDocument) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.indexed = append(t.indexed, docs...)
	return nil
}

func (t *trackingIndexer) Delete(ctx context.Context, entityType, entityID string, version int64) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.deleted = append(t.deleted, entityType+":"+entityID)
	return nil
}

func (t *trackingIndexer) Search(ctx context.Context, filter Filter) ([]*Result, int, *Facets, error) {
	if t.searchFn != nil {
		return t.searchFn(ctx, filter)
	}
	return nil, 0, nil, nil
}

func (t *trackingIndexer) Entities(context.Context, *EntityRef, int) ([]EntityRef, error) {
	return nil, nil
}
func (t *trackingIndexer) Current(context.Context) (bool, error) { return true, nil }
func (t *trackingIndexer) MarkCurrent(context.Context) error     { return nil }
func (t *trackingIndexer) Healthy(ctx context.Context) bool      { return true }
func (t *trackingIndexer) CreateIndex(ctx context.Context) error { return nil }
func (t *trackingIndexer) Close() error                          { return nil }

// missedMarks stands in for the mark that Postgres keeps.
type missedMarks struct{ made atomic.Int32 }

func (m *missedMarks) WithoutDocument(context.Context, []EntityRef) ([]EntityRef, error) {
	return nil, nil
}
func (m *missedMarks) Version(context.Context) (int64, error) { return 1, nil }
func (m *missedMarks) MarkMissed(context.Context) error {
	m.made.Add(1)
	return nil
}
func (m *missedMarks) Missed(context.Context) (string, error)    { return "", nil }
func (m *missedMarks) ClearMissed(context.Context, string) error { return nil }
func (m *missedMarks) SendPartitions(context.Context, int, func([]SearchDocument) error) (int, error) {
	return 0, nil
}

type mockIndexRepo struct {
	missedMarks
	docs map[string]*SearchDocument // "type:id" -> doc
}

func (r *mockIndexRepo) GetSearchDocument(ctx context.Context, entityType, entityID string) (*SearchDocument, error) {
	doc, ok := r.docs[entityType+":"+entityID]
	if !ok {
		return nil, nil
	}
	return doc, nil
}

func (r *mockIndexRepo) ScanSearchDocuments(ctx context.Context, afterType, afterID string, limit int) ([]SearchDocument, error) {
	return nil, nil
}

func (r *mockIndexRepo) CountSearchDocuments(ctx context.Context) (int, error) {
	return len(r.docs), nil
}

func TestIndexSyncService_OnEntityChanged(t *testing.T) {
	now := time.Now()
	indexer := &trackingIndexer{}
	repo := &mockIndexRepo{
		docs: map[string]*SearchDocument{
			"glossary:term-1": {
				Type:      "glossary",
				EntityID:  "term-1",
				Name:      "Test Term",
				URLPath:   "/glossary/term-1",
				UpdatedAt: now,
			},
		},
	}

	svc := NewIndexSyncService(indexer, repo)
	svc.Start(context.Background())

	svc.OnEntityChanged(context.Background(), "glossary", "term-1")

	// Wait for async goroutine
	svc.Stop()

	indexer.mu.Lock()
	defer indexer.mu.Unlock()

	if len(indexer.indexed) != 1 {
		t.Fatalf("expected 1 indexed doc, got %d", len(indexer.indexed))
	}
	if indexer.indexed[0].EntityID != "term-1" {
		t.Errorf("expected entity_id=term-1, got %s", indexer.indexed[0].EntityID)
	}
}

func TestIndexSyncService_OnEntityDeleted(t *testing.T) {
	indexer := &trackingIndexer{}
	repo := &mockIndexRepo{docs: map[string]*SearchDocument{}}

	svc := NewIndexSyncService(indexer, repo)
	svc.Start(context.Background())

	svc.OnEntityDeleted(context.Background(), "team", "team-1")
	svc.Stop()

	indexer.mu.Lock()
	defer indexer.mu.Unlock()

	if len(indexer.deleted) != 1 {
		t.Fatalf("expected 1 deleted entry, got %d", len(indexer.deleted))
	}
	if indexer.deleted[0] != "team:team-1" {
		t.Errorf("expected deleted team:team-1, got %s", indexer.deleted[0])
	}
}

func TestIndexSyncService_OnEntityChanged_NotFound(t *testing.T) {
	indexer := &trackingIndexer{}
	repo := &mockIndexRepo{docs: map[string]*SearchDocument{}}

	svc := NewIndexSyncService(indexer, repo)
	svc.Start(context.Background())

	// Entity not in search_index should trigger a delete
	svc.OnEntityChanged(context.Background(), "glossary", "nonexistent")

	svc.Stop()

	indexer.mu.Lock()
	defer indexer.mu.Unlock()

	if len(indexer.indexed) != 0 {
		t.Errorf("expected 0 indexed docs, got %d", len(indexer.indexed))
	}
	if len(indexer.deleted) != 1 {
		t.Fatalf("expected 1 deleted entry for missing doc, got %d", len(indexer.deleted))
	}
}

func TestIndexSyncService_SyncAsset(t *testing.T) {
	now := time.Now()
	indexer := &trackingIndexer{}
	repo := &mockIndexRepo{
		docs: map[string]*SearchDocument{
			"asset:asset-1": {
				Type:      "asset",
				EntityID:  "asset-1",
				Name:      "My Table",
				URLPath:   "/discover/my-table",
				UpdatedAt: now,
			},
		},
	}

	svc := NewIndexSyncService(indexer, repo)
	svc.Start(context.Background())

	svc.SyncAsset(context.Background(), "asset-1")

	svc.Stop()

	indexer.mu.Lock()
	defer indexer.mu.Unlock()

	if len(indexer.indexed) != 1 {
		t.Fatalf("expected 1 indexed doc, got %d", len(indexer.indexed))
	}
	if indexer.indexed[0].Type != "asset" {
		t.Errorf("expected type=asset, got %s", indexer.indexed[0].Type)
	}
}

func TestIndexSyncService_DeleteAsset(t *testing.T) {
	indexer := &trackingIndexer{}
	repo := &mockIndexRepo{docs: map[string]*SearchDocument{}}

	svc := NewIndexSyncService(indexer, repo)
	svc.Start(context.Background())

	svc.DeleteAsset(context.Background(), "asset-1")
	svc.Stop()

	indexer.mu.Lock()
	defer indexer.mu.Unlock()

	if len(indexer.deleted) != 1 {
		t.Fatalf("expected 1 deleted entry, got %d", len(indexer.deleted))
	}
	if indexer.deleted[0] != "asset:asset-1" {
		t.Errorf("expected deleted asset:asset-1, got %s", indexer.deleted[0])
	}
}

// blockedIndexer does not answer until it is let go, and counts how many calls wait.
type blockedIndexer struct {
	trackingIndexer
	waiting chan struct{}
	letGo   chan struct{}
}

func (b *blockedIndexer) Delete(ctx context.Context, entityType, entityID string, version int64) error {
	b.waiting <- struct{}{}
	<-b.letGo
	return b.trackingIndexer.Delete(ctx, entityType, entityID, version)
}

func TestAnIndexThatDoesNotAnswerHoldsUpNoSave(t *testing.T) {
	const deletions = 5 * syncsAtOnce
	indexer := &blockedIndexer{waiting: make(chan struct{}, 2*deletions), letGo: make(chan struct{})}
	svc := NewIndexSyncService(indexer, &mockIndexRepo{})
	for i := range deletions {
		// These would never return if they waited
		svc.OnEntityDeleted(context.Background(), "asset", "same")
		svc.OnEntityDeleted(context.Background(), "asset", fmt.Sprint(i))
	}
	<-indexer.waiting
	time.Sleep(50 * time.Millisecond)
	if more := len(indexer.waiting) + 1; more > syncsAtOnce {
		t.Errorf("%d at once, more than %d", more, syncsAtOnce)
	}
	close(indexer.letGo)
	svc.Stop()
	if len(indexer.deleted) != 2*deletions {
		t.Errorf("expected %d deletions in the end, got %d", 2*deletions, len(indexer.deleted))
	}
}

// lateIndexer lets a deletion overtake a save that has read its entity and not yet sent it.
type lateIndexer struct {
	trackingIndexer
	sending chan struct{}
	goOn    chan struct{}
}

func (l *lateIndexer) Index(ctx context.Context, doc SearchDocument) error {
	l.sending <- struct{}{}
	<-l.goOn
	return l.trackingIndexer.Index(ctx, doc)
}

func (l *lateIndexer) Delete(context.Context, string, string, int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.indexed = nil
	return nil
}

func TestADeletionRightAfterASaveWins(t *testing.T) {
	indexer := &lateIndexer{sending: make(chan struct{}), goOn: make(chan struct{})}
	repo := &mockIndexRepo{docs: map[string]*SearchDocument{"asset:a": {Type: "asset", EntityID: "a"}}}
	svc := NewIndexSyncService(indexer, repo)
	svc.OnEntityChanged(context.Background(), "asset", "a")
	<-indexer.sending
	delete(repo.docs, "asset:a")
	svc.OnEntityDeleted(context.Background(), "asset", "a")
	time.Sleep(20 * time.Millisecond)
	close(indexer.goOn)
	svc.Stop()
	if len(indexer.indexed) != 0 {
		t.Error("the late save put the deleted asset back")
	}
}

// failingIndexer fails every write in one way.
type failingIndexer struct {
	trackingIndexer
	err error
}

func (f *failingIndexer) Index(context.Context, SearchDocument) error         { return f.err }
func (f *failingIndexer) Delete(context.Context, string, string, int64) error { return f.err }

func TestOnlyAChangeTheIndexMissedIsRemembered(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int32
	}{
		"no answer":              {fmt.Errorf("indexing: %w", ErrIndexUnavailable), 2},
		"a document it refuses":  {errors.New("mapping conflict"), 0},
		"a write that went well": {nil, 0},
	} {
		repo := &mockIndexRepo{docs: map[string]*SearchDocument{"asset:a": {Type: "asset", EntityID: "a"}}}
		svc := NewIndexSyncService(&failingIndexer{err: tc.err}, repo)
		svc.OnEntityChanged(context.Background(), "asset", "a")
		svc.OnEntityDeleted(context.Background(), "asset", "b")
		svc.Stop()
		if got := repo.made.Load(); got != tc.want {
			t.Errorf("%s: %d marks, want %d", name, got, tc.want)
		}
	}
}

func TestStoppingLeavesWhatHangsToAReindex(t *testing.T) {
	indexer := &blockedIndexer{waiting: make(chan struct{}, 1), letGo: make(chan struct{})}
	defer close(indexer.letGo)
	repo := &mockIndexRepo{}
	svc := NewIndexSyncService(indexer, repo)
	svc.stopWait = 10 * time.Millisecond
	svc.OnEntityDeleted(context.Background(), "asset", "a")
	<-indexer.waiting
	svc.Stop()
	if repo.made.Load() != 1 {
		t.Error("the deletion that still hangs was not remembered")
	}
}

type brokenPartitions struct{ mockIndexRepo }

func (*brokenPartitions) SendPartitions(context.Context, int, func([]SearchDocument) error) (int, error) {
	panic("orders_2026")
}

func TestSendingPartitionsThatPanicsLeavesTheNextRoundToCome(t *testing.T) {
	NewIndexSyncService(&trackingIndexer{}, &brokenPartitions{}).syncPartitions(t.Context())
}
