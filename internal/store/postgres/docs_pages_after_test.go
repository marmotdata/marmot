package postgres_test

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/docs"
)

// A person goes on with their notes after the migration as before it.
func TestAnAssetsPagesCanBeEditedAfterItsStrayOnesCameBack(t *testing.T) {
	sql := migrationUp(t, numberOf(t, "docs_pages_back_in_sight"))
	title := "New title"
	t.Run("long pages of a knowledge entry", func(t *testing.T) {
		pool, _, _ := strayDB(t)
		exec(t, pool, `
			INSERT INTO knowledge_entries (asset_id, kind, status) VALUES ('`+strayA+`', 'policy', 'approved');
			INSERT INTO doc_pages (id, entity_type, entity_id, title, content)
			SELECT ('00000000-0000-4000-8000-00000000000' || p)::uuid, 'asset', CASE p WHEN 1 THEN '`+strayAM+`' ELSE '`+strayA+`' END, 'p', string_agg('order' || (p * 1000000 + g), ' ') FROM generate_series(1, 2) p, generate_series(1, 40000) g GROUP BY p`)
		svc := docs.NewService(docs.NewPostgresRepository(pool))
		_, err := svc.UpdatePage(t.Context(), strayID(1), docs.UpdatePageInput{Title: &title})
		require.NoError(t, err, "before the migration")
		exec(t, pool, sql)
		_, err = svc.UpdatePage(t.Context(), strayID(1), docs.UpdatePageInput{Title: &title})
		assert.NoError(t, err, "after the migration")
		_, err = pool.Exec(t.Context(), `UPDATE knowledge_entries SET status = 'draft' WHERE asset_id = '`+strayA+`'`)
		assert.NoError(t, err, "editing the entry itself")
	})
	t.Run("a stray page at the highest position", func(t *testing.T) {
		pool, page, _ := strayDB(t)
		page(1, "asset", strayAM, 0, 0, "Seen")
		page(2, "asset", strayA, 0, math.MaxInt32, "Astray")
		svc := docs.NewService(docs.NewPostgresRepository(pool))
		_, err := svc.CreatePage(t.Context(), docs.EntityTypeAsset, strayA, docs.CreatePageInput{Title: "One more"}, nil)
		require.NoError(t, err, "before the migration")
		exec(t, pool, sql)
		_, err = svc.CreatePage(t.Context(), docs.EntityTypeAsset, strayA, docs.CreatePageInput{Title: "One more"}, nil)
		assert.NoError(t, err, "after the migration")
	})
}

// The entry's search text has the words of a page that came back.
func TestAKnowledgeEntryIsFoundByItsStrayPageAfterwards(t *testing.T) {
	pool, _, up := strayDB(t)
	exec(t, pool, `
		INSERT INTO knowledge_entries (asset_id, kind, status) VALUES ('`+strayA+`', 'policy', 'approved');
		INSERT INTO doc_pages (entity_type, entity_id, title, content) VALUES ('asset', '`+strayA+`', 'p', 'marzipan')`)
	found := `SELECT count(*)::text FROM knowledge_entries WHERE search_text @@ to_tsquery('simple', 'marzipan')`
	require.Equal(t, []string{"0"}, lines(t, pool, found))
	up()
	assert.Equal(t, []string{"1"}, lines(t, pool, found))
}
