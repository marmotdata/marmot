package asset

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// Agents search with stubs included, to find what lineage only names.
func TestSearchThatIncludesStubsLeavesOutWhatNobodyConfirmed(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	repo := NewPostgresRepository(db, quietRecorder{})
	_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by, is_stub)
		VALUES ('s1', 'pence ledger', 'mrn://asset/table/pg/s1', 'Table', '{PostgreSQL}', '{}', 'test', TRUE),
		       ('f1', 'total is in pence', 'mrn://asset/fact/marmot/f1', 'Fact', '{Marmot}', '{}', 'test', TRUE)`)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO knowledge_entries (asset_id, kind, status, confirm_by) VALUES ('f1', 'fact', 'in_review', CURRENT_DATE)`)
	require.NoError(t, err)

	for name, f := range map[string]SearchFilter{"words": {Query: "pence"}, "everything": {}, "its type": {Types: []string{"Fact", "Table"}}} {
		f.IncludeStubs, f.Limit = true, 10
		got, total, _, err := repo.Search(ctx, f, true)
		require.NoError(t, err, name)
		require.Len(t, got, 1, name)
		assert.Equal(t, "s1", got[0].ID, name)
		assert.Equal(t, 1, total, name)
	}

	a, err := repo.Get(ctx, "f1")
	require.NoError(t, err)
	a.IsStub, a.Tags = false, []string{"finance"}
	require.NoError(t, repo.Update(ctx, a))
	assert.True(t, a.IsStub, "who hears of the change is told that it is still out of sight")
}

func TestAFactNobodyConfirmedIsNotMerged(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	_, err := db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by, is_stub)
		VALUES ('t1', 'orders', 'mrn://asset/table/pg/orders', 'Table', '{PostgreSQL}', '{}', 'test', FALSE),
		       ('f1', 'Suggested fact', 'mrn://asset/fact/marmot/f1', 'Fact', '{Marmot}', '{}', 'test', TRUE)`)
	require.NoError(t, err)
	_, err = db.Exec(ctx, `INSERT INTO knowledge_entries (asset_id, kind, status, confirm_by) VALUES ('f1', 'fact', 'in_review', CURRENT_DATE)`)
	require.NoError(t, err)

	_, err = svc.Merge(ctx, "f1", "t1")
	require.ErrorIs(t, err, ErrInvalidInput)
	_, err = svc.Merge(ctx, "t1", "f1")
	require.ErrorIs(t, err, ErrInvalidInput)
	left, err := svc.Get(ctx, "t1")
	require.NoError(t, err)
	assert.Equal(t, "orders", *left.Name)
}
