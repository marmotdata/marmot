package search

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// documented adds an issue with a document that a run of the plugin stored.
func documented(t *testing.T, db *pgxpool.Pool, id, name, plugin, text string) {
	t.Helper()
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by, updated_at)
		VALUES ($1::text, $2, 'mrn://asset/issue/github/' || $1::text, 'Issue', '{GitHub}', '{}', '{}', '{}', 'test', now() - interval '1 day')`, id, name)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO documentation (mrn, source, content, updated_at, open_as_of) VALUES ('mrn://asset/issue/github/' || $1::text, 'run:nightly/' || $2::text || '|github', $3, '2026-11-03', CASE WHEN $2::text !~ ':|notion|gitlab|sharepoint' THEN '2026-11-03'::timestamptz END)`, id, plugin, text)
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

// An issue has its title for a description, and the words of its repository stand in its name.
func TestATitleAndATextAreSearchedTogether(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	documented(t, db, "i412", "shop/checkout-api#412", "github", "Somebody pressed back while the processor was slow. We need an idempotency key.")
	_, err := db.Exec(t.Context(), `UPDATE assets SET description = 'Card charged twice' WHERE id = 'i412'`)
	require.NoError(t, err)
	repo := NewPostgresRepository(db, quietRecorder{})
	repo.textLimit = time.Minute
	svc := NewService(repo)
	for _, q := range []string{"charged twice idempotency", "checkout-api idempotency", "checkout processor slow", "shop charged processor"} {
		resp, err := svc.Search(t.Context(), Filter{Query: q})
		require.NoError(t, err)
		if assert.Len(t, resp.Results, 1, q) && assert.NotNil(t, resp.Results[0].MatchedPassage, q) {
			assert.Regexp(t, "idempotency|processor", resp.Results[0].MatchedPassage.Text, q)
		}
	}
	// charging finds the title only, so the text has nothing to quote
	res := &Result{Type: ResultTypeAsset, ID: "i412"}
	require.NoError(t, repo.quotePassages(t.Context(), []*Result{res}, map[string][]string{"i412": {"charging"}}, []string{"charging"}))
	assert.Nil(t, res.MatchedPassage)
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

// lateToPlace holds the table of results while a search moves documents up among them.
type lateToPlace struct {
	db   *pgxpool.Pool
	tx   pgx.Tx
	held bool
}

func (l *lateToPlace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (l *lateToPlace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (l *lateToPlace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, q := range data.Batch.QueuedQueries {
		if strings.Contains(q.SQL, "found(of_id, of_rank)") && !l.held {
			tx, err := l.db.Begin(context.Background())
			if err != nil {
				continue
			}
			_, err = tx.Exec(context.Background(), `LOCK TABLE search_index`)
			l.tx, l.held = tx, err == nil
		}
	}
	return ctx
}

func (l *lateToPlace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (l *lateToPlace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {
	if l.tx != nil {
		_ = l.tx.Rollback(context.Background())
		l.tx = nil
	}
}

func TestTheBestDocumentsComeNinthAndTenth(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	var tables []string
	for i := range 15 {
		tables = append(tables, fmt.Sprintf("orders_%c", 'a'+i))
		addAsset(t, db, tables[i], tables[i], "", columnsOf("id"))
	}
	documented(t, db, "a1", "Third", "github", strings.Repeat("The shop was closed. ", 20)+"No orders came.")
	documented(t, db, "a2", "Second", "github", "orders and orders")
	documented(t, db, "a3", "Best", "github", strings.Repeat("orders ", 9))
	repo := NewPostgresRepository(db, quietRecorder{})
	svc := NewService(repo)
	list := func(query string, limit int) []string {
		var all []string
		for offset := 0; offset < 20; offset += limit {
			resp, err := svc.Search(t.Context(), Filter{Query: query, Limit: limit, Offset: offset})
			require.NoError(t, err)
			assert.Equal(t, 18, resp.Total)
			all = append(all, names(resp.Results)...)
		}
		return all
	}
	repo.textLimit, repo.passagePlaces = time.Minute, nil
	last := list("orders", 20)
	assert.Equal(t, []string{"Best", "Second", "Third"}, last[15:])

	repo.passagePlaces = passagePlaces
	want := append(append(append([]string{}, last[:8]...), "Best", "Second"), append(append([]string{}, last[8:15]...), "Third")...)
	for _, limit := range []int{20, 10, 5, 4} {
		assert.Equal(t, want, list("orders", limit), "pages of %d", limit)
	}
	for at := range len(want) {
		resp, err := svc.Search(t.Context(), Filter{Query: "orders", Limit: 1, Offset: at})
		require.NoError(t, err)
		assert.Equal(t, want[at:at+1], names(resp.Results), "place %d", at+1)
	}
	assert.Equal(t, []string{"Best", "Second", "Third"}, list("or", 20)[15:], "two letters are the start of a name")

	resp, err := svc.Search(t.Context(), Filter{Query: "orders", Sort: SortName})
	require.NoError(t, err)
	assert.Equal(t, []string{"Best", "orders_a"}, names(resp.Results)[:2])

	config := db.Config()
	config.ConnConfig.Tracer = &lateToPlace{db: db}
	slow, err := pgxpool.NewWithConfig(t.Context(), config)
	require.NoError(t, err)
	defer slow.Close()
	late := NewPostgresRepository(slow, quietRecorder{})
	late.textLimit = time.Second
	resp, err = NewService(late).Search(t.Context(), Filter{Query: "orders", Limit: 10})
	require.NoError(t, err)
	assert.True(t, config.ConnConfig.Tracer.(*lateToPlace).held, "nothing was slow")
	assert.Equal(t, last[:10], names(resp.Results), "names do not wait for documents to be moved up")
	assert.Equal(t, 18, resp.Total)

	tx, err := db.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	_, err = tx.Exec(t.Context(), `LOCK TABLE document_words`)
	require.NoError(t, err)
	repo.textLimit = textLimit
	resp, err = svc.Search(t.Context(), Filter{Query: "orders"})
	require.NoError(t, err)
	assert.Equal(t, last[:15], names(resp.Results), "names do not wait for documents")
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

// A run leaves a list of rows that the index has yet to sort in, and Postgres then took reading every document for the cheaper way. The plan shows it with few documents.
func TestARareWordIsLookedUpInTheIndexRightAfterARun(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	conn, err := db.Acquire(t.Context())
	require.NoError(t, err)
	defer conn.Release()
	for _, sql := range []string{
		`INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by, updated_at)
			SELECT 'n' || i, 'Issue ' || i, 'mrn://asset/issue/github/n' || i, 'Issue', '{GitHub}', '{}', '{}', '{}', 'test', now() FROM generate_series(1, 1000) i`,
		`INSERT INTO documentation (mrn, source, updated_at, open_as_of, content)
			SELECT 'mrn://asset/issue/github/n' || i, 'run:nightly/github|github', now(), now(), (SELECT string_agg(md5((i * k % 5000)::text), ' ') FROM generate_series(1, 200) k) FROM generate_series(1, 1000) i`,
		`VACUUM ANALYZE document_words`,
		`UPDATE documentation SET content = content || ' again' WHERE mrn IN (SELECT 'mrn://asset/issue/github/n' || i FROM generate_series(1, 200) i)`,
		`SET enable_seqscan = off`,
	} {
		_, err := conn.Exec(t.Context(), sql)
		require.NoError(t, err)
	}
	rows, err := conn.Query(t.Context(), `EXPLAIN SELECT of_id FROM document_words WHERE words @@ (SELECT to_tsquery('english', 'zebrafish')) AND of_type = 'asset' LIMIT 1000`)
	require.NoError(t, err)
	plan, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	assert.Contains(t, strings.Join(plan, "\n"), "idx_document_words")
}

func TestALongDocumentDoesNotTakeThePassagesOfOthers(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	documented(t, db, "short", "Issue 1", "github", "We paused the loyalty scheme.")
	results := []*Result{{Type: ResultTypeAsset, ID: "short"}}
	unseen := map[string][]string{"short": {"loyalty"}}
	for i := range 60 {
		id := fmt.Sprint("long", i)
		documented(t, db, id, id, "github", strings.Repeat("The loyalty scheme of a shop. ", 7000))
		results, unseen[id] = append(results, &Result{Type: ResultTypeAsset, ID: id}), []string{"loyalty"}
	}
	repo := NewPostgresRepository(db, quietRecorder{})
	repo.textLimit = time.Second
	require.NoError(t, repo.quotePassages(t.Context(), results, unseen, []string{"loyalty"}))
	quoted := 0
	for _, r := range results {
		if r.MatchedPassage != nil {
			quoted++
		}
	}
	assert.Positive(t, quoted)
	assert.Less(t, quoted, len(results), "all were read in time, so this shows nothing")
}

func TestACommonWordIsRankedInAWindowOnly(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO assets (id, name, mrn, type, providers, tags, metadata, schema, created_by, updated_at)
		SELECT 'p' || i, 'Note ' || i, 'mrn://asset/' || k || '/github/' || i, k, '{GitHub}', '{}'::text[], '{}'::jsonb, '{}'::jsonb, 'test', now()
		FROM (SELECT i, CASE WHEN i > 1200 THEN 'Issue' ELSE 'Page' END k FROM generate_series(1, 1210) i) made`)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO documentation (mrn, source, content, updated_at, open_as_of) SELECT mrn, 'run:nightly/github|github', 'orders', now(), now() FROM assets`)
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
		{"## Rewards\n\n- the ", "loyalty scheme", "the loyalty scheme"},
		{"", "loyalty\u202escheme <b>", "loyaltyscheme <b>"},
		{strings.Repeat("word ", 40), "loyalty", "…" + strings.TrimSpace(strings.Repeat("word ", 15)) + " loyalty"},
		{"See ![the ", "picture](https://a.example/b) of | it](https://a.example/c d", "See the picture of it d"},
		{"", "**  | ```", ""},
	} {
		assert.Equal(t, tc.want, passage(tc.lead, tc.text), tc.text)
	}
	assert.Len(t, []rune(passage("", strings.Repeat("ü", 1000))), maxPassage)
	near := passage(strings.Repeat("word ", 10), strings.Repeat("loyalty ", 20)+"scheme")
	assert.True(t, strings.HasSuffix(near, "scheme"), "what stands before never pushes out the words: %s", near)
}

// A page of a wiki is found once its plugin is known to leave out what only some may see, and one that says nothing of that is not.
func TestThePagesOfOpenPluginsAreFound(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	for i, plugin := range []string{"atlassian", "outline", "zendesk", "linear", "notion", "gitlab", "sharepoint", "alice:atlassian"} {
		documented(t, db, fmt.Sprint("p", i), "By "+plugin, plugin, loyalty)
	}
	repo := NewPostgresRepository(db, quietRecorder{})
	repo.textLimit = time.Minute
	resp, err := NewService(repo).Search(t.Context(), Filter{Query: "loyalty scheme"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"By atlassian", "By outline", "By zendesk", "By linear"}, names(resp.Results))
}

// What a run did not mark may be limited at its source, so it is neither found nor quoted until a run marks it.
func TestATextOpensWithTheRunThatMarksIt(t *testing.T) {
	t.Parallel()
	db := pgtest.TempDB(t)
	documented(t, db, "c1", "Refund policy", "atlassian", loyalty)
	_, err := db.Exec(t.Context(), `UPDATE documentation SET open_as_of = NULL`)
	require.NoError(t, err)
	store := assetdocs.NewPostgresRepository(db)
	repo := NewPostgresRepository(db, quietRecorder{})
	repo.textLimit = time.Minute
	svc := NewService(repo)
	const mrn, source = "mrn://asset/issue/github/c1", "run:nightly/atlassian|github"
	for _, step := range []struct {
		name string
		do   func() error
		want []string
	}{
		{"no mark", func() error { return store.ConfirmDocumentation(t.Context(), mrn, source, loyalty, false) }, nil},
		{"the mark of another text", func() error {
			return store.ConfirmDocumentation(t.Context(), mrn, source, "something else", true)
		}, nil},
		{"the mark", func() error { return store.ConfirmDocumentation(t.Context(), mrn, source, loyalty, true) }, []string{"Refund policy"}},
		{"the same again", func() error { return store.ConfirmDocumentation(t.Context(), mrn, source, loyalty, true) }, []string{"Refund policy"}},
		{"a login that can't tell any more", func() error { return store.ConfirmDocumentation(t.Context(), mrn, source, loyalty, false) }, nil},
		{"a new text with its mark", func() error {
			return store.CreateDocumentation(t.Context(), assetdocs.Documentation{MRN: mrn, Source: source, Content: loyalty + "more", MarkedOpen: true})
		}, []string{"Refund policy"}},
		{"a server of the previous release, which knows no marks", func() error {
			_, err := db.Exec(t.Context(), `UPDATE documentation SET content = $1, updated_at = now() WHERE mrn = $2`, loyalty, mrn)
			return err
		}, nil},
	} {
		require.NoError(t, step.do(), step.name)
		resp, err := svc.Search(t.Context(), Filter{Query: "loyalty"})
		require.NoError(t, err, step.name)
		assert.ElementsMatch(t, step.want, names(resp.Results), step.name)
		docs, err := store.GetDocumentation(t.Context(), mrn)
		require.NoError(t, err, step.name)
		require.Len(t, docs, 1, step.name)
		assert.Equal(t, step.want != nil, docs[0].Open(), step.name)
	}
}
