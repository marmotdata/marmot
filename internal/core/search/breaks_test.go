package search

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// breaksOn breaks at a statement that holds its words.
type breaksOn string

func (words breaksOn) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, string(words)) {
		panic("the row of Ada")
	}
	return ctx
}

func (breaksOn) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func breakingRepository(t *testing.T, words breaksOn) *PostgresRepository {
	t.Helper()
	cfg := pgtest.TempDB(t).Config()
	cfg.ConnConfig.Tracer = words
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	return NewPostgresRepository(pool, quietRecorder{})
}

func TestCountingPartitionsThatPanicsLeavesTheResults(t *testing.T) {
	repo := breakingRepository(t, "FROM asset_partitions WHERE tables")
	_, err := repo.db.Exec(t.Context(), `WITH a AS (INSERT INTO assets (id, name, type, mrn, created_by) VALUES ('orders', 'orders', 'Table', 'mrn://asset/table/postgresql/orders', 'test') RETURNING id)
		INSERT INTO asset_owners (asset_id, user_id) SELECT a.id, u.id FROM a, users u WHERE u.username = 'admin'`)
	require.NoError(t, err)
	results := []*Result{{Type: ResultTypeAsset, ID: "orders"}}
	repo.EnrichResults(t.Context(), results)
	assert.Len(t, results[0].Owners, 1, "and what is found beside them")
}

func TestCountingOwnersThatPanicsLeavesTheSearchWhole(t *testing.T) {
	repo := breakingRepository(t, "JOIN asset_owners o")
	facets, _, err := repo.buildFacetsParallel(t.Context(), "", Filter{Types: []ResultType{ResultTypeAsset}, Tags: []string{"pii"}}, nil)
	require.NoError(t, err)
	assert.Equal(t, []OwnerFacetValue{}, facets.Owners)
	assert.Panics(t, func() { repo.ownerFacets(t.Context(), Filter{Types: []ResultType{ResultTypeAsset}}, true) }, "the words are those of the statement that counts owners")
}
