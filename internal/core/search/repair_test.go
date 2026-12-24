package search

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// heldIndexer is an index that can be out of reach and that remembers what it holds.
type heldIndexer struct {
	trackingIndexer
	held     []EntityRef
	down     bool
	current  bool
	readOnly bool
	bulks    int
	onBulk   func()
}

func (h *heldIndexer) Healthy(context.Context) bool          { return !h.down }
func (h *heldIndexer) Current(context.Context) (bool, error) { return h.current, nil }
func (h *heldIndexer) MarkCurrent(context.Context) error {
	h.current = !h.readOnly
	return nil
}

func (h *heldIndexer) BulkIndex(_ context.Context, docs []SearchDocument) error {
	h.bulks++
	if h.onBulk != nil {
		h.onBulk()
	}
	if h.down {
		return ErrIndexUnavailable
	}
	for _, d := range docs {
		if ref := (EntityRef{Type: d.Type, ID: d.EntityID}); !slices.Contains(h.held, ref) {
			h.held = append(h.held, ref)
		}
	}
	return nil
}

func (h *heldIndexer) Entities(_ context.Context, after *EntityRef, limit int) ([]EntityRef, error) {
	from := 0
	if after != nil {
		from = slices.Index(h.held, *after) + 1
	}
	return slices.Clone(h.held[from:min(from+limit, len(h.held))]), nil
}

func (h *heldIndexer) Delete(_ context.Context, kind, id string, _ int64) error {
	h.deleted = append(h.deleted, kind+":"+id)
	return nil
}

func TestAnIndexIsMendedByItselfOnce(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by, updated_at) VALUES
			('a1', 'orders', 'mrn://asset/table/pg/orders', 'table', '{pg}', '{}', '{}', '{}', 'test', now()),
			('a2', 'refunds', 'mrn://asset/table/pg/refunds', 'table', '{pg}', '{}', '{}', '{}', 'test', now())`)
	require.NoError(t, err)
	repo := NewPostgresRepository(db, quietRecorder{})
	index := &heldIndexer{held: []EntityRef{{"asset", "gone1"}, {"asset", "a1"}, {"asset", "gone2"}}}
	clock := time.Now()
	server := func() *Repairer {
		r := NewRepairer(index, repo, NewReindexer(index, repo, 2))
		r.now = func() time.Time { return clock }
		return r
	}
	one := server()
	run := func(r *Repairer) int {
		before := index.bulks
		require.NoError(t, r.Run(t.Context()))
		return index.bulks - before
	}

	assert.Equal(t, 1, run(one), "an index of an earlier release is filled")
	assert.Equal(t, []string{"asset:gone1", "asset:gone2"}, index.deleted, "what was deleted meanwhile goes")
	assert.Zero(t, run(one))
	assert.Zero(t, run(server()), "nor by another server")

	index.down = true
	require.NoError(t, repo.MarkMissed(t.Context()))
	require.NoError(t, repo.MarkMissed(t.Context()))
	assert.Zero(t, run(one), "not while the index does not answer")
	index.down = false
	assert.Equal(t, 1, run(server()), "any server, once for all that was missed")
	assert.Zero(t, run(one))

	require.NoError(t, repo.MarkMissed(t.Context()))
	index.onBulk = func() {
		index.onBulk = nil
		assert.NoError(t, repo.MarkMissed(t.Context()))
	}
	assert.Equal(t, 1, run(one))
	assert.Equal(t, 1, run(one), "a change missed during the reindex asks for another")
	assert.Zero(t, run(one))

	require.NoError(t, repo.MarkMissed(t.Context()))
	index.onBulk = func() { index.down = true }
	require.ErrorIs(t, one.Run(t.Context()), ErrIndexUnavailable, "the index goes away half way")
	index.down, index.onBulk = false, nil
	assert.Zero(t, run(one), "one that fails waits before the next")
	clock = clock.Add(2 * RepairInterval)
	assert.Equal(t, 1, run(one), "and is mended when it is back")
	assert.Zero(t, run(one))

	index.current = false
	assert.Equal(t, 1, run(one), "somebody deleted the index")
	index.current, index.readOnly = false, true
	assert.Equal(t, 1, run(one))
	assert.Zero(t, run(one), "an index that keeps no mark is filled once")
}

func TestAServerThatStartsWithoutTheIndexUsesItOnceItIsFilled(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := t.Context()
	repo := NewPostgresRepository(db, quietRecorder{})
	require.NoError(t, repo.MarkMissed(ctx))
	index := &mockIndexer{searchFunc: func(context.Context, Filter) ([]*Result, int, *Facets, error) {
		return []*Result{{Name: "index"}}, 1, nil, nil
	}}
	postgres := &mockPGService{searchFunc: func(context.Context, Filter) (*Response, error) {
		return &Response{Results: []*Result{{Name: "postgres"}}}, nil
	}}
	svc := NewExternalSearchServiceOnceFilled(index, postgres, time.Second, repo)
	answeredBy := func() string {
		found, err := svc.Search(ctx, Filter{Query: "orders"})
		require.NoError(t, err)
		return found.Results[0].Name
	}

	assert.Equal(t, "postgres", answeredBy())
	mark, err := repo.Missed(ctx)
	require.NoError(t, err)
	require.NoError(t, repo.MarkMissed(ctx))
	require.NoError(t, repo.ClearMissed(ctx, mark))
	assert.Equal(t, "postgres", answeredBy(), "a change was missed after that reindex began")

	require.NoError(t, NewRepairer(index, repo, NewReindexer(index, repo, 10)).Run(ctx))
	assert.Equal(t, "index", answeredBy())
	require.NoError(t, repo.MarkMissed(ctx))
	assert.Equal(t, "index", answeredBy(), "it stays with the index, as a server that started with it does")
}
