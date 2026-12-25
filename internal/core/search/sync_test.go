package search

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

type trackingIndexer struct {
	mu       sync.Mutex
	indexed  []SearchDocument
	deleted  []string // "type:id"
	searchFn func(ctx context.Context, filter Filter) ([]*Result, int, *Facets, error)
}

func (t *trackingIndexer) BulkIndex(ctx context.Context, docs []SearchDocument) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.indexed = append(t.indexed, docs...)
	return nil
}

func (t *trackingIndexer) BulkDelete(_ context.Context, refs []EntityRef, _ int64) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, ref := range refs {
		t.deleted = append(t.deleted, ref.Type+":"+ref.ID)
	}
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
func (m *missedMarks) ListUnsent(context.Context, bool) error    { return nil }
func (m *missedMarks) SendUnsent(context.Context, int, func([]SearchDocument, []EntityRef, int64) error) (int, error) {
	return 0, nil
}

// unsent lists what waits to be sent, as type:id.
func unsent(t *testing.T, db *pgxpool.Pool) []string {
	t.Helper()
	list := []string{}
	require.NoError(t, db.QueryRow(t.Context(), `SELECT COALESCE(array_agg(DISTINCT type || ':' || entity_id), '{}') FROM search_unsent`).Scan(&list))
	return list
}

// listedDB is a database whose changes are listed for an index, with one table that the index knows.
func listedDB(t *testing.T) (*pgxpool.Pool, *PostgresRepository, func(string, ...any)) {
	t.Helper()
	db := pgtest.TempDB(t)
	repo := NewPostgresRepository(db, quietRecorder{})
	require.NoError(t, repo.ListUnsent(t.Context(), true))
	exec := func(q string, args ...any) {
		t.Helper()
		_, err := db.Exec(t.Context(), q, args...)
		require.NoError(t, err)
	}
	exec(oneTable, "orders")
	sendAll(t, repo, nil)
	return db, repo, exec
}

const oneTable = `INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by) VALUES ($1::text, $1::text, 'mrn://asset/table/postgresql/shop.' || $1::text, 'Table', '{PostgreSQL}', '{}', '{}', '{}', 'test')`

func sendAll(t *testing.T, repo *PostgresRepository, fail error) (docs []SearchDocument, gone []EntityRef) {
	t.Helper()
	_, err := repo.SendUnsent(t.Context(), 1000, func(d []SearchDocument, g []EntityRef, _ int64) error {
		docs, gone = d, g
		return fail
	})
	require.ErrorIs(t, err, fail)
	return docs, gone
}

func TestEachChangeThatAnIndexHoldsIsListed(t *testing.T) {
	db, repo, exec := listedDB(t)
	for _, c := range []struct {
		what, sql string
		want      []string
	}{
		{"a pipeline that finds nothing new", `UPDATE assets SET updated_at = now() + interval '1 hour', last_sync_at = now()`, []string{}},
		{"a tag", `UPDATE assets SET tags = '{pii}' WHERE id = 'orders'`, []string{"asset:orders"}},
		{"metadata", `UPDATE assets SET metadata = '{"rows": 3}' WHERE id = 'orders'`, []string{"asset:orders"}},
		{"a provider", `UPDATE assets SET providers = '{PostgreSQL,Airflow}' WHERE id = 'orders'`, []string{"asset:orders"}},
		{"a column", `UPDATE assets SET schema = '{"columns": "[{\"name\": \"iban\"}]"}' WHERE id = 'orders'`, []string{"asset:orders"}},
		{"words on a column", `INSERT INTO asset_field_annotations (asset_id, field_path, description) VALUES ('orders', 'iban', 'Where the money goes')`, []string{"asset:orders"}},
		{"a page", `INSERT INTO doc_pages (entity_type, entity_id, title, content, position) VALUES ('asset', 'mrn://asset/table/postgresql/shop.orders', 'Runbook', 'Who to call', 0)`, []string{"asset:orders"}},
		{"a team", `INSERT INTO teams (id, name) VALUES ('11111111-1111-4111-8111-111111111111', 'Finance')`, []string{"team:11111111-1111-4111-8111-111111111111"}},
		{"who is in a team", `UPDATE teams SET updated_at = now() + interval '1 hour'`, []string{"team:11111111-1111-4111-8111-111111111111"}},
		{"many at once", `INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by) SELECT 'n' || i, 'n' || i, 'mrn://asset/table/postgresql/shop.n' || i, 'Table', '{}', '{}', '{}', '{}', 'test' FROM generate_series(1, 3) i`, []string{"asset:n1", "asset:n2", "asset:n3"}},
		{"a deletion", `DELETE FROM assets WHERE id = 'n1'`, []string{"asset:n1"}},
	} {
		exec(c.sql)
		assert.Equal(t, c.want, unsent(t, db), c.what)
		sendAll(t, repo, nil)
		assert.Empty(t, unsent(t, db), c.what)
	}
}

func TestAChangeStaysListedUntilTheIndexHasIt(t *testing.T) {
	db, repo, exec := listedDB(t)
	exec(oneTable, "refunds")
	exec(`DELETE FROM assets WHERE id = 'orders'`)
	for range 2 {
		docs, gone := sendAll(t, repo, ErrIndexUnavailable)
		require.Len(t, docs, 1)
		assert.Equal(t, "refunds", docs[0].Name)
		assert.Equal(t, []EntityRef{{Type: "asset", ID: "orders"}}, gone)
	}

	// It changes again while the index takes it
	_, err := repo.SendUnsent(t.Context(), 10, func([]SearchDocument, []EntityRef, int64) error {
		exec(`UPDATE assets SET tags = '{late}' WHERE id = 'refunds'`)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"asset:refunds"}, unsent(t, db))
	docs, _ := sendAll(t, repo, nil)
	assert.Equal(t, []string{"late"}, docs[0].Tags)
}

func TestAChangeThatIsUndoneIsNotListedAndOneUnderWayHoldsUpNothing(t *testing.T) {
	db, repo, exec := listedDB(t)
	exec(oneTable, "refunds")
	tx, err := db.Begin(t.Context())
	require.NoError(t, err)
	_, err = tx.Exec(t.Context(), `UPDATE assets SET tags = '{maybe}' WHERE id = 'refunds'`)
	require.NoError(t, err)
	_, err = tx.Exec(t.Context(), oneTable, "never")
	require.NoError(t, err)

	docs, _ := sendAll(t, repo, nil)
	require.Len(t, docs, 1)
	assert.Empty(t, docs[0].Tags)
	assert.Empty(t, unsent(t, db))
	require.NoError(t, tx.Rollback(t.Context()))
	assert.Empty(t, unsent(t, db))
}

func TestListingAChangeWaitsForNoOne(t *testing.T) {
	db, repo, exec := listedDB(t)
	exec(oneTable, "refunds")
	// Two transactions change the same two in opposite order, which deadlocks wherever a listed entry is locked
	first, err := db.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = first.Rollback(context.Background()) }()
	_, err = first.Exec(t.Context(), `INSERT INTO asset_partitions (asset_id, tables) VALUES ('orders', '{t}'), ('refunds', '{t}')`)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for _, id := range []string{"refunds", "orders"} {
		_, err = db.Exec(ctx, `UPDATE assets SET tags = '{b}' WHERE id = $1`, id)
		require.NoError(t, err)
	}
	require.NoError(t, first.Commit(t.Context()))
	docs, _ := sendAll(t, repo, nil)
	assert.Len(t, docs, 2)
}

func TestAListThatWaitsHoldsEachEntryOnce(t *testing.T) {
	db, repo, exec := listedDB(t)
	for i := range 5 {
		exec(`UPDATE assets SET tags = ARRAY['t' || $1::int] WHERE id = 'orders'`, i)
	}
	sendAll(t, repo, ErrIndexUnavailable)
	var n int
	require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM search_unsent`).Scan(&n))
	assert.Equal(t, 1, n)
	docs, _ := sendAll(t, repo, nil)
	require.Len(t, docs, 1)
	assert.Equal(t, []string{"t4"}, docs[0].Tags)
}

func TestNothingIsListedWithoutAnIndex(t *testing.T) {
	db := pgtest.TempDB(t)
	repo := NewPostgresRepository(db, quietRecorder{})
	_, err := db.Exec(t.Context(), oneTable, "orders")
	require.NoError(t, err)
	assert.Empty(t, unsent(t, db))
	require.NoError(t, repo.ListUnsent(t.Context(), false))

	require.NoError(t, repo.ListUnsent(t.Context(), true))
	first, err := repo.Missed(t.Context())
	require.NoError(t, err)
	assert.NotEmpty(t, first, "orders is not on the list, so the index needs a reindex")
	require.NoError(t, repo.ClearMissed(t.Context(), first))
	require.NoError(t, repo.ListUnsent(t.Context(), true))
	again, err := repo.Missed(t.Context())
	require.NoError(t, err)
	assert.Empty(t, again, "a restart needs none")

	_, err = db.Exec(t.Context(), oneTable, "refunds")
	require.NoError(t, err)
	assert.Equal(t, []string{"asset:refunds"}, unsent(t, db))
	require.NoError(t, repo.ListUnsent(t.Context(), false))
	_, err = db.Exec(t.Context(), oneTable, "invoices")
	require.NoError(t, err)
	assert.Empty(t, unsent(t, db))
}

// listRepo is a list of deletions to send.
type listRepo struct {
	IndexRepository
	mu     sync.Mutex
	gone   []EntityRef
	checks atomic.Int32
}

func (r *listRepo) ListUnsent(context.Context, bool) error {
	r.checks.Add(1)
	return nil
}

func (r *listRepo) add(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for range n {
		r.gone = append(r.gone, EntityRef{Type: "asset", ID: fmt.Sprint(len(r.gone))})
	}
}

func (r *listRepo) left() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.gone)
}

func (r *listRepo) SendUnsent(_ context.Context, limit int, send func([]SearchDocument, []EntityRef, int64) error) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := min(limit, len(r.gone))
	if err := send(nil, r.gone[:n], 1); err != nil {
		return 0, err
	}
	r.gone = r.gone[n:]
	return n, nil
}

// failingIndexer fails deletions in one way.
type failingIndexer struct {
	trackingIndexer
	err error
}

func (f *failingIndexer) BulkDelete(context.Context, []EntityRef, int64) error { return f.err }

func TestAWakeSendsAllThatWaits(t *testing.T) {
	indexer, repo := &trackingIndexer{}, &listRepo{}
	svc := NewIndexSyncService(indexer, repo)
	svc.Start(t.Context())
	defer svc.Stop()
	repo.add(2*unsentAtOnce + 1)
	for range 100 {
		// Never waits, however often it is called
		svc.OnEntityDeleted(t.Context(), "asset", "1")
	}
	assert.Eventually(t, func() bool { return repo.left() == 0 }, unsentEvery/2, 5*time.Millisecond)
}

func TestAServerThatIsNeverIdleStillSeesThatChangesAreListed(t *testing.T) {
	repo := &listRepo{}
	svc := NewIndexSyncService(&trackingIndexer{}, repo)
	svc.checkEvery = 10 * time.Millisecond
	svc.Start(t.Context())
	defer svc.Stop()
	assert.Eventually(t, func() bool {
		svc.OnEntityChanged(t.Context(), "asset", "1")
		return repo.checks.Load() > 2
	}, unsentEvery/2, time.Millisecond)
}

func TestOnlyWhatAnIndexRefusesIsGivenUp(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		left int
	}{
		"no answer":              {fmt.Errorf("indexing: %w", ErrIndexUnavailable), 3},
		"a document it refuses":  {errors.New("mapping conflict"), 0},
		"a write that went well": {nil, 0},
	} {
		repo := &listRepo{}
		repo.add(3)
		err := NewIndexSyncService(&failingIndexer{err: tc.err}, repo).sendUnsent(t.Context())
		assert.Equal(t, tc.left > 0, err != nil, name)
		assert.Equal(t, tc.left, repo.left(), name)
	}
}

// hangingIndexer does not answer until it is let go.
type hangingIndexer struct {
	trackingIndexer
	asked, letGo chan struct{}
}

func (h *hangingIndexer) BulkDelete(context.Context, []EntityRef, int64) error {
	h.asked <- struct{}{}
	<-h.letGo
	return ErrIndexUnavailable
}

func TestStoppingDoesNotWaitForAnIndexThatHangs(t *testing.T) {
	indexer, repo := &hangingIndexer{asked: make(chan struct{}, 1), letGo: make(chan struct{})}, &listRepo{}
	defer close(indexer.letGo)
	repo.add(1)
	svc := NewIndexSyncService(indexer, repo)
	svc.stopWait = 10 * time.Millisecond
	svc.Start(t.Context())
	svc.OnEntityChanged(t.Context(), "asset", "1")
	<-indexer.asked
	svc.Stop()
}

// brokenIndexer breaks on one document.
type brokenIndexer struct{ trackingIndexer }

func (b *brokenIndexer) BulkIndex(ctx context.Context, docs []SearchDocument) error {
	for _, d := range docs {
		if d.EntityID == "3" {
			panic("orders_2026")
		}
	}
	return b.trackingIndexer.BulkIndex(ctx, docs)
}

func TestADocumentThatPanicsIsTheOnlyOneNotSent(t *testing.T) {
	docs := make([]SearchDocument, 7)
	for i := range docs {
		docs[i].EntityID = fmt.Sprint(i)
	}
	indexer := &brokenIndexer{}
	require.NoError(t, NewIndexSyncService(indexer, &listRepo{}).index(t.Context(), docs))
	assert.Len(t, indexer.indexed, 6)
}

type brokenList struct {
	listRepo
	asked atomic.Int32
}

func (r *brokenList) SendUnsent(context.Context, int, func([]SearchDocument, []EntityRef, int64) error) (int, error) {
	r.asked.Add(1)
	panic("orders_2026")
}

func TestAListThatPanicsLeavesTheNextRoundToCome(t *testing.T) {
	repo := &brokenList{}
	svc := NewIndexSyncService(&trackingIndexer{}, repo)
	svc.Start(t.Context())
	svc.OnEntityChanged(t.Context(), "asset", "1")
	assert.Eventually(t, func() bool { return repo.asked.Load() == 1 }, unsentEvery/2, time.Millisecond)
	svc.Stop()
}
