package postgres_test

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/docs"
)

func TestARingOfPagesOfNothingIsLeftExactlyAsItIs(t *testing.T) {
	pool, page, up := strayDB(t)
	page(4, "asset", "mrn://asset/table/postgres/gone", 0, 0, "Ring")
	page(5, "asset", "mrn://asset/table/postgres/gone", 4, 0, "Ring")
	exec(t, pool, `UPDATE doc_pages SET parent_id = '`+strayID(5)+`' WHERE id = '`+strayID(4)+`'`)
	before := lines(t, pool, allPages)
	said := up()
	assert.Equal(t, before, lines(t, pool, allPages))
	assert.Contains(t, said, "0 brought to the top level, 2 left")
}

// The API takes any whole number as a page's position, so the highest one there is must not keep the server from starting.
func TestAPageAtTheHighestPositionDoesNotStopTheMigration(t *testing.T) {
	sql := migrationUp(t, numberOf(t, "docs_pages_back_in_sight"))
	for name, c := range map[string]struct {
		entity string
		parent string
	}{
		"it is astray itself":                {strayA, "NULL"},
		"it lies below another asset's":      {strayAM, "'" + strayID(3) + "'"},
		"its asset has it and one is astray": {strayAM, "NULL"},
	} {
		t.Run(name, func(t *testing.T) {
			pool, page, _ := strayDB(t)
			page(1, "asset", strayAM, 0, 1, "Seen")
			page(3, "asset", strayBM, 0, 0, "Other")
			page(4, "asset", c.entity, 0, 0, "Last")
			page(5, "asset", strayA, 0, 0, "Astray")
			_, err := docs.NewService(docs.NewPostgresRepository(pool)).MovePage(t.Context(), strayID(4), docs.MovePageInput{Position: math.MaxInt32})
			require.NoError(t, err)
			exec(t, pool, `UPDATE doc_pages SET parent_id = `+c.parent+` WHERE id = '`+strayID(4)+`'`)
			_, err = pool.Exec(t.Context(), sql)
			assert.NoError(t, err)
		})
	}
}

// Two long pages of a knowledge entry fit the search index one by one and not together, which must not keep the server from starting.
func TestLongStrayPagesOfAKnowledgeEntryDoNotStopTheMigration(t *testing.T) {
	sql := migrationUp(t, numberOf(t, "docs_pages_back_in_sight"))
	pool, _, _ := strayDB(t)
	exec(t, pool, `
		INSERT INTO knowledge_entries (asset_id, kind, status) VALUES ('`+strayA+`', 'policy', 'approved');
		INSERT INTO doc_pages (entity_type, entity_id, title, content)
		SELECT 'asset', CASE p WHEN 1 THEN '`+strayAM+`' ELSE '`+strayA+`' END, 'p', string_agg('order' || (p * 1000000 + g), ' ') FROM generate_series(1, 2) p, generate_series(1, 40000) g GROUP BY p`)
	_, err := pool.Exec(t.Context(), sql)
	require.NoError(t, err)
	assert.Len(t, shownPages(t, pool, docs.EntityTypeAsset, strayA), 2)
}
