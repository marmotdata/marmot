package postgres_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const (
	strayA, strayB   = "aaaaaaaa-0000-4000-8000-000000000001", "bbbbbbbb-0000-4000-8000-000000000002"
	strayAM, strayBM = "mrn://asset/table/postgres/a", "mrn://asset/table/postgres/b"
	strayProduct     = "cccccccc-0000-4000-8000-000000000003"
)

// strayDB is a database one migration short of the one that brings pages back, with two assets and a product. page adds page n and up runs the migration as the server does.
func strayDB(t *testing.T) (pool *pgxpool.Pool, page func(n int, kind, entity string, parent, position int, title string), up func() string) {
	t.Helper()
	number := numberOf(t, "docs_pages_back_in_sight")
	pool = pgtest.EmptyDB(t)
	migrateTo(t, pool, number-1)
	exec(t, pool, `
		INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES
			('`+strayA+`', 'a', '`+strayAM+`', 'Table', '{postgres}', 'ada'), ('`+strayB+`', 'b', '`+strayBM+`', 'Table', '{postgres}', 'ada');
		INSERT INTO data_products (id, name) VALUES ('`+strayProduct+`', 'Sales')`)
	page = func(n int, kind, entity string, parent, position int, title string) {
		t.Helper()
		var up *string
		if parent > 0 {
			id := strayID(parent)
			up = &id
		}
		_, err := pool.Exec(t.Context(), `INSERT INTO doc_pages (id, entity_type, entity_id, parent_id, position, title, content) VALUES ($1, $2, $3, $4, $5, $6, 'c' || $7::int)`, strayID(n), kind, entity, up, position, title, n)
		require.NoError(t, err)
	}
	return pool, page, func() string { t.Helper(); return migrateAsTheServer(t, pool) }
}

func strayID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// allPages is every page as it is stored, for what must not change.
const allPages = `SELECT concat_ws('|', id, entity_type, entity_id, parent_id, position, title, content, created_at, updated_at) FROM doc_pages ORDER BY id`

func TestStrayPagesOfEveryAliasMeetOnTheirAsset(t *testing.T) {
	pool, page, up := strayDB(t)
	exec(t, pool, `
		INSERT INTO mrn_aliases (alias, kind, entity_id, reason) VALUES
			('mrn://asset/table/postgres/a1', 'asset', '`+strayA+`', 'renamed'), ('mrn://asset/table/postgres@eu/a2', 'asset', '`+strayA+`', 'renamed'),
			('`+strayBM+`', 'asset', '`+strayA+`', 'an alias that is another asset''s stored MRN'), ('`+strayB+`', 'asset', '`+strayA+`', 'an alias that is another asset''s id');
		INSERT INTO zone_bindings (provider, host, zone) VALUES ('postgres', 'db1', 'eu')`)
	page(1, "asset", strayAM, 0, 0, "Notes")
	page(2, "asset", strayA, 0, 0, "Notes")
	page(3, "asset", "AAAAAAAA-0000-4000-8000-000000000001", 2, 0, "Notes")
	page(4, "asset", "mrn://asset/table/postgres/a1", 3, 0, "Notes")
	page(5, "asset", "mrn://table/postgres/A1", 0, 0, "Notes")
	page(6, "asset", "mrn://asset/table/postgres@eu/a2", 0, 0, "Notes")
	page(7, "asset", "mrn://asset/table/postgres@host=db1:5432/a2", 6, 0, "Notes")
	page(8, "asset", strayBM, 0, 0, "Notes")
	page(9, "asset", strayB, 0, 0, "Notes")
	said := up()
	onA := shownPages(t, pool, docs.EntityTypeAsset, strayA)
	assert.ElementsMatch(t, []string{"Notes: c1", "Notes: c2", "Notes / Notes: c3", "Notes / Notes / Notes: c4", "Notes: c5", "Notes: c6", "Notes / Notes: c7"}, onA)
	assert.Equal(t, "Notes: c1", onA[0])
	assert.ElementsMatch(t, []string{"Notes: c8", "Notes: c9"}, shownPages(t, pool, docs.EntityTypeAsset, strayB), "what is stored wins over an alias")
	assert.Contains(t, said, "7 moved")
}

func TestATreeSplitOverTwoAssetsAndAProductIsShownWhole(t *testing.T) {
	const pages = 90
	pool, page, up := strayDB(t)
	homes := []struct{ kind, entity string }{{"asset", strayAM}, {"asset", strayB}, {"asset", strayA}, {"data_product", strayProduct}, {"asset", strayBM}, {"asset", "mrn://asset/table/postgres/gone"}}
	for n := 1; n <= pages; n++ {
		h := homes[(n-1)/2%len(homes)]
		page(n, h.kind, h.entity, n-1, 0, "Page")
	}
	gone := `SELECT concat_ws('|', id, entity_id, parent_id, position, title, content, updated_at) FROM doc_pages WHERE entity_id LIKE '%gone' ORDER BY id`
	before := lines(t, pool, gone)
	up()
	seen := len(shownPages(t, pool, docs.EntityTypeAsset, strayA)) + len(shownPages(t, pool, docs.EntityTypeAsset, strayB)) + len(shownPages(t, pool, docs.EntityTypeDataProduct, strayProduct))
	assert.Equal(t, pages, seen+len(before))
	assert.Equal(t, before, lines(t, pool, gone))
}

func TestRingsAcrossAssetsWithTailsAreShown(t *testing.T) {
	pool, page, up := strayDB(t)
	// 1 > 2 > 3 > 1 lies over A, by its id and MRN, and B, with 4 and 5 hanging from it. 6 > 7 > 8 > 6 is all A's by three names, with 9 below it.
	page(1, "asset", strayAM, 0, 0, "One")
	page(2, "asset", strayA, 1, 0, "Two")
	page(3, "asset", strayBM, 2, 0, "Three")
	page(4, "asset", strayAM, 2, 0, "Four")
	page(5, "asset", strayB, 4, 0, "Five")
	page(6, "asset", strayAM, 0, 0, "Six")
	page(7, "asset", strayA, 6, 0, "Seven")
	page(8, "asset", strayAM, 7, 0, "Eight")
	page(9, "asset", strayAM, 8, 0, "Nine")
	exec(t, pool, `UPDATE doc_pages SET parent_id = '`+strayID(3)+`' WHERE id = '`+strayID(1)+`'; UPDATE doc_pages SET parent_id = '`+strayID(8)+`' WHERE id = '`+strayID(6)+`'`)
	up()
	assert.ElementsMatch(t, []string{"One: c1", "One / Two: c2", "One / Two / Four: c4", "Six: c6", "Six / Seven: c7", "Six / Seven / Eight: c8", "Six / Seven / Eight / Nine: c9"}, shownPages(t, pool, docs.EntityTypeAsset, strayA))
	assert.ElementsMatch(t, []string{"Three: c3", "Five: c5"}, shownPages(t, pool, docs.EntityTypeAsset, strayB))
}

// What belongs to no asset or product stays exactly as it is.
func TestPagesOfNothingAreLeftExactlyAsTheyAre(t *testing.T) {
	pool, page, up := strayDB(t)
	page(1, "asset", "dddddddd-0000-4000-8000-000000000004", 0, 3, "Lone")
	page(2, "asset", "mrn://asset/table/postgres/gone", 1, 0, "Below another")
	page(3, "data_product", "dddddddd-0000-4000-8000-000000000004", 0, 0, "Product")
	before := lines(t, pool, allPages)
	said := up()
	assert.Equal(t, before, lines(t, pool, allPages))
	assert.Contains(t, said, "0 moved to the asset or data product they are about, 0 brought to the top level, 3 left")
}

// migrationUp is what a migration runs, read from its file.
func migrationUp(t *testing.T, number int32) string {
	t.Helper()
	spare := pgtest.EmptyDB(t)
	return migrateTo(t, spare, number)[number-1].UpSQL
}

func TestTheStrayPagesMigrationKeepsImagesAndSettlesAtOnce(t *testing.T) {
	pool, page, up := strayDB(t)
	exec(t, pool, `INSERT INTO mrn_aliases (alias, kind, entity_id, reason) VALUES ('mrn://asset/table/postgres/a1', 'asset', '`+strayA+`', 'renamed')`)
	for n := 1; n <= 60; n++ {
		page(n, "asset", []string{strayA, strayAM, strayB, "mrn://asset/table/postgres/a1", "mrn://asset/table/postgres/gone"}[n%5], n/3, 0, "Same")
	}
	exec(t, pool, `INSERT INTO doc_images (page_id, filename, content_type, size_bytes, data) SELECT id, 'x.png', 'image/png', 1, 'x' FROM doc_pages`)
	up()
	settled := lines(t, pool, allPages)
	require.Len(t, settled, 60)
	assert.Equal(t, []string{"60"}, lines(t, pool, `SELECT count(*)::text FROM doc_images`))
	tree, err := docs.NewService(docs.NewPostgresRepository(pool)).GetPageTree(t.Context(), docs.EntityTypeAsset, strayA)
	require.NoError(t, err)
	assert.Equal(t, 36, tree.TotalPages)
	assert.Len(t, shownPages(t, pool, docs.EntityTypeAsset, strayA), 36)
	exec(t, pool, migrationUp(t, numberOf(t, "docs_pages_back_in_sight")))
	assert.Equal(t, settled, lines(t, pool, allPages), "a second run changes nothing")
}

func TestThousandsOfStrayPagesMoveInGoodTime(t *testing.T) {
	const most = 60 * time.Second
	for name, seed := range map[string]string{
		"5,000 assets with 5,000 pages by id, alias and none": `
			INSERT INTO assets (id, name, mrn, type, providers, created_by) SELECT 'id-' || g, 'n' || g, 'mrn://asset/table/postgres/n' || g, 'Table', '{postgres}', 'ada' FROM generate_series(1, 5000) g;
			INSERT INTO mrn_aliases (alias, kind, entity_id, reason) SELECT 'mrn://asset/table/postgres/old' || g, 'asset', 'id-' || g, 'renamed' FROM generate_series(1, 5000) g;
			INSERT INTO doc_pages (entity_type, entity_id, title, content) SELECT 'asset', CASE g % 3 WHEN 0 THEN 'id-' || g WHEN 1 THEN 'mrn://asset/table/postgres/old' || g ELSE 'mrn://asset/table/postgres/gone' || g END, 'p', repeat('words of a note ', 100) FROM generate_series(1, 5000) g`,
		"2,000 pages of one asset": `
			INSERT INTO doc_pages (entity_type, entity_id, title, content, position) SELECT 'asset', '` + strayA + `', 'p', repeat('words of a note ', 100), g FROM generate_series(1, 2000) g`,
		"3,000 pages below one another over two assets": `
			INSERT INTO doc_pages (id, entity_type, entity_id, parent_id, title) SELECT ('00000000-0000-4000-8000-' || lpad(g::text, 12, '0'))::uuid, 'asset', CASE WHEN g <= 1500 THEN '` + strayA + `' ELSE '` + strayBM + `' END, CASE WHEN g > 1 THEN ('00000000-0000-4000-8000-' || lpad((g - 1)::text, 12, '0'))::uuid END, 'p' FROM generate_series(1, 3000) g`,
	} {
		t.Run(name, func(t *testing.T) {
			pool, _, _ := strayDB(t)
			exec(t, pool, seed)
			sql := migrationUp(t, numberOf(t, "docs_pages_back_in_sight"))
			ctx, cancel := context.WithTimeout(t.Context(), 3*most)
			defer cancel()
			start := time.Now()
			_, err := pool.Exec(ctx, sql)
			took := time.Since(start)
			require.NoError(t, err)
			t.Logf("took %s", took)
			assert.Less(t, took, most)
			assert.Equal(t, []string{"0"}, lines(t, pool, `SELECT count(*)::text FROM doc_pages p JOIN assets a ON a.id = p.entity_id`))
		})
	}
}

// Every page that moves has its entry's search text made again from all of the entry's pages, so the time grows with the square of their number. 100 is the most one name of an asset may hold.
func TestAKnowledgeEntrysStrayPagesMoveInGoodTime(t *testing.T) {
	sql := migrationUp(t, numberOf(t, "docs_pages_back_in_sight"))
	for _, pages := range []int{100, 200} {
		t.Run(fmt.Sprintf("%d pages", pages), func(t *testing.T) {
			pool, _, _ := strayDB(t)
			exec(t, pool, fmt.Sprintf(`
				INSERT INTO knowledge_entries (asset_id, kind, status) VALUES ('%[1]s', 'policy', 'approved');
				INSERT INTO doc_pages (entity_type, entity_id, title, content, position) SELECT 'asset', '%[1]s', 'p', repeat('words of a note ', 100), g FROM generate_series(1, %[2]d) g`, strayA, pages))
			start := time.Now()
			exec(t, pool, sql)
			took := time.Since(start)
			t.Logf("took %s", took)
			assert.Less(t, took, time.Minute)
			assert.Len(t, shownPages(t, pool, docs.EntityTypeAsset, strayA), pages)
		})
	}
}
