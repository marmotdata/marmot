package search

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetsignal"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/query"
	"github.com/rs/zerolog/log"
)

const (
	// DefaultSearchTimeout prevents runaway queries from exhausting connections
	DefaultSearchTimeout = 10 * time.Second

	// alikeLimit is how long a search that has found something may go on looking for names that are only a little like its text, or counting them, and slipLimit how long one that has found nothing may, as then somebody has most likely mistyped.
	alikeLimit = time.Second
	slipLimit  = 5 * time.Second

	// Maximum results for facet aggregations
	maxFacetResults = 50
)

type Repository interface {
	Search(ctx context.Context, filter Filter) ([]*Result, int, *Facets, Searched, error)
	GetMetadata(ctx context.Context, resultType ResultType, ids []string) (map[string]map[string]interface{}, error)
}

type PostgresRepository struct {
	db       *pgxpool.Pool
	recorder metrics.Recorder
	signals  *assetsignal.Service
	// passagePlaces is what the package's passagePlaces says, but in tests.
	passagePlaces []int
	// textLimit is what the package's textLimit says, but in tests.
	textLimit time.Duration
	// alikeLimit and slipLimit are what the package's say, but in tests.
	alikeLimit, slipLimit time.Duration
}

func NewPostgresRepository(db *pgxpool.Pool, recorder metrics.Recorder) *PostgresRepository {
	return &PostgresRepository{
		db:       db,
		recorder: recorder,
		signals:  assetsignal.New(db),

		passagePlaces: passagePlaces,
		textLimit:     textLimit,
		alikeLimit:    alikeLimit,
		slipLimit:     slipLimit,
	}
}

// orderBy returns the ORDER BY list for the filter's sort, or the given relevance order when the sort is relevance or unknown. Every order ends on entity_id so pages never overlap.
func orderBy(sort Sort, relevance string) string {
	switch sort {
	case SortName:
		return "lower(name) ASC, entity_id ASC"
	case SortUpdated:
		return "updated_at DESC NULLS LAST, entity_id ASC"
	case SortPopular:
		return "COALESCE(pv.views, 0) DESC, updated_at DESC NULLS LAST, entity_id ASC"
	}
	return relevance + ", entity_id ASC"
}

// popularJoin joins each row to its asset's recent views when sorting by popularity, as the pv relation orderBy refers to.
func popularJoin(sort Sort) string {
	if sort != SortPopular {
		return ""
	}
	return " LEFT JOIN (" + assetsignal.ViewsSQL + ") pv ON type = 'asset' AND pv.asset_id = entity_id "
}

// steady makes Postgres read a table in the same way each time, for one transaction. Of a word that matches much of a catalog a search looks at the first structuredResultWindow rows only, and every page of its results must be cut from the same ones. Sorting all that match would do as well but takes a hundred milliseconds and more. $1 is how much like a text a name must be for %>.
const steady = `SELECT set_config('plan_cache_mode', 'force_custom_plan', true), set_config('max_parallel_workers_per_gather', '0', true), set_config('synchronize_seqscans', 'off', true), set_config('pg_trgm.word_similarity_threshold', $1, true)`

// alikeName is how much like a text the names are that a search goes on to when better matches don't fill its page.
const alikeName = 0.6

// openTimeout is what a search that did not count every match may take to say what else there is to filter by.
const openTimeout = time.Second

// sendSteady sends a query along with steady, in one round trip. The query's rows are the next result of the batch. A limit of 0 is none but the server's own.
func (r *PostgresRepository) sendSteady(ctx context.Context, sql string, params []any, limit time.Duration, alike bool) pgx.BatchResults {
	batch := &pgx.Batch{}
	if limit > 0 {
		batch.Queue(`SELECT set_config('statement_timeout', $1, true)`, fmt.Sprint(max(1, limit.Milliseconds())))
	}
	likeness := nearName
	if alike {
		likeness = alikeName
	}
	batch.Queue(steady, fmt.Sprint(likeness))
	batch.Queue(sql, params...)
	results := r.db.SendBatch(ctx, batch)
	if limit > 0 {
		_, _ = results.Exec()
	}
	_, _ = results.Exec() // an error here comes back from the query too
	return results
}

// ranOut reports whether an error is a search running out of its time, here or in Postgres, whose code for it is 57014.
func ranOut(err error) bool {
	var pg *pgconn.PgError
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &pg) && pg.Code == "57014"
}

// Search performs a unified search across all entity types using the search_index table.
// It routes queries to optimized paths based on query characteristics.
func (r *PostgresRepository) Search(ctx context.Context, filter Filter) ([]*Result, int, *Facets, Searched, error) {
	start := time.Now()

	ctx, cancel := context.WithTimeout(ctx, DefaultSearchTimeout)
	defer cancel()

	kindFilters := extractKindFilters(filter.Query)
	if len(kindFilters) > 0 {
		if len(kindFilters) == 1 && kindFilters[0] == "__CONTRADICTION__" {
			return []*Result{}, 0, emptyFacets(), Searched{}, nil
		}
		filter.Types = kindFilters
	}
	filter = filter.withVisibleTypes()
	if len(filter.Types) == 0 {
		return []*Result{}, 0, emptyFacets(), Searched{}, nil
	}
	var err error
	if !filter.EveryAsset {
		if filter.HiddenAssets, err = r.MirrorAssets(ctx); err != nil {
			r.recorder.RecordDBQuery(ctx, "unified_search", time.Since(start), false)
			return nil, 0, nil, Searched{}, err
		}
	}

	searchQuery := stripKindFilter(filter.Query)

	parser := query.NewParser()
	parsedQuery, err := parser.Parse(searchQuery)
	if err != nil {
		parsedQuery = &query.Query{FreeText: searchQuery}
	}
	if slices.Contains(filter.Types, ResultTypeAsset) && !filter.EveryAsset {
		if filter.fold, err = r.foldFor(ctx, parsedQuery.GetFreeText(), filter, parsedQuery); err != nil {
			r.recorder.RecordDBQuery(ctx, "unified_search", time.Since(start), false)
			return nil, 0, nil, Searched{}, err
		}
	}

	var results []*Result
	// Only the best matches can do without the names that are a little like the text
	filter.alike = !filter.byRelevance()
	listing := classifyQuery(parsedQuery.GetFreeText()) == queryTypeEmpty
	if filter.alike && !listing && slices.Contains(filter.Types, ResultTypeAsset) {
		// Another order reads everything that matches, which is dear enough to do once, so the documents are found before it
		filter.texts = r.findTexts(ctx, parsedQuery.GetFreeText(), filter, parsedQuery, false)
	}
	// Documents move what comes after them down, so a page also needs what stands just before it without them
	var places []int
	if !listing && slices.Contains(filter.Types, ResultTypeAsset) {
		places = r.placesFor(parsedQuery.GetFreeText(), filter)
	}
	lead := min(filter.Offset, len(places))
	filter.Offset, filter.Limit = filter.Offset-lead, filter.Limit+lead
	if listing && filter.Part == PartCounts {
		results = []*Result{}
	} else {
		results, err = r.page(ctx, filter, parsedQuery)
	}
	searched := Searched{}
	text := parsedQuery.GetFreeText()
	if kind, _, _, _, _ := wordsOf(text); err == nil && !listing && kind == queryTypeFuzzy && !filter.alike && len(results) < filter.Limit {
		// Names that are only a little like the word are many and dear to rank, so they wait until the rest leaves room on the page
		limit := r.alikeLimit
		if len(results) == 0 {
			limit = r.slipLimit
		}
		filter.alike, filter.texts.limit = true, limit
		more, late := r.page(ctx, filter, parsedQuery)
		filter.texts.limit = 0
		switch {
		case late == nil:
			results = more
		case ranOut(late):
			log.Warn().Err(late).Msg("A search answers without the names that are only a little like its text, as they could not be read in time")
			filter.alike, searched.Incomplete = false, true
		default:
			err = late
		}
	}
	filter.Offset, filter.Limit = filter.Offset+lead, filter.Limit-lead
	before := results[:min(lead, len(results))]
	results = results[len(before):]
	if err == nil && !listing && filter.byRelevance() && slices.Contains(filter.Types, ResultTypeAsset) && (filter.Part != PartResults || len(results) < filter.Limit || len(places) > 0) {
		// A page that is full without documents only needs their number, which is not worth waiting for
		full := len(results) >= filter.Limit && len(places) == 0
		filter.texts = r.findTexts(ctx, parsedQuery.GetFreeText(), filter, parsedQuery, full)
		filter.texts.places = places
		switch {
		case full || len(filter.texts.ids) == 0:
		case len(places) > 0 && len(results) >= filter.Limit:
			// A full page of names can do without the documents. Yet a page that has them moved up and the next one that does not would repeat or leave out what they moved, so this waits longer than the little it needs
			if best, late := r.bestTexts(ctx, r.alikeLimit, filter, parsedQuery); late == nil {
				results = lifted(slices.Concat(before, results), best, places, filter)
			} else {
				log.Debug().Err(late).Msg("A search lists documents after everything else, as they could not be moved up in time")
			}
		default:
			placed, late := r.page(ctx, filter, parsedQuery)
			switch {
			case late == nil:
				results = placed
			case ranOut(late) && len(results) > 0:
				searched.Incomplete = true
			default:
				err = late
			}
		}
	}
	if err != nil {
		r.recorder.RecordDBQuery(ctx, "unified_search", time.Since(start), false)
		return nil, 0, nil, Searched{}, err
	}

	if filter.Part == PartResults {
		r.NameMatchedColumns(ctx, text, results)
		r.recorder.RecordDBQuery(ctx, "unified_search", time.Since(start), true)
		searched.Documents = filter.texts.searched
		return results, 0, nil, searched, nil
	}
	facets, total, err := r.count(ctx, text, filter, parsedQuery, &searched)
	counted := err == nil
	if err != nil && ranOut(err) && len(results) > 0 {
		log.Warn().Err(err).Msg("A search answers without its counts, as they could not be read in time")
		facets, total, err = emptyFacets(), filter.Offset+len(results), nil
		searched.Incomplete = true
	}
	if err != nil {
		r.recorder.RecordDBQuery(ctx, "unified_search", time.Since(start), false)
		return nil, 0, nil, Searched{}, fmt.Errorf("building facets: %w", err)
	}

	r.NameMatchedColumns(ctx, parsedQuery.GetFreeText(), results)

	r.recorder.RecordDBQuery(ctx, "unified_search", time.Since(start), true)
	searched.Documents = filter.texts.searched
	searched.TotalAtLeast = searched.TotalAtLeast || searched.Incomplete || total >= structuredResultWindow && (!listing || parsedQuery.HasStructuredFilters())
	if counted && searched.TotalAtLeast {
		r.openFacets(ctx, text, filter, parsedQuery, facets)
	}
	return results, total, facets, searched, nil
}

// count is buildFacetsParallel, which for a text looks for the names that are only a little like it as long as alikeLimit allows and then counts without them.
func (r *PostgresRepository) count(ctx context.Context, text string, filter Filter, parsedQuery *query.Query, searched *Searched) (*Facets, int, error) {
	if kind, _, _, _, _ := wordsOf(text); kind == queryTypeFuzzy && !searched.Incomplete {
		filter.alike, filter.texts.limit = true, r.alikeLimit
		facets, total, err := r.buildFacetsParallel(ctx, text, filter, parsedQuery)
		if !ranOut(err) {
			return facets, total, err
		}
		searched.TotalAtLeast = true
	}
	filter.alike, filter.texts.limit = false, 0
	return r.buildFacetsParallel(ctx, text, filter, parsedQuery)
}

// bestTexts reads the results that go to the places documents have, within a limit. They do not depend on what else matches, so that is not read again.
func (r *PostgresRepository) bestTexts(ctx context.Context, limit time.Duration, filter Filter, parsedQuery *query.Query) ([]*Result, error) {
	// As in readTexts, Postgres itself keeps to the limit and the context is for what comes before it
	ctx, cancel := context.WithTimeout(ctx, limit+r.textLimit)
	defer cancel()
	arms, params := textArms(parsedQuery.GetFreeText(), nil, filter.texts, false)
	texts := arms[len(arms)-1]
	whereClauses, params, _ := r.buildFilterClauses(filter, parsedQuery, params, len(params))
	fold, params := foldClause(filter.fold, params)
	return r.read(ctx, fmt.Sprintf(`
		SELECT type, entity_id, name, description, url_path, (%s)::real AS rank,
		       updated_at, asset_type, primary_provider, providers, tags, mrn, created_by, created_at
		%s
		ORDER BY rank DESC, updated_at DESC, entity_id LIMIT %d`, texts.rank, texts.rows(strings.Join(whereClauses, " AND "), fold, nil, ""), len(filter.texts.places)), params, max(limit, time.Millisecond), filter.alike)
}

// lifted is a page with the best documents at their places. others are the results without them, from as many before the page as there are places, or from the first one.
func lifted(others, texts []*Result, places []int, filter Filter) []*Result {
	from := max(0, filter.Offset-len(places))
	page := make([]*Result, 0, filter.Limit)
	for at := filter.Offset; at < filter.Offset+filter.Limit; at++ {
		before := 0
		for before < len(texts) && places[before]-1 < at {
			before++
		}
		if before < len(texts) && places[before]-1 == at {
			page = append(page, texts[before])
			continue
		}
		page = append(page, others[at-before-from])
	}
	return page
}

// page reads the results that a filter asks for.
func (r *PostgresRepository) page(ctx context.Context, filter Filter, parsedQuery *query.Query) ([]*Result, error) {
	sqlQuery, params := r.buildOptimizedSearchQuery(parsedQuery.GetFreeText(), filter, parsedQuery)
	return r.read(ctx, sqlQuery, params, filter.texts.limit, filter.alike)
}

// read runs a query for results.
func (r *PostgresRepository) read(ctx context.Context, sql string, params []any, limit time.Duration, alike bool) ([]*Result, error) {
	batch := r.sendSteady(ctx, sql, params, limit, alike)
	defer func() { _ = batch.Close() }()
	rows, err := batch.Query()
	if err != nil {
		return nil, fmt.Errorf("executing unified search: %w", err)
	}
	results, err := r.scanSearchResults(rows)
	if err != nil {
		return nil, fmt.Errorf("scanning search results: %w", err)
	}
	// Gives the connection back before the next query asks for one
	if err := batch.Close(); err != nil {
		return nil, fmt.Errorf("reading search results: %w", err)
	}
	return results, nil
}

// queryType determines which search strategy to use
type queryType int

const (
	queryTypeEmpty queryType = iota
	queryTypeExact
	queryTypePrefix
	queryTypeFuzzy
	queryTypeFullText
)

// besideQuote is the dot of a name copied from SQL, as in "shop"."marts" or shop."marts", which the parser of queries sets apart.
var besideQuote = regexp.MustCompile("[\"`]\\s*\\.\\s*[\"`]?|\\.\\s*[\"`]")

// levelName is a level of a name in a path.
var levelName = regexp.MustCompile(`^([\p{L}\p{N}_][\p{L}\p{N}_-]*)?\p{L}[\p{L}\p{N}_-]*$|^\d{3,}$`)

// searchOperatorChars send a query to full-text search with websearch_to_tsquery semantics.
const searchOperatorChars = "\"'*?+-|&()~:"

// hyphenated is one name with hyphens in it, such as home-ops. A hyphen before a word leaves the word out.
var hyphenated = regexp.MustCompile(`^[\p{L}\p{N}_]+(-[\p{L}\p{N}_]+)+$`)

// classifyQuery determines the optimal search strategy based on query characteristics
func classifyQuery(q string) queryType {
	q = strings.TrimSpace(q)
	if q == "" {
		return queryTypeEmpty
	}

	words := strings.Fields(q)
	hasSpecialChars := strings.ContainsAny(q, searchOperatorChars) && !hyphenated.MatchString(q)

	if len(q) <= 2 {
		return queryTypePrefix
	}

	if len(words) > 1 || hasSpecialChars {
		return queryTypeFullText
	}

	return queryTypeFuzzy
}

// buildOptimizedSearchQuery lists what a search without text covers, or what its text matches.
func (r *PostgresRepository) buildOptimizedSearchQuery(searchQuery string, filter Filter, parsedQuery *query.Query) (string, []interface{}) {
	if classifyQuery(searchQuery) == queryTypeEmpty {
		return r.buildListingQuery(filter, parsedQuery)
	}
	return r.buildTextSearchQuery(searchQuery, filter, parsedQuery)
}

// buildListingQuery handles empty queries with filters and sorts by recency.
func (r *PostgresRepository) buildListingQuery(filter Filter, parsedQuery *query.Query) (string, []interface{}) {
	var params []interface{}
	paramCount := 0

	whereClauses, params, _ := r.buildFilterClauses(filter, parsedQuery, params, paramCount)
	if fold, folded := foldClause(filter.fold, params); fold != "" {
		whereClauses, params = append(whereClauses, fold), folded
	}
	paramCount = len(params)

	whereSQL := ""
	if len(whereClauses) > 0 {
		whereSQL = "WHERE " + strings.Join(whereClauses, " AND ")
	}

	paramCount++
	limitParam := paramCount
	paramCount++
	offsetParam := paramCount
	params = append(params, filter.Limit, filter.Offset)

	canUseIndexSort := r.canUseIndexedSort(parsedQuery, filter)

	order := orderBy(filter.Sort, "updated_at DESC")
	join := popularJoin(filter.Sort)

	if canUseIndexSort {
		sqlQuery := fmt.Sprintf(`
			SELECT
				type, entity_id, name, description, url_path,
				0.0::real as rank,
				updated_at, asset_type, primary_provider, providers, tags, mrn, created_by, created_at
			FROM search_index%s
			%s
			ORDER BY %s
			LIMIT $%d OFFSET $%d
		`, join, whereSQL, order, limitParam, offsetParam)
		return sqlQuery, params
	}

	if parsedQuery.HasStructuredFilters() || len(filter.Tags) > 0 || len(filter.Owners) > 0 {
		sqlQuery := fmt.Sprintf(`
			SELECT
				type, entity_id, name, description, url_path,
				0.0::real as rank,
				updated_at, asset_type, primary_provider, providers, tags, mrn, created_by, created_at
			FROM (
				SELECT entity_id, type, name, description, url_path,
				       updated_at, asset_type, primary_provider, providers, tags, mrn, created_by, created_at
				FROM search_index
				%s
				LIMIT %d
			) candidates%s
			ORDER BY %s
			LIMIT $%d OFFSET $%d
		`, whereSQL, structuredResultWindow, join, order, limitParam, offsetParam)
		return sqlQuery, params
	}

	// Simple filters (types, asset_types, providers from API params) or no filters
	// These can use existing indexes effectively
	sqlQuery := fmt.Sprintf(`
		SELECT
			type, entity_id, name, description, url_path,
			0.0::real as rank,
			updated_at, asset_type, primary_provider, providers, tags, mrn, created_by, created_at
		FROM search_index%s
		%s
		ORDER BY %s
		LIMIT $%d OFFSET $%d
	`, join, whereSQL, order, limitParam, offsetParam)

	return sqlQuery, params
}

// canUseIndexedSort checks if the filter combination can use a composite index
// that covers both the filter predicate AND the sort order (updated_at DESC).
// This avoids expensive in-memory sorts for high-cardinality matches.
func (r *PostgresRepository) canUseIndexedSort(parsedQuery *query.Query, filter Filter) bool {
	// Check if query can use composite index (single @type or @provider exact match)
	if len(filter.Owners) > 0 {
		return false
	}
	if parsedQuery != nil && parsedQuery.CanUseCompositeIndex() && len(filter.Tags) == 0 {
		return true
	}

	// API-level AssetTypes filter (single value) can use composite index
	if parsedQuery != nil && !parsedQuery.HasStructuredFilters() && len(filter.AssetTypes) == 1 && len(filter.Tags) == 0 {
		return true
	}

	// Unfiltered queries can use idx_search_index_updated_at_browse
	// Note: selecting all 4 entity types is functionally equivalent to no type filter
	allTypesSelected := len(filter.Types) == 4
	noTypeFilter := len(filter.Types) == 0 || allTypesSelected
	if (parsedQuery == nil || !parsedQuery.HasStructuredFilters()) &&
		noTypeFilter && len(filter.AssetTypes) == 0 &&
		len(filter.Providers) == 0 && len(filter.Tags) == 0 {
		return true
	}

	return false
}

// nearName is how much like the word a name must be to go before every match in the text. Below it a name shares only part of the word, as pages does with wages.
const nearName = 0.75

// OtherNumbers guesses the plural and the singular of a word by how English spells them. A guess that is no word does no harm, as it is only compared with whole names, but two letters left of a word such as gps are more often another name than its singular.
func OtherNumbers(word string) []string {
	w := strings.ToLower(word)
	forms := []string{w + "s", w + "es"}
	if one, ok := strings.CutSuffix(w, "y"); ok {
		forms = append(forms, one+"ies")
	}
	if one, ok := strings.CutSuffix(w, "s"); ok {
		forms = append(forms, one)
	}
	if one, ok := strings.CutSuffix(w, "es"); ok {
		forms = append(forms, one)
	}
	if one, ok := strings.CutSuffix(w, "ies"); ok {
		forms = append(forms, one+"y")
	}
	return slices.DeleteFunc(forms, func(form string) bool { return len(form) < 3 })
}

// textArm is one way a row can match a search's text.
type textArm struct {
	from, where string
	// named, in place of from, is where the arm reads the names it looks at, shortest first. narrowed says that the search has filters that may leave few of them.
	named    string
	narrowed bool
	// few is a condition that holds when the filters leave so little that it is quicker to look through that than through the names.
	few string
	// sorted says that order is the order a search asks for.
	sorted bool
	// order says which rows an arm looks at first when more match than its window holds. The arm reads them in this order from an index.
	order string
	// again is set for an arm that can come upon the rows of the name arms before it. It is only looked at while those have too few rows that rank as high as enough, which nothing of this arm goes before.
	again  bool
	enough float64
	// but leaves out what an earlier arm has. It is checked last, on the rows that match everything else: comparing a name or a text costs more than any filter.
	but string
	// rank orders what matched, where a row of an earlier arm goes before those of a later one.
	rank string
	// windowed says that the arm looks at a window of rows before ranking, as a common word can match most of a catalog, and below is the rank that they all stay under.
	windowed bool
	below    int
}

// wordsOf reads a search's text: how to match names by it, the name it asks for where it is one written in full, the function and the text that make its tsquery, and the function that ranks by it.
func wordsOf(searchQuery string) (kind queryType, asked, fn, text, ranker string) {
	kind = classifyQuery(searchQuery)
	if name := FullName(searchQuery); name != "" {
		searchQuery, kind = name, queryTypeFuzzy
	}
	switch kind {
	case queryTypePrefix:
		return kind, searchQuery, "websearch_to_tsquery", searchQuery, "ts_rank"
	case queryTypeFuzzy:
		return kind, searchQuery, "to_tsquery", prefixQuery(searchQuery), "ts_rank"
	}
	fn, text = fullTextQuery(searchQuery)
	// Slower, and worth it for several words: it puts those side by side before those far apart
	return kind, searchQuery, fn, text, "ts_rank_cd"
}

// nameWord is what search_name_words has as a word of a name.
var nameWord = regexp.MustCompile(`[\p{L}\p{N}]+`)

// nameWalk is how many names with a word a search with filters looks through, shortest first, for structuredResultWindow that pass them.
const nameWalk = 20 * structuredResultWindow

// likeEscaper has a text stand for itself in a LIKE.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// heldArms are the names that hold every word of a text, and those that hold a word starting with its last one, as somebody may still be typing it. Of the names with a word the shortest are the most like it, so they are read in that order from search_name_words. add gives the place of a parameter. Without types there are none, for who only wants to know what matches.
func heldArms(text, name string, types []ResultType, add func(any) string) []textArm {
	var words []string
	letters := 0
	for _, w := range nameWord.FindAllString(strings.ToLower(text), -1) {
		if !slices.Contains(words, w) {
			words, letters = append(words, w), letters+len([]rune(w))+1
		}
	}
	if len(words) == 0 || len(types) == 0 {
		return nil
	}
	kinds, last := add(resultTypesToStrings(types)), len(words)-1
	// Every name must hold the words before the last one, which are looked up by their index whichever is the rarer
	from, where := "", ""
	places := make([]string, len(words))
	for i, w := range words {
		places[i] = add(w)
	}
	for i, w := range places[:last] {
		if i == 0 {
			from, where = "search_name_words w0", "w0.word = "+w+" AND w0.of_type = ANY("+kinds+")"
			continue
		}
		from += fmt.Sprintf(" JOIN search_name_words w%[1]d ON w%[1]d.word = %[2]s AND w%[1]d.trgms = w0.trgms AND w%[1]d.of_type = w0.of_type AND w%[1]d.of_id = w0.of_id", i, w)
	}
	whole, start := "", ""
	if last == 0 {
		of := "FROM search_name_words w0 WHERE w0.of_type = ANY(" + kinds + ") AND w0.word "
		whole, start = of+"= "+places[0], of+"LIKE "+places[0]+" || '%'"
	} else {
		same := " AND l.trgms = w0.trgms AND l.of_type = w0.of_type AND l.of_id = w0.of_id"
		whole = "FROM " + from + " JOIN search_name_words l ON l.word = " + places[last] + same + " WHERE " + where
		start = "FROM " + from + " WHERE " + where + " AND EXISTS (SELECT 1 FROM search_name_words l WHERE l.word LIKE " + places[last] + " || '%'" + same + ")"
	}
	arm := func(held string) textArm {
		return textArm{
			named: held,
			// A name may have changed while its words were first filled in
			where: name, order: "trgms, of_type, of_id", windowed: true,
		}
	}
	// A text of n three-letter pieces shares all but its end with a name that goes on after it
	enough := math.Floor(100*100*float64(letters-1)/float64(letters)) / 100
	starting := arm(start)
	starting.again, starting.enough = true, enough
	return []textArm{arm(whole), starting}
}

// textArms are the ways a row can match a search's text, best first, and the parameters they use. No row is in two of them. The list of results and its counts both use them, so they never disagree about what matched. How much like the text a name must be for %> is set by sendSteady. whole has every row that a name matches by taken, as another order than the best first needs.
func textArms(searchQuery string, types []ResultType, texts foundTexts, whole bool) ([]textArm, []any) {
	const likeness = "word_similarity($1, name)"
	var name, tsquery string
	var names []textArm
	var params []any
	add := func(v any) string {
		params = append(params, v)
		return fmt.Sprintf("$%d", len(params))
	}
	kind, searchQuery, fn, text, ranker := wordsOf(searchQuery)
	switch kind {
	case queryTypePrefix:
		asked := strings.ToLower(searchQuery)
		params = []any{asked, text, likeEscaper.Replace(asked) + "%"}
		tsquery = fn + "('english', $2)"
		name = "lower(name) LIKE $3"
		if whole {
			names = []textArm{{from: "search_index", where: "(lower(name) = $1 OR " + name + ")", rank: "CASE WHEN lower(name) = $1 THEN 1000.0 ELSE 500.0 END"}}
			break
		}
		// Half a catalog can start with a letter, and of names that all rank the same the newest go first
		names = []textArm{
			{from: "search_index", where: "lower(name) = $1", rank: "1000.0"},
			{from: "search_index", where: name + " AND lower(name) <> $1", rank: "500.0", order: "updated_at DESC, entity_id", windowed: true},
		}
	case queryTypeFuzzy:
		params = []any{searchQuery, text, OtherNumbers(searchQuery)}
		tsquery = fn + "('english', $2)"
		name = "(name %> $1 OR lower(name) = ANY($3))"
		// The word itself ranks 101 and its plural just after it, before the names that only hold it
		rank := fmt.Sprintf(`CASE
			WHEN lower(name) = ANY($3) THEN 100.999
			WHEN %[1]s >= %[2]g THEN %[1]s * 100 + similarity(name, $1)
			WHEN search_text @@ %[3]s THEN 1 + ts_rank(search_text, %[3]s, 32)
			ELSE COALESCE((SELECT ts_rank(words, %[3]s, 32) FROM search_words WHERE of_type = type AND of_id = entity_id AND words @@ %[3]s), %[1]s / 1000) END`, likeness, nearName, tsquery)
		alike := textArm{from: "search_index", where: name, rank: rank}
		if whole {
			types = nil
		}
		if held := heldArms(searchQuery, "name %> $1", types, add); len(held) > 0 {
			held[0].but = "lower(name) <> ALL($3)"
			for i := range held {
				held[i].rank = rank
			}
			alike.again, alike.enough = true, held[1].enough
			names = append([]textArm{{from: "search_index", where: "lower(name) = ANY($3)", rank: "100.999"}}, held...)
		}
		names = append(names, alike)
	default:
		tsquery, params = fn+"('english', $1)", []any{text}
	}
	inIndex := "search_text @@ " + tsquery
	wordsRank := ranker + "(words, " + tsquery + ", 32)"
	if ranker == "ts_rank_cd" {
		// How close words are cannot be told in the comments of columns, which are kept without positions. What is found by those comes last, and among itself by how much of it is elsewhere.
		wordsRank += " + ts_rank(words, " + tsquery + ", 32) / 1000"
	}
	arms := []textArm{
		{from: "search_index", where: inIndex, rank: "1 + " + ranker + "(search_text, " + tsquery + ", 32)", windowed: true, below: 2},
		// Tags, documentation and columns, which are kept beside the index
		{from: "search_words JOIN search_index ON type = of_type AND entity_id = of_id", where: "words @@ " + tsquery, but: "NOT " + inIndex, rank: wordsRank, windowed: true, below: 1},
	}
	if len(texts.ids) > 0 {
		// The text of documents, which ranks below 0 so that a long page never goes before what is named or described by the word
		arms = append(arms, textArm{
			from:  fmt.Sprintf("unnest(%s::text[], %s::real[]) found(of_id, of_rank) JOIN search_index ON type = 'asset' AND entity_id = of_id", add(texts.ids), add(texts.ranks)),
			where: "TRUE", rank: "of_rank - 1", windowed: true,
			but: "NOT " + inIndex + " AND NOT EXISTS (SELECT 1 FROM search_words w WHERE w.of_type = type AND w.of_id = entity_id AND w.words @@ " + tsquery + ")",
		})
	}
	if name == "" {
		return arms, params
	}
	for i := range arms {
		arms[i].but = strings.TrimPrefix(arms[i].but+" AND NOT "+name, " AND ")
	}
	arms = append(names, arms...)
	if parts := Levels(searchQuery); len(parts) > 1 {
		// marts.refunds in full is the table refunds in marts, before what only mentions both
		there := fmt.Sprintf("(lower(name) = %s AND COALESCE(right(mrn, length($1) + 1) IN ('.' || lower($1), '/' || lower($1)), FALSE))", add(strings.ToLower(parts[len(parts)-1])))
		for i := range arms {
			arms[i].but = strings.TrimPrefix(arms[i].but+" AND NOT "+there, " AND ")
		}
		arms = append([]textArm{{from: "search_index", where: there, rank: "101"}}, arms...)
	}
	return arms, params
}

// walk is the FROM of an arm that reads names. When a filter leaves fewer than one in twenty of the first names, looking through the rest would be for nothing, so the arm finds none and leaves them to the arm that looks at every name. So it does when what an owner owns, or what has a tag, a type or a provider, is less than there are names to look through.
func (a textArm) walk(filters string) string {
	// Two words of a name can start alike, so each name is taken once. OFFSET 0 has the names looked up one after the other, where Postgres would rather read every name that is like the text
	names := func(limit string) string {
		return fmt.Sprintf("(SELECT DISTINCT trgms, of_type, of_id FROM (SELECT w0.trgms, w0.of_type, w0.of_id %s ORDER BY w0.trgms, w0.of_type, w0.of_id LIMIT %s) named) named CROSS JOIN LATERAL (SELECT * FROM search_index WHERE type = of_type AND entity_id = of_id OFFSET 0) search_index", a.named, limit)
	}
	limit := fmt.Sprint(nameWalk)
	if a.narrowed {
		limit = fmt.Sprintf("(SELECT CASE WHEN COUNT(*) < %[1]d OR COUNT(*) FILTER (WHERE %[2]s) >= %[3]d THEN %[4]d ELSE 0 END FROM %[5]s)", structuredResultWindow, filters, structuredResultWindow*structuredResultWindow/nameWalk, nameWalk, names(fmt.Sprint(structuredResultWindow)))
	}
	if a.few != "" {
		limit = fmt.Sprintf("(CASE WHEN %s THEN 0 ELSE %s END)", a.few, limit)
	}
	return names(limit)
}

// narrowed tells the arms that read names which filters a search has.
func narrowed(arms []textArm, filter Filter, parsedQuery *query.Query, params []any) []any {
	few := ""
	for i := range arms {
		if arms[i].named == "" {
			continue
		}
		// Only with an arm that uses them, as Postgres refuses a parameter that nothing does
		if few == "" {
			few, params = fewLeft(filter, params)
		}
		arms[i].narrowed, arms[i].few = filter.narrows(parsedQuery), few
	}
	return params
}

// fewLeft is a condition that holds when one of the filters of a search leaves fewer things than nameWalk, by the counts that are kept.
func fewLeft(filter Filter, params []any) (string, []any) {
	var few []string
	if len(filter.Owners) > 0 {
		params = append(params, ownerIDs(filter.Owners))
		few = append(few, fmt.Sprintf("(SELECT COUNT(*) FROM (%s LIMIT %d) owned) < %d", ownedBy(len(params)), nameWalk, nameWalk))
	}
	for _, f := range []struct {
		dimension string
		keys      []string
	}{{"tag", filter.Tags}, {"type", filter.AssetTypes}, {"provider", filter.Providers}} {
		if len(f.keys) > 0 {
			params = append(params, f.keys)
			few = append(few, fmt.Sprintf("(SELECT COALESCE(SUM(count), 0) FROM summary_counts WHERE dimension = '%s' AND key = ANY($%d)) < %d", f.dimension, len(params), nameWalk))
		}
	}
	return strings.Join(few, " OR "), params
}

// narrows reports whether a search asks for some of the catalog only.
func (f Filter) narrows(parsedQuery *query.Query) bool {
	return len(f.AssetTypes)+len(f.Providers)+len(f.Tags)+len(f.Owners) > 0 || (parsedQuery != nil && parsedQuery.HasStructuredFilters())
}

// rows is the FROM and WHERE of an arm, and the order it reads its rows in, if any. earlier are the arms before it, and gate is a condition on those alone. OFFSET 0 keeps Postgres from moving the checks for earlier arms and for partitions down to the rows of the whole catalog, where an arm with an order stops as soon as its window is full.
func (a textArm) rows(filters, fold string, earlier []string, gate string) string {
	from := a.from
	if a.named != "" {
		from = a.walk(filters)
	}
	matching := fmt.Sprintf("FROM %s WHERE %s AND %s", from, a.where, filters)
	var last []string
	for _, clause := range []string{a.but, fold} {
		if clause != "" {
			last = append(last, clause)
		}
	}
	if a.again && len(earlier) > 0 {
		last = append(last, "(type, entity_id) NOT IN (SELECT type, entity_id FROM ("+strings.Join(earlier, " UNION ALL ")+") earlier)")
	}
	if len(last) > 0 && a.order == "" {
		matching = fmt.Sprintf("FROM (SELECT * %s OFFSET 0) matching WHERE TRUE", matching)
	}
	if gate != "" {
		last = append(last, gate)
	}
	matching = strings.Join(append([]string{matching}, last...), " AND ")
	if a.order != "" {
		matching += " ORDER BY " + a.order
	}
	return matching
}

// byRelevance reports whether the best matches go first.
func (f Filter) byRelevance() bool {
	return f.Sort == "" || f.Sort == SortRelevance
}

// shortText reports whether a text is only the start of a word, of one or two letters.
func shortText(text string) bool {
	kind, _, _, _, _ := wordsOf(text)
	return kind == queryTypePrefix
}

// sortedArms has the arms that take every row they match read them in the order a search asks for, so that they can stop at the end of the page. By popularity what was seen is an arm of its own, as that is far less than what matches a common word. few says that the search may leave little of the catalog, by its filters or as it is the start of a word.
func sortedArms(arms []textArm, sort Sort, few bool) []textArm {
	// Names with the same start lie together, so the index of names would be read from its first one up to them: the order is one that no index has
	order := map[Sort]string{SortName: "(lower(name) || ''), entity_id", SortUpdated: "updated_at DESC, entity_id", SortPopular: "updated_at DESC, entity_id"}[sort]
	if order == "" {
		return arms
	}
	if few {
		// The newest rows would be read until a page of them matches and passes the filters, so the names are looked up instead
		order = strings.Replace(order, "updated_at DESC", "(updated_at + INTERVAL '0') DESC", 1)
	}
	var sorted []textArm
	for _, arm := range arms {
		if arm.windowed {
			sorted = append(sorted, arm)
			continue
		}
		arm.sorted, arm.order = true, order
		if sort == SortPopular {
			seen := arm
			seen.from, seen.order = "("+assetsignal.ViewsSQL+") pv JOIN search_index ON type = 'asset' AND entity_id = pv.asset_id", "pv.views DESC, "+order
			sorted = append(sorted, seen)
			arm.but = strings.TrimPrefix(arm.but+" AND NOT (type = 'asset' AND entity_id IN (SELECT asset_id FROM ("+assetsignal.ViewsSQL+") pv))", " AND ")
		}
		sorted = append(sorted, arm)
	}
	return sorted
}

// buildTextSearchQuery lists what a search's text matches: names like it first, then what the full text holds.
func (r *PostgresRepository) buildTextSearchQuery(searchQuery string, filter Filter, parsedQuery *query.Query) (string, []interface{}) {
	byRelevance := filter.byRelevance()
	arms, params := textArms(searchQuery, filter.Types, filter.texts, !byRelevance || filter.narrows(parsedQuery) && shortText(searchQuery))
	arms = sortedArms(arms, filter.Sort, shortText(searchQuery) || filter.narrows(parsedQuery))
	params = narrowed(arms, filter, parsedQuery, params)
	whereClauses, params, _ := r.buildFilterClauses(filter, parsedQuery, params, len(params))
	filters := strings.Join(whereClauses, " AND ")
	fold, params := foldClause(filter.fold, params)
	limitParam, offsetParam := len(params)+1, len(params)+2
	params = append(params, filter.Limit, filter.Offset)

	places := filter.texts.places
	if len(filter.texts.ids) == 0 {
		places = nil
	}
	var ctes, all []string
	for i, arm := range arms {
		// While the page is full of better matches, there is no need to look for more
		enough, wanted, gate, limit := arm.enough, fmt.Sprintf("$%d::int + $%d::int", limitParam, offsetParam), "", ""
		switch {
		case arm.again && byRelevance:
			// Pages end with the window
			wanted = fmt.Sprintf("LEAST(%s, %d)", wanted, structuredResultWindow)
		case arm.again:
			wanted = fmt.Sprint(structuredResultWindow)
		case arm.windowed && arm.order == "" && i > 0 && byRelevance && (arm.below > 0 || len(places) == 0):
			enough = float64(arm.below)
		default:
			wanted = ""
		}
		if wanted != "" {
			gate = fmt.Sprintf("(SELECT COUNT(*) FROM (%s) better WHERE rank >= %g::real) < %s", strings.Join(all, " UNION ALL "), enough, wanted)
		}
		if arm.windowed {
			limit = fmt.Sprintf("LIMIT %d", structuredResultWindow)
		}
		rows := arm.rows(filters, fold, all, gate)
		if arm.sorted {
			// No page goes further than this, and only what can be on it is worth ranking
			rows, limit = fmt.Sprintf("FROM (SELECT search_index.* %s LIMIT $%d::int + $%d::int) search_index", rows, limitParam, offsetParam), ""
		}
		ctes = append(ctes, fmt.Sprintf(`arm%d AS (
			SELECT type, entity_id, name, description, url_path, (%s)::real AS rank,
			       updated_at, asset_type, primary_provider, providers, tags, mrn, created_by, created_at
			%s
			%s
		)`, i, arm.rank, rows, limit))
		all = append(all, fmt.Sprintf("SELECT * FROM arm%d", i))
	}
	from, order := "("+strings.Join(all, " UNION ALL ")+") matches", orderBy(filter.Sort, "rank DESC, updated_at DESC")
	if len(places) > 0 {
		from, order = placed(strings.Join(all[:len(all)-1], " UNION ALL "), all[len(all)-1], fmt.Sprintf("$%d::int + $%d::int", limitParam, offsetParam), places)
	}
	return fmt.Sprintf(`
		WITH %s
		SELECT type, entity_id, name, description, url_path, rank,
		       updated_at, asset_type, primary_provider, providers, tags, mrn, created_by, created_at
		FROM %s%s
		ORDER BY %s
		LIMIT $%d OFFSET $%d
	`, strings.Join(ctes, ", "), from, popularJoin(filter.Sort), order, limitParam, offsetParam), params
}

// windowSQL selects columns of the first rows, as many as the window, that match a search's text and filters.
func (r *PostgresRepository) windowSQL(columns, searchQuery string, filter Filter, parsedQuery *query.Query, window int) (string, []interface{}) {
	arms, params := []textArm{{from: "search_index", where: "TRUE"}}, []any(nil)
	if strings.TrimSpace(searchQuery) != "" {
		arms, params = textArms(searchQuery, filter.Types, filter.texts, window > structuredResultWindow || filter.narrows(parsedQuery) && shortText(searchQuery))
	}
	params = narrowed(arms, filter, parsedQuery, params)
	whereClauses, params, _ := r.buildFilterClauses(filter, parsedQuery, params, len(params))
	filters := strings.Join(whereClauses, " AND ")
	fold, params := foldClause(filter.fold, params)
	var ctes, all []string
	for i, arm := range arms {
		left := fmt.Sprint(window)
		if i > 0 {
			left = fmt.Sprintf("%d - (SELECT COUNT(*) FROM (%s) better)", window, strings.Join(all, " UNION ALL "))
		}
		ctes = append(ctes, fmt.Sprintf("arm%d AS (SELECT %s %s LIMIT %s)", i, columns, arm.rows(filters, fold, all, ""), left))
		all = append(all, fmt.Sprintf("SELECT * FROM arm%d", i))
	}
	return fmt.Sprintf("WITH %s %s", strings.Join(ctes, ", "), strings.Join(all, " UNION ALL ")), params
}

// fullTextQuery picks the tsquery function for a full-text search. A plain
// multi-word query is still being typed in the search box, so its last word
// matches as a prefix; websearch_to_tsquery would only match whole words, and
// "data st" would find nothing until "steward" is complete. Queries with
// operators keep websearch_to_tsquery.
func fullTextQuery(q string) (fn, arg string) {
	if len(strings.Fields(q)) < 2 || strings.ContainsAny(q, searchOperatorChars) {
		return "websearch_to_tsquery", q
	}
	return "to_tsquery", prefixQuery(q)
}

// prefixQuery is a tsquery for rows that hold every word of q, the last one as the start of a word.
func prefixQuery(q string) string {
	terms := strings.Fields(q)
	for i, w := range terms {
		prefix := ""
		if i == len(terms)-1 {
			prefix = ":*"
		}
		terms[i] = "'" + strings.ReplaceAll(strings.ReplaceAll(w, `\`, `\\`), "'", "''") + "'" + prefix
		if parts := Levels(w); len(parts) > 1 {
			terms[i] = "(" + terms[i] + " | ('" + strings.Join(parts, "' & '") + "'" + prefix + "))"
		}
		// The columns of a wide table are kept as one word each as well, see asset_column_words
		if whole := strings.ReplaceAll(strings.Trim(notWord.ReplaceAllString(w, "_"), "_"), "_", "qzq"); whole != "" && strings.Contains(w, "_") {
			terms[i] = "(" + terms[i] + " | '" + whole + "'" + prefix + ")"
		}
	}
	return strings.Join(terms, " & ")
}

// Levels splits a name written with its levels, such as shop.marts.refunds or landing/parcels, into them. A number such as 1.5 has none, and one of three digits or more, as in sales.2024, is a level.
func Levels(word string) []string {
	parts := strings.FieldsFunc(word, func(r rune) bool { return r == '.' || r == '/' })
	for _, part := range parts {
		if !levelName.MatchString(part) {
			return nil
		}
	}
	return parts
}

// FullName is a search for one name written with its levels, without the quotes and the punctuation around it, or nothing. A text wholly in double quotes is asked for as it stands.
func FullName(q string) string {
	// The parser of queries can put a space before the punctuation
	q = strings.TrimRight(strings.Trim(q, " \t\n'`,;:?!"), ".")
	if joined := besideQuote.ReplaceAllString(q, "."); joined != q {
		q = strings.Trim(joined, "\"`")
	}
	if parts := Levels(q); len(parts) < 2 || slices.ContainsFunc(parts, func(part string) bool { return part[0] == '-' }) || strings.Trim(q, "0123456789./") == "" {
		return ""
	}
	return q
}

// buildFilterClauses constructs WHERE clause conditions for filters
func (r *PostgresRepository) buildFilterClauses(filter Filter, parsedQuery *query.Query, params []interface{}, paramCount int) ([]string, []interface{}, int) {
	whereClauses, params, paramCount := visibleClauses(filter, params, paramCount)

	// Asset-specific filters (applied only to assets, other types pass through)
	if len(filter.AssetTypes) > 0 {
		paramCount++
		whereClauses = append(whereClauses, fmt.Sprintf("(type != 'asset' OR asset_type = ANY($%d))", paramCount))
		params = append(params, filter.AssetTypes)
	}

	if len(filter.Providers) > 0 {
		paramCount++
		whereClauses = append(whereClauses, fmt.Sprintf("(type = 'asset' AND providers && $%d)", paramCount))
		params = append(params, filter.Providers)
	}

	if len(filter.Tags) > 0 {
		paramCount++
		whereClauses = append(whereClauses, fmt.Sprintf("tags && $%d", paramCount))
		params = append(params, filter.Tags)
	}

	if len(filter.Owners) > 0 {
		paramCount++
		whereClauses = append(whereClauses, ownerFilterCondition(paramCount))
		params = append(params, ownerIDs(filter.Owners))
	}

	// Add structured query conditions from the query package
	if parsedQuery != nil && parsedQuery.HasStructuredFilters() {
		builder := query.NewSearchIndexBuilder()
		structuredConditions, structuredParams, newParamCount, err := builder.BuildSearchConditions(parsedQuery, paramCount)
		if err == nil && len(structuredConditions) > 0 {
			// A condition can hold an OR at its top level, which without brackets would undo every clause before it.
			for _, condition := range structuredConditions {
				whereClauses = append(whereClauses, "("+condition+")")
			}
			params = append(params, structuredParams...)
			paramCount = newParamCount
		}
	}

	return whereClauses, params, paramCount
}

// scanSearchResults scans rows from the search_index table into Result structs.
func (r *PostgresRepository) scanSearchResults(rows pgx.Rows) ([]*Result, error) {
	results := []*Result{}

	for rows.Next() {
		var (
			resultType      string
			entityID        string
			name            string
			description     *string
			urlPath         string
			rank            float32
			updatedAt       *time.Time
			assetType       *string
			primaryProvider *string
			providers       []string
			tags            []string
			mrn             *string
			createdBy       *string
			createdAt       *time.Time
		)

		err := rows.Scan(
			&resultType,
			&entityID,
			&name,
			&description,
			&urlPath,
			&rank,
			&updatedAt,
			&assetType,
			&primaryProvider,
			&providers,
			&tags,
			&mrn,
			&createdBy,
			&createdAt,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning row: %w", err)
		}

		// Build metadata from indexed fields
		metadata := make(map[string]interface{})
		metadata["id"] = entityID
		metadata["name"] = name
		if description != nil {
			metadata["description"] = *description
		}
		if updatedAt != nil {
			metadata["updated_at"] = *updatedAt
		}
		if assetType != nil {
			metadata["type"] = *assetType
		}
		if primaryProvider != nil {
			metadata["primary_provider"] = *primaryProvider
		}
		if len(providers) > 0 {
			metadata["providers"] = providers
		}
		if len(tags) > 0 {
			metadata["tags"] = tags
		}
		if mrn != nil {
			metadata["mrn"] = *mrn
		}
		if createdBy != nil {
			metadata["created_by"] = *createdBy
		}
		if createdAt != nil {
			metadata["created_at"] = *createdAt
		}

		results = append(results, &Result{
			Type:        ResultType(resultType),
			ID:          entityID,
			Name:        name,
			Description: description,
			Metadata:    metadata,
			URL:         urlPath,
			Rank:        rank,
			UpdatedAt:   updatedAt,
		})
	}

	if rows.Err() != nil {
		return nil, rows.Err()
	}

	return results, nil
}

// structuredResultWindow is how many rows a filter-only listing or a full-text search considers before sorting and paging, which keeps unindexed filters and common words bounded.
const structuredResultWindow = 1000

// buildFacetsParallel counts what a search matches, in all and by kind, type, provider, tag and owner. A search with text or filters in its query counts within the window of rows its results are paged from, so counting stays as bounded as listing.
func (r *PostgresRepository) buildFacetsParallel(ctx context.Context, searchQuery string, filter Filter, parsedQuery *query.Query) (*Facets, int, error) {
	if strings.TrimSpace(searchQuery) != "" || parsedQuery != nil && parsedQuery.HasStructuredFilters() {
		return r.buildWindowFacets(ctx, searchQuery, filter, parsedQuery)
	}

	if len(filter.Owners) > 0 {
		// What someone owns is little enough to be kept while it is counted
		listed, params := r.listedSQL(filter)
		return r.countMatches(ctx, "SELECT type, entity_id, asset_type, providers, tags "+listed, ownersOfMatches, params, filter)
	}
	filtered := len(filter.AssetTypes)+len(filter.Providers)+len(filter.Tags) > 0
	// Owners take as long as all the other counts together, so they are counted beside them
	owned := make(chan []OwnerFacetValue, 1)
	go func() {
		owners := []OwnerFacetValue{}
		defer func() { owned <- owners }()
		defer fault.Caught(nil, "Counting the owners of a search failed")
		owners = r.ownerFacets(ctx, filter, filtered)
	}()
	count := r.buildCachedFacets
	if filtered {
		count = r.countListed
	}
	facets, total, err := count(ctx, filter)
	owners := <-owned
	if err != nil {
		return nil, 0, err
	}
	facets.Owners = owners
	return facets, total, nil
}

// countListed counts every row that a listing with filters holds, in all and by kind, type, provider and tag.
func (r *PostgresRepository) countListed(ctx context.Context, filter Filter) (*Facets, int, error) {
	facets := emptyFacets()
	listed, params := r.listedSQL(filter)
	rows, err := r.db.Query(ctx, "SELECT type, COALESCE(asset_type, ''), providers, COUNT(*) "+listed+" GROUP BY 1, 2, 3", params...)
	if err != nil {
		return nil, 0, fmt.Errorf("counting by type and provider: %w", err)
	}
	var kind, assetType string
	var providers []string
	var n, total int
	assetTypes, byProvider := map[string]int{}, map[string]int{}
	if _, err := pgx.ForEachRow(rows, []any{&kind, &assetType, &providers, &n}, func() error {
		facets.Types[ResultType(kind)] += n
		total += n
		if kind != string(ResultTypeAsset) {
			return nil
		}
		if assetType != "" {
			assetTypes[assetType] += n
		}
		for _, p := range providers {
			byProvider[p] += n
		}
		return nil
	}); err != nil {
		return nil, 0, fmt.Errorf("reading the counts by type and provider: %w", err)
	}
	tags, err := r.countTags(ctx, listed, params)
	if err != nil {
		// The rest is worth having without them
		log.Warn().Err(err).Msg("Failed to count the tags of a listing")
	}
	facets.AssetTypes, facets.Providers, facets.Tags = mostFirst(assetTypes), mostFirst(byProvider), mostFirst(tags)
	return facets, total, nil
}

// countTags counts the rows of search_index with each tag, from the FROM and WHERE of a query.
func (r *PostgresRepository) countTags(ctx context.Context, listed string, params []any) (map[string]int, error) {
	rows, err := r.db.Query(ctx, "SELECT tag, COUNT(*) FROM (SELECT tags "+listed+") listed, LATERAL (SELECT DISTINCT t AS tag FROM unnest(tags) t WHERE t <> '') once GROUP BY tag", params...)
	if err != nil {
		return nil, fmt.Errorf("counting by tag: %w", err)
	}
	counts := map[string]int{}
	var tag string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&tag, &n}, func() error { counts[tag] = n; return nil }); err != nil {
		return nil, fmt.Errorf("reading the counts by tag: %w", err)
	}
	return counts, nil
}

// mostFirst gives the maxFacetResults values with the highest counts, those with the same count by name.
func mostFirst(counts map[string]int) []FacetValue {
	values := make([]FacetValue, 0, len(counts))
	for value, n := range counts {
		if n > 0 {
			values = append(values, FacetValue{Value: value, Count: n})
		}
	}
	slices.SortFunc(values, func(a, b FacetValue) int { return cmp.Or(b.Count-a.Count, strings.Compare(a.Value, b.Value)) })
	return values[:min(len(values), maxFacetResults)]
}

// buildWindowFacets counts the first structuredResultWindow rows that match a search's text and filters, all in one query so that the rows are found once.
func (r *PostgresRepository) buildWindowFacets(ctx context.Context, searchQuery string, filter Filter, parsedQuery *query.Query) (*Facets, int, error) {
	matches, params := r.windowSQL("type, entity_id, asset_type, providers, tags", searchQuery, filter, parsedQuery, structuredResultWindow)
	return r.countMatches(ctx, matches, "SELECT owner_id, owner_kind, MAX(owner_name), COUNT(*) FROM matches JOIN ("+entityOwnersSQL("ARRAY(SELECT entity_id FROM matches)")+") o ON o.entity_type = matches.type AND o.entity_id = matches.entity_id GROUP BY 1, 2", params, filter)
}

// openFacets has the counts of a search that did not look at every match say so. What was counted is then only of the first matches, so each count is one of at least that many, and every other value of the catalog may match as well. The kinds of things that are not assets are few, so those are counted whole.
func (r *PostgresRepository) openFacets(ctx context.Context, searchQuery string, filter Filter, parsedQuery *query.Query, facets *Facets) {
	// What was found is there already, and does not wait long for this
	ctx, cancel := context.WithTimeout(ctx, openTimeout)
	defer cancel()
	for _, values := range [][]FacetValue{facets.AssetTypes, facets.Providers, facets.Tags} {
		for i := range values {
			values[i].AtLeast = true
		}
	}
	for i := range facets.Owners {
		facets.Owners[i].AtLeast = true
	}
	others := slices.DeleteFunc(slices.Clone(filter.Types), func(t ResultType) bool { return t == ResultTypeAsset })
	facets.TypesAtLeast = filter.Types
	if len(others) > 0 {
		if counts, err := r.countOthers(ctx, searchQuery, filter, parsedQuery, others); err != nil {
			log.Warn().Err(err).Msg("Failed to count what matches a search beside assets")
		} else {
			facets.TypesAtLeast = []ResultType{}
			for _, kind := range others {
				if facets.Types[kind] = counts[kind]; counts[kind] == 0 {
					delete(facets.Types, kind)
				}
			}
		}
	}
	if len(others) == len(filter.Types) {
		return
	}
	if len(facets.TypesAtLeast) == 0 {
		facets.TypesAtLeast = []ResultType{ResultTypeAsset}
	}
	every, _, err := r.buildFacetsParallel(ctx, "", Filter{Types: filter.Types, Viewer: filter.Viewer, HiddenAssets: filter.HiddenAssets, EveryAsset: filter.EveryAsset}, nil)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to list the other values that a search can be filtered by")
		return
	}
	if len(filter.AssetTypes) == 0 {
		facets.AssetTypes = withOthers(facets.AssetTypes, every.AssetTypes)
	}
	facets.Providers, facets.Tags = withOthers(facets.Providers, every.Providers), withOthers(facets.Tags, every.Tags)
	for _, o := range every.Owners {
		if !slices.ContainsFunc(facets.Owners, func(has OwnerFacetValue) bool { return has.Value == o.Value }) {
			o.Count, o.AtLeast = 0, true
			facets.Owners = append(facets.Owners, o)
		}
	}
}

// withOthers adds the values that are missing from a facet, whose counts are not known.
func withOthers(values, every []FacetValue) []FacetValue {
	for _, v := range every {
		if !slices.ContainsFunc(values, func(has FacetValue) bool { return has.Value == v.Value }) {
			values = append(values, FacetValue{Value: v.Value, AtLeast: true})
		}
	}
	return values
}

// countOthers counts everything that matches a search among kinds that are not assets.
func (r *PostgresRepository) countOthers(ctx context.Context, searchQuery string, filter Filter, parsedQuery *query.Query, kinds []ResultType) (map[ResultType]int, error) {
	filter.Types, filter.fold, filter.alike, filter.texts = kinds, asset.Fold{}, true, foundTexts{limit: r.alikeLimit}
	matches, params := r.windowSQL("type", searchQuery, filter, parsedQuery, math.MaxInt32)
	batch := r.sendSteady(ctx, "SELECT type, COUNT(*) FROM ("+matches+") matches GROUP BY type", params, filter.texts.limit, filter.alike)
	defer func() { _ = batch.Close() }()
	rows, err := batch.Query()
	if err != nil {
		return nil, fmt.Errorf("counting kinds: %w", err)
	}
	counts := map[ResultType]int{}
	var kind string
	var n int
	if _, err := pgx.ForEachRow(rows, []any{&kind, &n}, func() error { counts[ResultType(kind)] = n; return nil }); err != nil {
		return nil, fmt.Errorf("reading the counts of kinds: %w", err)
	}
	return counts, nil
}

// countMatches counts the rows of a query in all and by each facet, reading them once. Owners is the query for those of its rows, which go by the name of matches, as an id, a kind, a name and a count.
func (r *PostgresRepository) countMatches(ctx context.Context, matches, owners string, params []any, filter Filter) (*Facets, int, error) {
	facets := emptyFacets()
	batch := r.sendSteady(ctx, fmt.Sprintf(`
		WITH matches AS (%s)
		SELECT 'kind', type, COUNT(*), '', '' FROM matches GROUP BY type
		UNION ALL
		SELECT 'type', asset_type, COUNT(*), '', '' FROM matches WHERE type = 'asset' AND asset_type IS NOT NULL GROUP BY asset_type
		UNION ALL
		SELECT 'provider', p, COUNT(*), '', '' FROM matches, unnest(providers) p WHERE type = 'asset' GROUP BY p
		UNION ALL
		SELECT 'tag', t, COUNT(*), '', '' FROM matches, LATERAL (SELECT DISTINCT tag FROM unnest(tags) tag WHERE tag <> '') once(t) GROUP BY t
		UNION ALL
		SELECT 'owner', o.owner_id, o.n, o.owner_kind, o.owner_name FROM (%s) o(owner_id, owner_kind, owner_name, n)
		ORDER BY 3 DESC, 5 ASC, 2 ASC`, matches, owners), params, filter.texts.limit, filter.alike)
	defer func() { _ = batch.Close() }()
	rows, err := batch.Query()
	if err != nil {
		return nil, 0, fmt.Errorf("counting matches: %w", err)
	}
	defer rows.Close()
	total := 0
	for rows.Next() {
		var dimension string
		var v FacetValue
		var ownerKind, ownerName string
		if err := rows.Scan(&dimension, &v.Value, &v.Count, &ownerKind, &ownerName); err != nil {
			return nil, 0, fmt.Errorf("scanning a count of matches: %w", err)
		}
		switch dimension {
		case "kind":
			facets.Types[ResultType(v.Value)] = v.Count
			total += v.Count
		case "type":
			facets.AssetTypes = append(facets.AssetTypes, v)
		case "provider":
			facets.Providers = append(facets.Providers, v)
		case "tag":
			facets.Tags = append(facets.Tags, v)
		case "owner":
			facets.Owners = append(facets.Owners, OwnerFacetValue{Value: v.Value, Label: ownerName, Kind: ownerKind, Count: v.Count})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("reading the counts of matches: %w", err)
	}
	facets.AssetTypes = facets.AssetTypes[:min(len(facets.AssetTypes), maxFacetResults)]
	facets.Providers = facets.Providers[:min(len(facets.Providers), maxFacetResults)]
	facets.Tags = facets.Tags[:min(len(facets.Tags), maxFacetResults)]
	facets.Owners = facets.Owners[:min(len(facets.Owners), maxFacetResults)]
	return facets, total, nil
}

// ownerFacets counts the assets, terms and products of each owner in a listing without a text, which filters may narrow. It is best effort: on failure the facet is left empty.
func (r *PostgresRepository) ownerFacets(ctx context.Context, filter Filter, filtered bool) []OwnerFacetValue {
	owners := []OwnerFacetValue{}
	sql, params := ownersOfAll(filter)
	with := ""
	if filtered {
		var listed string
		listed, params = r.listedSQL(filter)
		with, sql = "WITH matches AS (SELECT type, entity_id "+listed+") ", ownersOfMatches
	}
	rows, err := r.db.Query(ctx, with+fmt.Sprintf("SELECT * FROM (%s) o(owner_id, owner_kind, owner_name, n) ORDER BY n DESC, owner_name, owner_id LIMIT %d", sql, maxFacetResults), params...)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to compute owner facets")
		return owners
	}
	defer rows.Close()
	for rows.Next() {
		var v OwnerFacetValue
		if err := rows.Scan(&v.Value, &v.Kind, &v.Label, &v.Count); err != nil {
			log.Warn().Err(err).Msg("Failed to scan owner facet")
			return owners
		}
		owners = append(owners, v)
	}
	return owners
}

// listedSQL is the FROM and WHERE of every row that a listing without a text holds.
func (r *PostgresRepository) listedSQL(filter Filter) (string, []any) {
	whereClauses, params, paramCount := visibleClauses(filter, nil, 0)

	if len(filter.AssetTypes) > 0 {
		paramCount++
		whereClauses = append(whereClauses, fmt.Sprintf("(type != 'asset' OR asset_type = ANY($%d))", paramCount))
		params = append(params, filter.AssetTypes)
	}

	if len(filter.Providers) > 0 {
		paramCount++
		whereClauses = append(whereClauses, fmt.Sprintf("(type = 'asset' AND providers && $%d)", paramCount))
		params = append(params, filter.Providers)
	}

	if len(filter.Tags) > 0 {
		paramCount++
		whereClauses = append(whereClauses, fmt.Sprintf("tags && $%d", paramCount))
		params = append(params, filter.Tags)
	}

	if len(filter.Owners) > 0 {
		paramCount++
		whereClauses = append(whereClauses, ownerFilterCondition(paramCount))
		params = append(params, ownerIDs(filter.Owners))
	}

	if fold, folded := foldClause(filter.fold, params); fold != "" {
		whereClauses, params = append(whereClauses, fold), folded
	}
	return "FROM search_index WHERE " + strings.Join(whereClauses, " AND "), params
}

// GetMetadata fetches full metadata for a set of results by type and IDs.
// This is used for lazy loading detailed information after initial search.
func (r *PostgresRepository) GetMetadata(ctx context.Context, resultType ResultType, ids []string) (map[string]map[string]interface{}, error) {
	if len(ids) == 0 {
		return make(map[string]map[string]interface{}), nil
	}

	var query string
	switch resultType {
	case ResultTypeAsset:
		query = fmt.Sprintf(`
			SELECT id, %s
			FROM assets
			WHERE id = ANY($1)
		`, assetMetadataColumns)
	case ResultTypeGlossary:
		query = fmt.Sprintf(`
			SELECT id::text, %s
			FROM glossary_terms
			WHERE id = ANY($1::uuid[])
		`, glossaryMetadataColumns)
	case ResultTypeTeam:
		query = fmt.Sprintf(`
			SELECT id::text, %s
			FROM teams
			WHERE id = ANY($1::uuid[])
		`, teamMetadataColumns)
	case ResultTypeDataProduct:
		query = fmt.Sprintf(`
			SELECT dp.id::text, %s
			FROM data_products dp
			LEFT JOIN product_images pi ON dp.id = pi.data_product_id AND pi.purpose = 'icon'
			WHERE dp.id = ANY($1::uuid[])
		`, dataProductMetadataColumns)
	default:
		return nil, fmt.Errorf("unknown result type: %s", resultType)
	}

	rows, err := r.db.Query(ctx, query, ids)
	if err != nil {
		return nil, fmt.Errorf("querying %s metadata: %w", resultType, err)
	}
	defer rows.Close()

	result := make(map[string]map[string]interface{})
	for rows.Next() {
		var id string
		var metadataBytes []byte
		if err := rows.Scan(&id, &metadataBytes); err != nil {
			return nil, fmt.Errorf("scanning %s metadata row: %w", resultType, err)
		}

		var metadata map[string]interface{}
		if err := json.Unmarshal(metadataBytes, &metadata); err != nil {
			return nil, fmt.Errorf("unmarshaling %s metadata for id %s: %w", resultType, id, err)
		}
		if resultType == ResultTypeAsset {
			metadata["external_links"] = webLinksOnly(metadata["external_links"])
		}
		result[id] = metadata
	}

	if rows.Err() != nil {
		return nil, fmt.Errorf("iterating %s metadata rows: %w", resultType, rows.Err())
	}

	return result, nil
}

// versionSQL is when a statement began, in microseconds. What it reads is at least as new.
const versionSQL = `(extract(epoch FROM statement_timestamp()) * 1000000)::bigint`

// searchDocumentSQL reads what an external index holds of a row of the search_index table. In a wide table asset_column_words also gives each name joined by qzq, which only Postgres needs.
const searchDocumentSQL = `
	SELECT si.type, si.entity_id, si.name, si.description, si.url_path,
	       si.asset_type, si.primary_provider, si.providers, si.tags,
	       si.mrn, si.created_by, si.created_at, si.updated_at, si.metadata,
	       (SELECT STRING_AGG(dp.title || E'\n' || COALESCE(dp.content, ''), E'\n\n' ORDER BY dp.position)
	        FROM doc_pages dp
	        WHERE dp.entity_type = si.type
	          AND dp.entity_id = CASE WHEN si.type = 'asset' THEN si.mrn ELSE si.entity_id END) AS documentation,
	       COALESCE((SELECT concat_ws(E'\n', regexp_replace(asset_column_words(a.schema), '\S*qzq\S*', '', 'g'), asset_column_comments(a.schema),
	               (SELECT string_agg(f.description, E'\n' ORDER BY f.field_path) FROM asset_field_annotations f WHERE f.asset_id = a.id))
	        FROM assets a WHERE si.type = 'asset' AND a.id = si.entity_id), '') AS columns,
	       (SELECT p.tables FROM asset_partitions p WHERE NOT p.own AND si.type = 'asset' AND p.asset_id = si.entity_id) AS partition_of,
	       ` + versionSQL + ` AS version
	FROM search_index si`

func scanSearchDocument(row pgx.Row) (*SearchDocument, error) {
	var doc SearchDocument
	err := row.Scan(
		&doc.Type, &doc.EntityID, &doc.Name, &doc.Description, &doc.URLPath,
		&doc.AssetType, &doc.PrimaryProvider, &doc.Providers, &doc.Tags,
		&doc.MRN, &doc.CreatedBy, &doc.CreatedAt, &doc.UpdatedAt, &doc.Metadata,
		&doc.Documentation, &doc.Columns, &doc.PartitionOf, &doc.Version,
	)
	return &doc, err
}

// ScanSearchDocuments reads search_index rows using keyset pagination.
// Pass empty strings for afterType/afterID to start from the beginning.
func (r *PostgresRepository) ScanSearchDocuments(ctx context.Context, afterType, afterID string, limit int) ([]SearchDocument, error) {
	return r.searchDocuments(ctx, ` WHERE (si.type, si.entity_id) > ($1, $2) ORDER BY si.type, si.entity_id LIMIT $3`, afterType, afterID, limit)
}

func (r *PostgresRepository) searchDocuments(ctx context.Context, which string, args ...any) ([]SearchDocument, error) {
	rows, err := r.db.Query(ctx, searchDocumentSQL+which, args...)
	if err != nil {
		return nil, fmt.Errorf("scanning search documents: %w", err)
	}
	defer rows.Close()

	var docs []SearchDocument
	for rows.Next() {
		doc, err := scanSearchDocument(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning search document row: %w", err)
		}
		docs = append(docs, *doc)
	}
	return docs, rows.Err()
}

// Version is the version of what is read from now on.
func (r *PostgresRepository) Version(ctx context.Context) (int64, error) {
	var version int64
	if err := r.db.QueryRow(ctx, `SELECT `+versionSQL).Scan(&version); err != nil {
		return 0, fmt.Errorf("reading the time: %w", err)
	}
	return version, nil
}

// WithoutDocument returns those of the entries that have no row in the search_index table.
func (r *PostgresRepository) WithoutDocument(ctx context.Context, refs []EntityRef) ([]EntityRef, error) {
	types, ids := make([]string, len(refs)), make([]string, len(refs))
	for i, ref := range refs {
		types[i], ids[i] = ref.Type, ref.ID
	}
	rows, err := r.db.Query(ctx, `
		SELECT held.type, held.id FROM unnest($1::text[], $2::text[]) AS held(type, id)
		WHERE NOT EXISTS (SELECT 1 FROM search_index si WHERE si.type = held.type AND si.entity_id = held.id)`, types, ids)
	if err != nil {
		return nil, fmt.Errorf("looking for entries without a document: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[EntityRef])
}

// missedKey is the instance setting that marks that the external index may miss changes that search_unsent does not list, such as those from when no server used one. Its value is new each time.
const missedKey = "search.missed_change"

// MarkMissed remembers that the external index needs a reindex.
func (r *PostgresRepository) MarkMissed(ctx context.Context) error {
	_, err := r.db.Exec(ctx, `
		INSERT INTO instance_settings (key, value) VALUES ($1, to_jsonb(gen_random_uuid()::text))
		ON CONFLICT (key) DO UPDATE SET value = EXCLUDED.value, updated_at = NOW()`, missedKey)
	if err != nil {
		return fmt.Errorf("marking a missed change: %w", err)
	}
	return nil
}

// Missed returns the mark of the last change the external index missed, empty when there is none.
func (r *PostgresRepository) Missed(ctx context.Context) (string, error) {
	var mark string
	err := r.db.QueryRow(ctx, `SELECT value #>> '{}' FROM instance_settings WHERE key = $1`, missedKey).Scan(&mark)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("looking for missed changes: %w", err)
	}
	return mark, nil
}

// ClearMissed forgets a mark, unless another change was missed since.
func (r *PostgresRepository) ClearMissed(ctx context.Context, mark string) error {
	if _, err := r.db.Exec(ctx, `DELETE FROM instance_settings WHERE key = $1 AND value #>> '{}' = $2`, missedKey, mark); err != nil {
		return fmt.Errorf("clearing the mark of missed changes: %w", err)
	}
	return nil
}

// CountSearchDocuments returns the total number of rows in search_index.
func (r *PostgresRepository) CountSearchDocuments(ctx context.Context) (int, error) {
	var count int
	err := r.db.QueryRow(ctx, `SELECT COUNT(*) FROM search_index`).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("counting search documents: %w", err)
	}
	return count, nil
}

// resultTypesToStrings converts ResultType slice to string slice for SQL.
func resultTypesToStrings(types []ResultType) []string {
	result := make([]string, len(types))
	for i, t := range types {
		result[i] = string(t)
	}
	return result
}

// emptyFacets returns an initialized empty Facets struct.
func emptyFacets() *Facets {
	return &Facets{
		Types:      make(map[ResultType]int),
		AssetTypes: []FacetValue{},
		Providers:  []FacetValue{},
		Tags:       []FacetValue{},
		Owners:     []OwnerFacetValue{},
	}
}

// buildCachedFacets reads the counts of a listing without a filter from summary_counts, which triggers on the source tables keep. The table holds the tags of assets only, so those of the other kinds are counted when some kind is not asked for.
func (r *PostgresRepository) buildCachedFacets(ctx context.Context, filter Filter) (*Facets, int, error) {
	facets := emptyFacets()
	// The cache counts every asset, so what the search leaves out is taken off again.
	hidden, err := r.hiddenAssetCounts(ctx, filter)
	if err != nil {
		return nil, 0, err
	}
	rows, err := r.db.Query(ctx, `SELECT dimension, key, count FROM summary_counts WHERE count > 0 AND NOT (dimension = 'tag' AND key = '')`)
	if err != nil {
		return nil, 0, fmt.Errorf("querying cached facets: %w", err)
	}
	visible := VisibleTypes(filter.Viewer)
	total, every := 0, true
	kept := map[string]map[string]int{"type": {}, "provider": {}, "tag": {}}
	var dimension, key string
	var count int
	if _, err := pgx.ForEachRow(rows, []any{&dimension, &key, &count}, func() error {
		if count -= hidden[asset.CountKey{Dimension: dimension, Key: key}]; count <= 0 {
			return nil
		}
		switch {
		case dimension != "entity_type":
			if counts := kept[dimension]; counts != nil && slices.Contains(filter.Types, ResultTypeAsset) {
				counts[key] = count
			}
		case slices.Contains(filter.Types, ResultType(key)):
			facets.Types[ResultType(key)] = count
			total += count
		case slices.Contains(visible, ResultType(key)):
			// A type the viewer may not see is left out altogether, so that not even its count shows
			every = false
		}
		return nil
	}); err != nil {
		return nil, 0, fmt.Errorf("reading cached facets: %w", err)
	}
	if !every {
		others := slices.DeleteFunc(slices.Clone(filter.Types), func(t ResultType) bool { return t == ResultTypeAsset })
		tags, err := r.countTags(ctx, "FROM search_index WHERE type = ANY($1)", []any{resultTypesToStrings(others)})
		if err != nil {
			return nil, 0, err
		}
		for tag, n := range tags {
			kept["tag"][tag] += n
		}
	}
	facets.AssetTypes, facets.Providers, facets.Tags = mostFirst(kept["type"]), mostFirst(kept["provider"]), mostFirst(kept["tag"])
	return facets, total, nil
}

// hiddenAssetCounts counts the assets a listing of everything leaves out by the dimensions of summary_counts.
func (r *PostgresRepository) hiddenAssetCounts(ctx context.Context, filter Filter) (map[asset.CountKey]int, error) {
	if len(filter.HiddenAssets)+len(filter.fold.Tables) == 0 {
		return nil, nil
	}
	rows, err := r.db.Query(ctx, `
		SELECT COALESCE(asset_type, ''), providers, tags, count(*) FROM search_index
		WHERE type = 'asset' AND entity_id = ANY(ARRAY(SELECT unnest($1::text[]) UNION SELECT asset_id FROM asset_partitions WHERE NOT own AND tables && $2::text[]))
		GROUP BY 1, 2, 3`, filter.HiddenAssets, filter.fold.Tables)
	if err != nil {
		return nil, fmt.Errorf("counting hidden assets: %w", err)
	}
	return asset.CountRows(rows)
}

// webLinksOnly leaves out stored asset links that are not http or https URLs, which writes have refused since but older rows can still hold.
func webLinksOnly(raw interface{}) interface{} {
	links, ok := raw.([]interface{})
	if !ok {
		return raw
	}
	kept := make([]interface{}, 0, len(links))
	for _, l := range links {
		if link, ok := l.(map[string]interface{}); ok {
			if u, ok := link["url"].(string); ok && asset.IsWebURL(u) {
				kept = append(kept, l)
			}
		}
	}
	return kept
}
