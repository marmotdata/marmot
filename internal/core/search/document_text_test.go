package search

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// documented adds an issue with a document that a run of the plugin stored.
func documented(t *testing.T, db *pgxpool.Pool, id, name, plugin, text string) {
	t.Helper()
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by, updated_at)
		VALUES ($1::text, $2, 'mrn://asset/issue/github/' || $1::text, 'Issue', '{GitHub}', '{}', '{}', '{}', 'test', now() - interval '1 day')`, id, name)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO documentation (mrn, source, content, updated_at) VALUES ('mrn://asset/issue/github/' || $1::text, 'run:nightly/' || $2::text || '|github', $3, '2026-11-03')`, id, plugin, text)
	require.NoError(t, err)
}

const loyalty = "## Rewards\n\nWe paused the [loyalty scheme](https://shop.example.com/x) in March because **points** never expired. | a | b |\n\n"

func TestTheTextOfADocumentIsFoundAndQuoted(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	filler := strings.Repeat("The team met and wrote down what was said about the shop. ", 100)
	documented(t, db, "i1", "Rewards v1", "github", filler+loyalty+filler)
	documented(t, db, "i2", "Hidden", "alice:github", loyalty)
	documented(t, db, "i3", "Restricted", "notion", loyalty)
	documented(t, db, "i4", "Two writers", "github", loyalty)
	_, err := db.Exec(t.Context(), `INSERT INTO documentation (mrn, source, content) VALUES ('mrn://asset/issue/github/i4', 'run:nightly/jira|jira', 'more')`)
	require.NoError(t, err)
	documented(t, db, "i5", "By hand", "github", "Nothing yet")
	_, err = db.Exec(t.Context(), `INSERT INTO documentation (mrn, source, content) VALUES ('mrn://asset/issue/github/i5', 'team wiki | draft', 'Vouchers expire')`)
	require.NoError(t, err)
	repo := NewPostgresRepository(db, quietRecorder{})
	repo.textLimit = time.Minute
	svc := NewService(repo)

	for _, query := range []string{"loyalty", "loyal", "loyalty expired", "rewards v1 loyalty", "why was the loyalty scheme paused", `"loyalty scheme"`} {
		resp, err := svc.Search(t.Context(), Filter{Query: query})
		require.NoError(t, err)
		require.Equal(t, []string{"Rewards v1"}, names(resp.Results), query)
		assert.Equal(t, 1, resp.Total, query)
		p := resp.Results[0].MatchedPassage
		if assert.NotNil(t, p, query) {
			assert.Contains(t, p.Text, "We paused the loyalty scheme in March because points never expired. a b", query)
			assert.NotContains(t, p.Text, "#", query)
			assert.LessOrEqual(t, len([]rune(p.Text)), maxPassage)
			assert.Equal(t, "GitHub", p.Source)
			assert.Equal(t, "2026-11-03", p.UpdatedAt.UTC().Format(time.DateOnly))
		}
	}
	assert.Empty(t, namesOf(t, svc, Filter{Query: "loyalty", Types: []ResultType{ResultTypeGlossary}}))
	assert.Empty(t, namesOf(t, svc, Filter{Query: "loyalty -points"}))

	resp, err := svc.Search(t.Context(), Filter{Query: "vouchers"})
	require.NoError(t, err)
	require.Equal(t, []string{"By hand"}, names(resp.Results), "what was written through the API")
	assert.Equal(t, "team wiki | draft", resp.Results[0].MatchedPassage.Source)

	resp, err = svc.Search(t.Context(), Filter{Query: "rewards"})
	require.NoError(t, err)
	require.Equal(t, []string{"Rewards v1"}, names(resp.Results))
	assert.Nil(t, resp.Results[0].MatchedPassage, "its name shows the word")
}

func TestATableGoesBeforeThePagesThatMentionIt(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	for i := range 30 {
		documented(t, db, fmt.Sprintf("p%02d", i), fmt.Sprintf("Note %d", i), "github", strings.Repeat("orders by customers and their orders ", 200))
	}
	addAsset(t, db, "t1", "orders", "", columnsOf("id"))
	addAsset(t, db, "t2", "stg_orders", "", columnsOf("id"))
	addAsset(t, db, "t3", "sales", "What customers bought: their orders.", columnsOf("id"))
	addAsset(t, db, "t4", "parcels", "", columnsOf("orders_customers"))
	_, err := db.Exec(t.Context(), `UPDATE assets SET updated_at = now() - interval '2 years' WHERE id LIKE 't%'`)
	require.NoError(t, err)
	repo := NewPostgresRepository(db, quietRecorder{})
	repo.textLimit = time.Minute
	svc := NewService(repo)

	first := func(query string) []string {
		resp, err := svc.Search(t.Context(), Filter{Query: query})
		require.NoError(t, err)
		return names(resp.Results)
	}
	one := first("orders")
	assert.Equal(t, []string{"orders", "stg_orders", "sales", "parcels"}, one[:4])
	assert.Len(t, one, 20)
	two := first("customers orders")
	assert.Equal(t, []string{"sales", "parcels"}, two[:2])

	paged := func(query string) []string {
		var all []string
		for offset := 0; offset < 40; offset += 5 {
			resp, err := svc.Search(t.Context(), Filter{Query: query, Limit: 5, Offset: offset})
			require.NoError(t, err)
			assert.Equal(t, map[string]int{"orders": 34, "customers orders": 32}[query], resp.Total)
			all = append(all, names(resp.Results)...)
		}
		return all
	}
	assert.Equal(t, one, paged("orders")[:20])

	// With places of their own, the best passages come no later than those
	repo.passagePlaces = []int{2, 4}
	placedNames := paged("orders")
	assert.Equal(t, "orders", placedNames[0], "what is asked for by name stays first")
	assert.Equal(t, []string{"stg_orders", "sales", "parcels"}, []string{placedNames[2], placedNames[4], placedNames[5]})
	assert.Contains(t, placedNames[1], "Note")
	assert.Contains(t, placedNames[3], "Note")
	seen := map[string]bool{}
	for _, name := range placedNames {
		assert.False(t, seen[name], "%s comes once", name)
		seen[name] = true
	}
	assert.Len(t, placedNames, 34)
	assert.Equal(t, one[:4], namesOf(t, svc, Filter{Query: "orders", Limit: 4, Sort: SortRelevance, AssetTypes: []string{"table"}})[:4], "a filter that no page fits")
}

func TestASearchDoesNotWaitForDocuments(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	documented(t, db, "p1", "Note", "github", "orders by customers")
	addAsset(t, db, "t1", "orders", "", columnsOf("id"))
	repo := NewPostgresRepository(db, quietRecorder{})
	svc := NewService(repo)

	// Held by another transaction, the documents cannot be read at all
	tx, err := db.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(t.Context(), `LOCK TABLE document_words`)
	require.NoError(t, err)
	assert.Equal(t, []string{"orders"}, namesOf(t, svc, Filter{Query: "orders"}), "what is found by name comes all the same")
	for query, total := range map[string]int{"orders": 1, "customers": 0} {
		resp, err := svc.Search(t.Context(), Filter{Query: query, Limit: 1})
		require.NoError(t, err)
		assert.Equal(t, total, resp.Total)
		assert.Equal(t, NoDocuments, resp.DocumentsSearched, query)
	}
	resp, err := svc.Search(t.Context(), Filter{Query: "customers", Types: []ResultType{ResultTypeGlossary}})
	require.NoError(t, err)
	assert.Equal(t, AllDocuments, resp.DocumentsSearched, "terms have no documents")

	require.NoError(t, tx.Rollback(t.Context()))
	repo.textLimit = time.Minute
	assert.Equal(t, []string{"orders", "Note"}, namesOf(t, svc, Filter{Query: "orders"}))
}

func TestACommonWordIsRankedInAWindowOnly(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by, updated_at)
		SELECT 'p' || i, 'Note ' || i, 'mrn://asset/' || k || '/github/' || i, k, '{GitHub}', '{}'::text[], '{}'::jsonb, '{}'::jsonb, 'test', now()
		FROM (SELECT i, CASE WHEN i > 1200 THEN 'Issue' ELSE 'Page' END k FROM generate_series(1, 1210) i) made`)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO documentation (mrn, source, content) SELECT mrn, 'run:nightly/github|github', 'orders' FROM assets`)
	require.NoError(t, err)
	repo := NewPostgresRepository(db, quietRecorder{})
	repo.textLimit = time.Minute
	svc := NewService(repo)
	resp, err := svc.Search(t.Context(), Filter{Query: "orders"})
	require.NoError(t, err)
	assert.Equal(t, structuredResultWindow, resp.Total)
	assert.Equal(t, SomeDocuments, resp.DocumentsSearched)
	for _, filter := range []Filter{{Query: "orders", AssetTypes: []string{"Issue"}}, {Query: `orders @type = "Issue"`}} {
		resp, err = svc.Search(t.Context(), filter)
		require.NoError(t, err)
		assert.Equal(t, 10, resp.Total, "a filter is looked at before the window is full")
		assert.Equal(t, AllDocuments, resp.DocumentsSearched)
	}
}

func TestThePhraseIsLookedForAmongTheDocumentsWithItsWords(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	for i := range 20 {
		documented(t, db, fmt.Sprintf("p%02d", i), fmt.Sprintf("Note %d", i), "github", "The scheme for loyalty, stage 7 of orders")
	}
	documented(t, db, "q1", "Rewards", "github", "The loyalty scheme reads orders_7")
	repo := NewPostgresRepository(db, quietRecorder{})
	repo.textLimit = time.Minute
	svc := NewService(repo)
	assert.Equal(t, []string{"Rewards"}, namesOf(t, svc, Filter{Query: `"loyalty scheme"`}))
	assert.Equal(t, []string{"Rewards"}, namesOf(t, svc, Filter{Query: "orders_7"}))
	assert.Len(t, namesOf(t, svc, Filter{Query: `scheme -"loyalty scheme"`, Limit: 50}), 20, "the order of the words counts under a minus too")
	assert.Len(t, namesOf(t, svc, Filter{Query: "loyalty scheme", Limit: 50}), 21)
}

func TestDocumentsStoredBeforeAreFilledIn(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	for i := range documentsAtOnce + 3 {
		documented(t, db, fmt.Sprintf("d%03d", i), "Note", "github", "loyalty")
	}
	addAsset(t, db, "t1", "orders", "", columnsOf("id"))
	_, err := db.Exec(t.Context(), `DELETE FROM document_words WHERE of_id <> 'd001'`)
	require.NoError(t, err)
	kept := func() (n int) {
		require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM document_words`).Scan(&n))
		return n
	}

	_, err = db.Exec(t.Context(), `INSERT INTO instance_settings (key, value) VALUES ($1, 'true')`, documentsLeft)
	require.NoError(t, err)
	searched := func() DocumentsSearched {
		repo := NewPostgresRepository(db, quietRecorder{})
		repo.textLimit = time.Minute
		resp, err := NewService(repo).Search(t.Context(), Filter{Query: "nowhere"})
		require.NoError(t, err)
		assert.Empty(t, resp.Results)
		return resp.DocumentsSearched
	}
	assert.Equal(t, SomeDocuments, searched())

	// One that is being saved holds up neither the others nor the save
	tx, err := db.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(t.Context(), `UPDATE search_index SET updated_at = now() WHERE entity_id = 'd000'`)
	require.NoError(t, err)
	filler := NewDocumentFiller(NewPostgresRepository(db, quietRecorder{}))
	require.NoError(t, filler.Run(t.Context()))
	assert.Equal(t, documentsAtOnce+2, kept())
	assert.False(t, filler.done)

	require.NoError(t, tx.Commit(t.Context()))
	require.NoError(t, filler.Run(t.Context()))
	assert.Equal(t, documentsAtOnce+3, kept())
	require.NoError(t, filler.Run(t.Context()))
	assert.True(t, filler.done, "it looks no more once it finds nothing")
	assert.Equal(t, AllDocuments, searched())
}

func TestAPassageBeginsWithItsSentence(t *testing.T) {
	for _, tc := range []struct{ lead, text, want string }{
		{"It rained. We paused the ", "loyalty scheme.", "We paused the loyalty scheme."},
		{"## Rewards\n\n- the ", "loyalty scheme", "- the loyalty scheme"},
		{"", "loyalty\u202escheme <b>", "loyaltyscheme <b>"},
		{strings.Repeat("word ", 40), "loyalty", "…" + strings.TrimSpace(strings.Repeat("word ", 15)) + " loyalty"},
		{"See ![the ", "picture](https://a.example/b) of | it](https://a.example/c d", "See the picture of it d"},
		{"", "**  | ```", ""},
	} {
		assert.Equal(t, tc.want, passage(tc.lead, tc.text), tc.text)
	}
	assert.Len(t, []rune(passage("", strings.Repeat("ü", 1000))), maxPassage)
}
