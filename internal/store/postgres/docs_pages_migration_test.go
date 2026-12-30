package postgres_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/docs"
	"github.com/marmotdata/marmot/internal/store/postgres"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// shownPages are the pages a person finds on an asset or a product, as "Parent / Page", in the order they are listed.
func shownPages(t *testing.T, pool *pgxpool.Pool, kind docs.EntityType, id string) []string {
	t.Helper()
	tree, err := docs.NewService(docs.NewPostgresRepository(pool)).GetPageTree(t.Context(), kind, id)
	require.NoError(t, err)
	var out []string
	var walk func(above string, pages []*docs.Page)
	walk = func(above string, pages []*docs.Page) {
		for _, p := range pages {
			require.NotNil(t, p.Content)
			out = append(out, above+p.Title+": "+*p.Content)
			walk(above+p.Title+" / ", p.Children)
		}
	}
	walk("", tree.Pages)
	return out
}

func TestPagesNobodyCouldSeeAreShownAgain(t *testing.T) {
	const (
		orders, refunds  = "0b8f6f0e-3f0b-4c55-9f0e-1f6f3a0f7c11", "22222222-2222-4222-8222-222222222222"
		sales            = "7b0f7c1e-6f0e-4a63-9d55-0d2d5c1d9a11"
		ordersM, refundM = "mrn://asset/table/postgres/orders", "mrn://asset/table/postgres/refunds"
	)
	docsPagesMigration := numberOf(t, "docs_pages_back_in_sight")
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, docsPagesMigration-1)
	exec(t, pool, `
		INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES
			('`+orders+`', 'orders', '`+ordersM+`', 'Table', '{postgres}', 'ada'),
			('`+refunds+`', 'refunds', '`+refundM+`', 'Table', '{postgres}', 'ada');
		INSERT INTO mrn_aliases (alias, kind, entity_id, reason) VALUES ('mrn://asset/table/postgres/old_orders', 'asset', '`+orders+`', 'renamed');
		INSERT INTO data_products (id, name) VALUES ('`+sales+`', 'Sales')`)
	page := func(n, kind, entity, parent, position, title, content string) {
		exec(t, pool, `INSERT INTO doc_pages (id, entity_type, entity_id, parent_id, position, title, content, created_at, updated_at)
			VALUES ('00000000-0000-4000-8000-0000000000`+n+`', '`+kind+`', '`+entity+`', NULLIF('`+parent+`', '')::uuid, `+position+`, '`+title+`', '`+content+`', '2026-01-02', '2026-01-03')`)
	}
	id := func(n string) string { return "00000000-0000-4000-8000-0000000000" + n }

	page("01", "asset", ordersM, "", "0", "Notes", "seen all along")
	page("02", "asset", ordersM, id("01"), "0", "Loads", "seen below it")
	// The four ways: by the asset's id in the path and in the query, which leave the same row, by the chat, which used the id or an MRN it once had, and below a page of another asset, made there or moved there.
	page("03", "asset", orders, "", "0", "Notes", "by its id")
	page("04", "asset", orders, id("03"), "0", "Loads", "below it by the id")
	page("05", "asset", orders, "", "1", "Refresh", "by its id in the query")
	page("06", "asset", "mrn://asset/table/postgres/old_orders", "", "0", "Owners", "from the chat")
	page("07", "asset", refundM, id("01"), "4", "Refund rules", "made below another asset")
	page("08", "asset", refundM, id("07"), "0", "Limits", "below that")
	page("09", "asset", refunds, id("05"), "0", "Returns", "both at once")
	// A page that was moved below itself, and two below one another
	page("10", "asset", refundM, id("10"), "0", "Alone", "below itself")
	page("11", "asset", refundM, id("11"), "0", "First", "a ring")
	page("12", "asset", refundM, id("11"), "0", "Second", "a ring")
	exec(t, pool, `UPDATE doc_pages SET parent_id = '`+id("12")+`' WHERE id = '`+id("11")+`'`)
	page("13", "data_product", "7B0F7C1E-6F0E-4A63-9D55-0D2D5C1D9A11", "", "0", "Aims", "by its id in capitals")
	page("14", "data_product", sales, id("01"), "0", "Scope", "below an asset")
	// What is about nothing
	page("15", "asset", "33333333-3333-4333-8333-333333333333", "", "0", "Gone", "of an asset that was deleted")
	page("16", "asset", "mrn://asset/table/postgres/gone", id("01"), "2", "Gone too", "below another")
	exec(t, pool, `ALTER TABLE doc_pages DISABLE TRIGGER doc_pages_updated_at; UPDATE doc_pages SET updated_at = '2026-01-03'; ALTER TABLE doc_pages ENABLE TRIGGER doc_pages_updated_at`)
	require.Equal(t, []string{"Notes: seen all along", "Notes / Loads: seen below it"}, shownPages(t, pool, docs.EntityTypeAsset, orders), "what was seen before")
	require.Empty(t, shownPages(t, pool, docs.EntityTypeAsset, refunds))

	said := migrateAsTheServer(t, pool)

	shown := func(when string) {
		onOrders := shownPages(t, pool, docs.EntityTypeAsset, orders)
		if assert.Len(t, onOrders, 6, when) {
			assert.Equal(t, []string{"Notes: seen all along", "Notes / Loads: seen below it"}, onOrders[:2], when+": what the asset had comes first")
			assert.ElementsMatch(t, []string{
				"Notes: by its id", "Notes / Loads: below it by the id",
				"Refresh: by its id in the query", "Owners: from the chat",
			}, onOrders[2:], when)
		}
		assert.ElementsMatch(t, []string{
			"Refund rules: made below another asset", "Refund rules / Limits: below that",
			"Returns: both at once", "Alone: below itself",
			"First: a ring", "First / Second: a ring",
		}, shownPages(t, pool, docs.EntityTypeAsset, refunds), when)
		assert.ElementsMatch(t, []string{"Aims: by its id in capitals", "Scope: below an asset"}, shownPages(t, pool, docs.EntityTypeDataProduct, sales), when)
		assert.Equal(t, []string{
			"Gone 33333333-3333-4333-8333-333333333333 ",
			"Gone too mrn://asset/table/postgres/gone " + id("01"),
		}, lines(t, pool, `SELECT title || ' ' || entity_id || ' ' || COALESCE(parent_id::text, '') FROM doc_pages WHERE title LIKE 'Gone%' ORDER BY title`), when)
		assert.Equal(t, []string{"16 2026-01-02 2026-01-03"}, lines(t, pool, `SELECT count(*) || ' ' || created_at::date || ' ' || updated_at::date FROM doc_pages GROUP BY created_at::date, updated_at::date`), when+": none is lost and none reads as edited")
	}
	shown("after the migration")
	assert.Contains(t, said, "6 moved to the asset or data product they are about, 5 brought to the top level, 2 left where they are")

	up := migrateTo(t, pool, docsPagesMigration)[docsPagesMigration-1].UpSQL
	exec(t, pool, up)
	shown("after it ran again")
	migrateTo(t, pool, docsPagesMigration-1)
	shown("after going back")

	// The trigger is back, so an edit is dated again
	exec(t, pool, `UPDATE doc_pages SET content = 'edited' WHERE id = '`+id("01")+`'`)
	assert.Equal(t, []string{"true"}, lines(t, pool, `SELECT (updated_at > now() - interval '1 hour')::text FROM doc_pages WHERE id = '`+id("01")+`'`))
}

func TestADatabaseWithNoStrayPagesHearsNothingOfThem(t *testing.T) {
	pool := pgtest.EmptyDB(t)
	assert.NotContains(t, migrateAsTheServer(t, pool), "Documentation pages")
}

// migrateAsTheServer migrates as the server does at its start and returns what it logged.
func migrateAsTheServer(t *testing.T, pool *pgxpool.Pool) string {
	t.Helper()
	cfg := pool.Config()
	cfg.ConnConfig.OnNotice = postgres.LogNotice
	server, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	defer server.Close()
	var out bytes.Buffer
	before := log.Logger
	log.Logger = zerolog.New(&out)
	defer func() { log.Logger = before }()
	require.NoError(t, postgres.NewSetup(server).Initialize(context.Background()))
	return out.String()
}
