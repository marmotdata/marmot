package search

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/query"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const seedNames = `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by, updated_at)
	SELECT md5(n), n, 'mrn://asset/table/pg/' || n, CASE WHEN i % 3 = 0 THEN 'View' ELSE 'Table' END, '{PostgreSQL}', CASE WHEN i % 97 = 0 THEN '{rare}'::text[] ELSE '{}' END, 'test', '2026-01-01'::timestamptz + i * interval '1 minute'
	FROM (SELECT DISTINCT ON (n) n, i FROM (
		SELECT i, (ARRAY['orders', 'orders', 'orders', 'customers', 'refunds', 'stores'])[1 + i % 6] AS e, (ARRAY['raw_%s_%s', 'stg_%s_%s', '%s_%s', '%s.by_%s', 'stg_big_%s_%s', 'stgs-%s-%s', 'of %s %s'])[1 + i % 7] AS f FROM generate_series(1, 4200) i
	) g, LATERAL (SELECT format(f, e, (ARRAY['daily', 'day', 'v', 'weekly', 'history'])[1 + i % 5] || i / 9) AS n) names ORDER BY n, i) named`

// A search looks at the shortest names with its words instead of at every name like them, and must give what ranking every one of them gives.
func TestTheBestNamesAreFoundWithoutRankingAll(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), seedNames)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, created_by) SELECT n, n, 'mrn://asset/table/pg/x/' || n, 'Table', 'test' FROM unnest('{orders,Orders,order,stg_orders,kestrel_ledger,Kestrel}'::text[]) n;
		ANALYZE`)
	require.NoError(t, err)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for _, query := range []string{"orders", "order", "ord", "stg_orders", "stg_ord", "orders_da", "stg_big_orders", "customers", "custmers", "customrs", "ordres", "Kestrel", "kestrel_ledger", "kestrl_ledger", "big_refunds_history7", "orders-orders", "stores"} {
		for _, tags := range [][]string{nil, {"rare"}} {
			t.Run(fmt.Sprint(query, tags), func(t *testing.T) {
				rows, err := db.Query(t.Context(), `
					SELECT rank::real FROM (SELECT updated_at, entity_id, CASE WHEN lower(name) = ANY($2) THEN 100.999 ELSE word_similarity($1, name) * 100 + similarity(name, $1) END AS rank
					FROM search_index WHERE type = 'asset' AND (word_similarity($1, name) >= 0.75 OR lower(name) = ANY($2)) AND ($3::text[] IS NULL OR tags && $3)) ranked
					ORDER BY rank DESC, updated_at DESC, entity_id LIMIT 60`, query, OtherNumbers(query), tags)
				require.NoError(t, err)
				want, err := pgx.CollectRows(rows, pgx.RowTo[float32])
				require.NoError(t, err)
				var got []float32
				seen := map[string]bool{}
				for offset := 0; offset < 60; offset += 20 {
					page, err := svc.Search(t.Context(), Filter{Query: query, Types: []ResultType{ResultTypeAsset}, Tags: tags, Limit: 20, Offset: offset})
					require.NoError(t, err)
					for _, res := range page.Results {
						assert.False(t, seen[res.ID], "%s is on two pages", res.Name)
						seen[res.ID] = true
						if res.Rank >= 75 {
							got = append(got, res.Rank)
						}
					}
				}
				assert.InDeltaSlice(t, want, got, 1e-4)
			})
		}
	}
}

func TestWordsOfNamesAreKept(t *testing.T) {
	db := pgtest.TempDB(t)
	exec := func(sql string) {
		t.Helper()
		_, err := db.Exec(t.Context(), sql)
		require.NoError(t, err)
		var off int
		require.NoError(t, db.QueryRow(t.Context(), `WITH want AS (SELECT w, search_name_trgms(name), type, entity_id FROM search_index, search_name_words_of(name) w), has AS (SELECT * FROM search_name_words)
			SELECT (SELECT count(*) FROM (TABLE want EXCEPT TABLE has) a) + (SELECT count(*) FROM (TABLE has EXCEPT TABLE want) b)`).Scan(&off))
		assert.Zero(t, off, sql)
	}
	exec(seedNames)
	exec(`INSERT INTO assets (id, name, mrn, type, created_by) VALUES ('long', repeat('Aé9', 2000) || ' x', 'mrn://asset/table/pg/long', 'Table', 'test'), ('none', '---', 'mrn://asset/table/pg/none', 'Table', 'test')`)
	exec(`UPDATE assets SET name = replace(name, 'orders', 'sales')`)
	exec(`UPDATE assets SET description = 'x'`)
	exec(`DELETE FROM assets WHERE name LIKE 'stg%'`)
	exec(`INSERT INTO teams (name) VALUES ('Orders Team')`)
	exec(`DELETE FROM assets`)
}

func TestWildcardsAreOrdinaryCharacters(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, created_by) SELECT n, n, 'mrn://asset/table/pg/' || i, 'Table', 'test' FROM unnest('{_tmp,%off,a_b,axb,orders,\\server}'::text[]) WITH ORDINALITY u(n, i)`)
	require.NoError(t, err)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for query, want := range map[string][]string{"_": {"_tmp"}, "%": {"%off"}, "a_": {"a_b"}, "o%": {}, "__": {}, "%%": {}, `\`: {`\server`}, "a": {"a_b", "axb"}} {
		found, err := svc.Search(t.Context(), Filter{Query: query, Types: []ResultType{ResultTypeAsset}})
		require.NoError(t, err, query)
		names := []string{}
		for _, res := range found.Results {
			names = append(names, res.Name)
		}
		assert.ElementsMatch(t, want, names, query)
		assert.Equal(t, len(want), found.Total, query)
	}
}

func TestASearchThatRunsOutOfTimeSaysSo(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), seedNames)
	require.NoError(t, err)
	repo := NewPostgresRepository(db, quietRecorder{})
	svc := NewService(repo)
	ask := func(query string) *Response {
		t.Helper()
		found, err := svc.Search(t.Context(), Filter{Query: query, Types: []ResultType{ResultTypeAsset}})
		require.NoError(t, err)
		return found
	}
	slip := ask("customrs")
	require.NotEmpty(t, slip.Results, "a slip still finds what was meant")
	assert.False(t, slip.Incomplete)
	common := ask("orders")
	assert.Equal(t, structuredResultWindow, common.Total)
	assert.True(t, common.TotalAtLeast, "it counts no further")
	assert.False(t, common.Incomplete)
	assert.False(t, ask("big_refunds_v100").TotalAtLeast)

	repo.alikeLimit, repo.slipLimit = time.Nanosecond, time.Nanosecond
	slip = ask("customrs")
	assert.Empty(t, slip.Results)
	assert.True(t, slip.Incomplete)
	assert.True(t, slip.TotalAtLeast)
	assert.Len(t, ask("orders").Results, 20, "what is found without the rest stands")

	svc = NewService(outOfTime{})
	_, err = svc.Search(t.Context(), Filter{Query: "orders"})
	assert.ErrorIs(t, err, ErrTooSlow)
}

type outOfTime struct{ Repository }

func (outOfTime) Search(context.Context, Filter) ([]*Result, int, *Facets, Searched, error) {
	return nil, 0, nil, Searched{}, fmt.Errorf("executing unified search: %w", context.DeadlineExceeded)
}

// Another order than the best first is of everything that matches, not of the names that match best.
func TestAnotherOrderIsOfEveryMatch(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), seedNames)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO metrics_timeseries (metric_name, metric_type, labels, hour, day, total_sum)
		SELECT 'asset_views_total', 'counter', jsonb_build_object('asset_id', id), date_trunc('hour', now()), CURRENT_DATE, 1 + length(name) % 7 FROM assets WHERE name LIKE '%9'; ANALYZE`)
	require.NoError(t, err)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for _, query := range []string{"orders", "stg", "ord", "customrs", "st"} {
		matches := `word_similarity($1, name) >= 0.6`
		if query == "st" {
			matches = `lower(name) LIKE $1 || '%'`
		}
		for sort, order := range map[Sort]string{SortUpdated: "updated_at DESC, entity_id", SortName: "lower(name), entity_id", SortPopular: "COALESCE(views, 0) DESC, updated_at DESC, entity_id"} {
			t.Run(fmt.Sprint(query, " ", sort), func(t *testing.T) {
				rows, err := db.Query(t.Context(), `SELECT entity_id FROM search_index LEFT JOIN (SELECT labels->>'asset_id' id, total_sum AS views FROM metrics_timeseries) v ON id = entity_id WHERE type = 'asset' AND (`+matches+`) ORDER BY `+order+` LIMIT 60`, query)
				require.NoError(t, err)
				want, err := pgx.CollectRows(rows, pgx.RowTo[string])
				require.NoError(t, err)
				require.NotEmpty(t, want)
				got := []string{}
				for offset := 0; offset < 60; offset += 20 {
					page, err := svc.Search(t.Context(), Filter{Query: query, Types: []ResultType{ResultTypeAsset}, Sort: sort, Limit: 20, Offset: offset})
					require.NoError(t, err)
					for _, res := range page.Results {
						got = append(got, res.ID)
					}
				}
				assert.Equal(t, want, got)
			})
		}
	}
}

func TestCountsThatStopSaySoAndHideNoValue(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), seedNames)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO glossary_terms (name, definition) SELECT 'The long name of term ' || i || ' about orders', 'x' FROM generate_series(1, 12) i;
		INSERT INTO assets (id, name, mrn, type, providers, tags, created_by) VALUES ('dash', 'a dashboard of all the numbers there are about orders', 'mrn://asset/dashboard/looker/x', 'Dashboard', '{Looker}', '{seldom}', 'test')`)
	require.NoError(t, err)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	kinds := []ResultType{ResultTypeAsset, ResultTypeGlossary, ResultTypeTeam}
	found, err := svc.Search(t.Context(), Filter{Query: "orders", Types: kinds})
	require.NoError(t, err)
	assert.True(t, found.TotalAtLeast)
	assert.Equal(t, 12, found.Facets.Types[ResultTypeGlossary])
	assert.Equal(t, []ResultType{ResultTypeAsset}, found.Facets.TypesAtLeast)
	assert.NotContains(t, found.Facets.Types, ResultTypeTeam)
	for value, values := range map[string][]FacetValue{"Dashboard": found.Facets.AssetTypes, "Looker": found.Facets.Providers, "seldom": found.Facets.Tags} {
		assert.Contains(t, values, FacetValue{Value: value, AtLeast: true})
		for _, v := range values {
			assert.True(t, v.AtLeast, v.Value)
		}
	}
	few, err := svc.Search(t.Context(), Filter{Query: "seldom", Types: kinds})
	require.NoError(t, err)
	assert.False(t, few.TotalAtLeast)
	assert.Empty(t, few.Facets.TypesAtLeast)
	assert.Equal(t, []FacetValue{{Value: "Dashboard", Count: 1}}, few.Facets.AssetTypes)
}

// While the words are first filled in, a name can change or go. Its words must be those it has in the end.
func TestNamesThatChangeDuringTheFill(t *testing.T) {
	data, err := os.ReadFile("../../store/postgres/migrations/000157_search_name_words_backfill.sql")
	require.NoError(t, err)
	fill := regexp.MustCompile(`(?s)\nDO \$\$.*?\n\$\$;`).FindString(string(data))
	require.NotEmpty(t, fill)
	db := pgtest.TempDB(t)
	_, err = db.Exec(t.Context(), seedNames)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `TRUNCATE search_name_words`)
	require.NoError(t, err)

	saving, err := db.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = saving.Rollback(context.Background()) }()
	_, err = saving.Exec(t.Context(), `UPDATE assets SET name = 'moved ' || name || ' walrus' WHERE name LIKE '%7'`)
	require.NoError(t, err)
	_, err = saving.Exec(t.Context(), `DELETE FROM assets WHERE name LIKE '%8'`)
	require.NoError(t, err)
	filled := make(chan error, 1)
	go func() {
		_, err := db.Exec(context.Background(), fill)
		filled <- err
	}()
	require.Eventually(t, func() bool {
		var waits bool
		return db.QueryRow(t.Context(), `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database() AND query LIKE '%name_words_until%' AND wait_event_type = 'Lock')`).Scan(&waits) == nil && waits
	}, time.Minute, 20*time.Millisecond, "the fill waits for the save")
	require.NoError(t, saving.Commit(t.Context()))
	require.NoError(t, <-filled)
	var missing, left int
	require.NoError(t, db.QueryRow(t.Context(), `WITH want AS (SELECT w, search_name_trgms(name), type, entity_id FROM search_index, search_name_words_of(name) w), has AS (SELECT * FROM search_name_words)
		SELECT (SELECT count(*) FROM (TABLE want EXCEPT TABLE has) a), (SELECT count(*) FROM (TABLE has EXCEPT TABLE want) b)`).Scan(&missing, &left))
	assert.Zero(t, missing)
	assert.Zero(t, left)
}

// One or two letters with a filter are looked for in every name, whatever the filter leaves.
func TestTheStartOfAWordWithAFilter(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), seedNames)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO glossary_terms (name, definition) VALUES ('Stock', 'x'), ('Stage', 'x')`)
	require.NoError(t, err)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for _, query := range []string{"st", "o", "k"} {
		var want int
		require.NoError(t, db.QueryRow(t.Context(), `SELECT count(*) FROM search_index WHERE type = 'asset' AND 'rare' = ANY(tags) AND lower(name) LIKE $1 || '%'`, query).Scan(&want))
		found, err := svc.Search(t.Context(), Filter{Query: query, Types: []ResultType{ResultTypeAsset}, Tags: []string{"rare"}})
		require.NoError(t, err, query)
		assert.Equal(t, min(want, structuredResultWindow), found.Total, query)
		assert.Len(t, found.Results, min(want, 20), query)
		assert.False(t, found.Incomplete, query)
	}
	found, err := svc.Search(t.Context(), Filter{Query: "st", Types: []ResultType{ResultTypeAsset, ResultTypeGlossary}})
	require.NoError(t, err)
	assert.True(t, found.TotalAtLeast)
	assert.Equal(t, 2, found.Facets.Types[ResultTypeGlossary])
}

// A page that moves documents up and one that does not are put together from the same order, or a row at their border comes twice.
func TestRowsThatRankTheSameComeInOneOrder(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, created_by, updated_at) VALUES
		('older', 'one', 'mrn://asset/page/x/one', 'Page', 'test', '2026-01-01'), ('newer', 'two', 'mrn://asset/page/x/two', 'Page', 'test', '2026-01-02')`)
	require.NoError(t, err)
	repo := NewPostgresRepository(db, quietRecorder{})
	// Less 1 they are the same number, unless it is kept with more digits than a rank has
	ranks := []float32{0.010000002, 0.01}
	require.NotEqual(t, ranks[0], ranks[1])
	for _, places := range [][]int{nil, {9, 10}} {
		page, err := repo.page(t.Context(), Filter{Types: []ResultType{ResultTypeAsset}, Limit: 20, alike: true, texts: foundTexts{ids: []string{"older", "newer"}, ranks: ranks, places: places}}, &query.Query{FreeText: "ledger"})
		require.NoError(t, err)
		assert.Equal(t, []string{"two", "one"}, names(page), "places %v", places)
	}
}

// Few names that start with the letters pass the filter, so the newest rows must not be read until a page of them does.
func TestTheStartOfAWordInAnotherOrderIsFoundByItsIndex(t *testing.T) {
	for _, sort := range []Sort{SortName, SortUpdated, SortPopular} {
		arms, _ := textArms("st", nil, foundTexts{}, true)
		for _, arm := range sortedArms(arms, sort, true) {
			if arm.sorted {
				assert.NotRegexp(t, `(^|, )(updated_at DESC|lower\(name\)),`, arm.order)
			}
		}
	}
}

// A name with hyphens in it is a name, whatever system wrote slashes before it. A hyphen at the start of a word still leaves the word out.
func TestANameWithHyphensIsFoundByIt(t *testing.T) {
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, created_by) SELECT n, n, 'mrn://asset/x/y/' || replace(n, '/', '-'), 'Service', 'test'
		FROM unnest('{home/flux-system/home-ops,home/data/victoria-metrics,home/monitoring/loki,stgs-orders-daily,home ops handbook,checkout web}'::text[]) n`)
	require.NoError(t, err)
	svc := NewService(NewPostgresRepository(db, quietRecorder{}))
	for query, want := range map[string][]string{
		"home-ops":          {"home/flux-system/home-ops", "home ops handbook"},
		"victoria-metrics":  {"home/data/victoria-metrics"},
		"flux-system":       {"home/flux-system/home-ops"},
		"stgs-orders-daily": {"stgs-orders-daily"},
		"home-metrics-none": nil,
		"checkout -web":     nil,
	} {
		t.Run(query, func(t *testing.T) {
			res, err := svc.Search(t.Context(), Filter{Query: query, Types: []ResultType{ResultTypeAsset}, Limit: 10})
			require.NoError(t, err)
			var got []string
			for _, r := range res.Results {
				got = append(got, r.Name)
			}
			assert.ElementsMatch(t, want, got)
			assert.Equal(t, len(want), res.Total)
		})
	}

	// One that is still being typed is searched by likeness, as any other word is, and the names that go on from it come first
	res, err := svc.Search(t.Context(), Filter{Query: "Home-Op", Types: []ResultType{ResultTypeAsset}, Limit: 2})
	require.NoError(t, err)
	require.Len(t, res.Results, 2)
	assert.ElementsMatch(t, []string{"home/flux-system/home-ops", "home ops handbook"}, []string{res.Results[0].Name, res.Results[1].Name})
}
