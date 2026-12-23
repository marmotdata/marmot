package postgres_test

import (
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/docs"
)

// Pages that come home follow those already there and keep the order they had, at every level.
func TestPagesThatComeHomeKeepTheirOrder(t *testing.T) {
	for name, c := range map[string]struct {
		kind    docs.EntityType
		own     string
		strays  string
		highest bool
	}{
		"an asset's": {docs.EntityTypeAsset, strayAM, strayA, false},
		"an asset's that has the highest position": {docs.EntityTypeAsset, strayAM, strayA, true},
		"a product's": {docs.EntityTypeDataProduct, strayProduct, strings.ToUpper(strayProduct), false},
	} {
		t.Run(name, func(t *testing.T) {
			pool, page, up := strayDB(t)
			last := 7
			if c.highest {
				last = math.MaxInt32
			}
			page(50, string(c.kind), c.own, 0, 0, "Own first")
			page(51, string(c.kind), c.own, 0, last, "Own last")
			// Their ids go the other way from their order, with gaps in it
			page(9, string(c.kind), c.strays, 0, 1, "A")
			page(8, string(c.kind), c.strays, 0, 5, "B")
			page(7, string(c.kind), c.strays, 0, 6, "C")
			page(6, string(c.kind), c.strays, 9, 0, "A1")
			page(5, string(c.kind), c.strays, 9, 3, "A2")
			up()
			var got []string
			id := c.own
			if c.kind == docs.EntityTypeAsset {
				id = strayA
			}
			for _, p := range shownPages(t, pool, c.kind, id) {
				got = append(got, strings.SplitN(p, ":", 2)[0])
			}
			assert.Equal(t, []string{"Own first", "Own last", "A", "A / A1", "A / A2", "B", "C"}, got)
		})
	}
}

func TestAstrayPagesOfOneParentKeepTheirOrder(t *testing.T) {
	pool, page, up := strayDB(t)
	page(1, "asset", strayAM, 0, 0, "Other's")
	page(2, "asset", strayBM, 0, 3, "Own")
	page(9, "asset", strayBM, 1, 0, "A")
	page(8, "asset", strayBM, 1, 1, "B")
	page(7, "asset", strayBM, 1, 2, "C")
	up()
	assert.Equal(t, []string{"Own: c2", "A: c9", "B: c8", "C: c7"}, shownPages(t, pool, docs.EntityTypeAsset, strayB))
}

// An entry with more text than a search index takes can be written, and is found by its name as any other is.
func TestAnEntryWithTooMuchTextIsWrittenAndFoundByItsName(t *testing.T) {
	const long = `(SELECT jsonb_build_object('body', string_agg('order' || g, ' ')) FROM generate_series(1, 90000) g)`
	const found = `SELECT count(*)::text FROM knowledge_entries WHERE search_text @@ to_tsquery('simple', 'a')`
	t.Run("one that was there", func(t *testing.T) {
		pool, _, up := strayDB(t)
		exec(t, pool, `INSERT INTO knowledge_entries (asset_id, kind, status) VALUES ('`+strayA+`', 'policy', 'approved')`)
		up()
		exec(t, pool, `UPDATE knowledge_entries SET fields = `+long+`, status = 'draft'`)
		assert.Equal(t, []string{"1"}, lines(t, pool, found))
		assert.Equal(t, []string{"true"}, lines(t, pool, `SELECT (state_rank = knowledge_state_rank('draft'))::text FROM knowledge_entries`))
		// Once it is short again it is read again
		exec(t, pool, `UPDATE knowledge_entries SET fields = '{"body": "marzipan"}'`)
		assert.Equal(t, []string{"1"}, lines(t, pool, `SELECT count(*)::text FROM knowledge_entries WHERE search_text @@ to_tsquery('simple', 'marzipan')`))
	})
	t.Run("a new one", func(t *testing.T) {
		pool, _, up := strayDB(t)
		up()
		exec(t, pool, `INSERT INTO knowledge_entries (asset_id, kind, status, fields) SELECT '`+strayA+`', 'policy', 'approved', `+long)
		assert.Equal(t, []string{"1"}, lines(t, pool, found))
	})
}

func TestGoingBackWithAnEntryThatHasTooMuchText(t *testing.T) {
	number := numberOf(t, "docs_pages_back_in_sight")
	pool, _, up := strayDB(t)
	exec(t, pool, `INSERT INTO knowledge_entries (asset_id, kind, status) VALUES ('`+strayA+`', 'policy', 'approved')`)
	before := lines(t, pool, `SELECT pg_get_functiondef('knowledge_entries_derive'::regproc)`)
	up()
	exec(t, pool, `UPDATE knowledge_entries SET fields = (SELECT jsonb_build_object('body', string_agg('order' || g, ' ')) FROM generate_series(1, 90000) g)`)
	migrateTo(t, pool, number-1)
	assert.Equal(t, before, lines(t, pool, `SELECT pg_get_functiondef('knowledge_entries_derive'::regproc)`), "the function is as it was")
	migrateTo(t, pool, number)
	exec(t, pool, `UPDATE knowledge_entries SET status = 'draft'`)
	require.Equal(t, []string{"draft"}, lines(t, pool, `SELECT status FROM knowledge_entries`))
}
