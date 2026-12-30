package tasks

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/knowledge"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A column that goes flags every fact about it at once, and an agent has no next page to find what stands behind them.
func TestHeldBackEntriesLeaveRoomForTheRestOfASearch(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) SELECT 'f' || i, 'orders fact ' || i, 'mrn://asset/fact/marmot/f' || i, 'Fact', '{Marmot}', '{}', 'test' FROM generate_series(1, 12) i;
		INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) VALUES ('t', 'monthly orders by shop', 'mrn://asset/table/postgresql/t', 'Table', '{PostgreSQL}', '{}', 'test');
		INSERT INTO knowledge_entries (asset_id, kind, status, review_reason) SELECT 'f' || i, 'fact', 'active', 'orders no longer has the column total.' FROM generate_series(1, 12) i`)
	require.NoError(t, err)
	alice := &user.User{ID: "6f1c1c1e-0000-4000-8000-000000000001", Username: "alice", Active: true}
	svc := NewService(Config{}, Deps{
		DB: db, Catalog: asset.NewService(asset.NewPostgresRepository(db, noMetrics{})), Knowledge: knowledge.NewService(knowledge.NewPostgresRepository(db)),
		Access: newFakeAccess(&fakeUsers{byID: map[string]*user.User{alice.ID: alice}}, &fakeAccounts{}, "assets:view"),
	})
	g := &governed{svc: svc, runAs: RunAs{Type: RunAsUser, ID: alice.ID, Name: "alice"}}
	page, err := g.SearchCatalog(t.Context(), agent.CatalogSearch{Query: "orders"})
	require.NoError(t, err)
	require.Len(t, page.Assets, 1, "of %d", page.Total)
	assert.Equal(t, "monthly orders by shop", page.Assets[0].Name)
}
