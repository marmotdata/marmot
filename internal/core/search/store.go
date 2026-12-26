package search

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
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

	// Maximum results for facet aggregations
	maxFacetResults = 50
)

type Repository interface {
	Search(ctx context.Context, filter Filter) ([]*Result, int, *Facets, DocumentsSearched, error)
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
}

func NewPostgresRepository(db *pgxpool.Pool, recorder metrics.Recorder) *PostgresRepository {
	return &PostgresRepository{
		db:       db,
		recorder: recorder,
		signals:  assetsignal.New(db),

		passagePlaces: passagePlaces,
		textLimit:     textLimit,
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

// steady makes Postgres read a table in the same way each time, for one transaction. Of a word that matches much of a catalog a search looks at the first structuredResultWindow rows only, and every page of its results must be cut from the same ones. Sorting all that match would do as well but takes a hundred milliseconds and more.
const steady = `SELECT set_config('plan_cache_mode', 'force_custom_plan', true), set_config('max_parallel_workers_per_gather', '0', true), set_config('synchronize_seqscans', 'off', true)`

// sendSteady sends a query along with steady, in one round trip. The query's rows are the next result of the batch. A limit of 0 is none but the server's own.
func (r *PostgresRepository) sendSteady(ctx context.Context, sql string, params []any, limit time.Duration) pgx.BatchResults {
	batch := &pgx.Batch{}
	if limit > 0 {
		batch.Queue(`SELECT set_config('statement_timeout', $1, true)`, fmt.Sprint(max(1, limit.Milliseconds())))
	}
	batch.Queue(steady)
	batch.Queue(sql, params...)
	results := r.db.SendBatch(ctx, batch)
	if limit > 0 {
		_, _ = results.Exec()
	}
	_, _ = results.Exec() // an error here comes back from the query too
	return results
}

// Search performs a unified search across all entity types using the search_index table.
// It routes queries to optimized paths based on query characteristics.
func (r *PostgresRepository) Search(ctx context.Context, filter Filter) ([]*Result, int, *Facets, DocumentsSearched, error) {
	start := time.Now()

	ctx, cancel := context.WithTimeout(ctx, DefaultSearchTimeout)
	defer cancel()

	kindFilters := extractKindFilters(filter.Query)
	if len(kindFilters) > 0 {
		if len(kindFilters) == 1 && kindFilters[0] == "__CONTRADICTION__" {
			return []*Result{}, 0, emptyFacets(), AllDocuments, nil
		}
		filter.Types = kindFilters
	}
	filter = filter.withVisibleTypes()
	if len(filter.Types) == 0 {
		return []*Result{}, 0, emptyFacets(), AllDocuments, nil
	}
	hidden, err := r.MirrorAssets(ctx)
	if err != nil {
		r.recorder.RecordDBQuery(ctx, "unified_search", time.Since(start), false)
		return nil, 0, nil, AllDocuments, err
	}
	filter.HiddenAssets = hidden

	searchQuery := stripKindFilter(filter.Query)

	parser := query.NewParser()
	parsedQuery, err := parser.Parse(searchQuery)
	if err != nil {
		parsedQuery = &query.Query{FreeText: searchQuery}
	}
	if slices.Contains(filter.Types, ResultTypeAsset) {
		if filter.fold, err = r.foldFor(ctx, parsedQuery.GetFreeText(), filter, parsedQuery); err != nil {
			r.recorder.RecordDBQuery(ctx, "unified_search", time.Since(start), false)
			return nil, 0, nil, AllDocuments, err
		}
	}

	results, err := r.page(ctx, filter, parsedQuery)
	if err == nil && slices.Contains(filter.Types, ResultTypeAsset) {
		// A page that is full without documents only needs their number, which is not worth waiting for
		places := r.placesFor(parsedQuery.GetFreeText(), filter)
		began := time.Now()
		full := len(results) >= filter.Limit && (filter.Sort == "" || filter.Sort == SortRelevance) && len(places) == 0
		filter.texts = r.findTexts(ctx, parsedQuery.GetFreeText(), filter, parsedQuery, full)
		filter.texts.places = places
		switch {
		case full || len(filter.texts.ids) == 0:
		case len(places) > 0 && len(results) >= filter.Limit:
			// A full page of names can do without the documents, so moving them up gets what finding them left of their time
			if placed, late := r.pageWithin(ctx, r.textLimit-time.Since(began), filter, parsedQuery); late == nil {
				results = placed
			} else {
				log.Debug().Err(late).Msg("A search lists documents after everything else, as they could not be moved up in time")
			}
		default:
			results, err = r.page(ctx, filter, parsedQuery)
		}
	}
	if err != nil {
		r.recorder.RecordDBQuery(ctx, "unified_search", time.Since(start), false)
		return nil, 0, nil, AllDocuments, err
	}

	facets, total, err := r.buildFacetsParallel(ctx, parsedQuery.GetFreeText(), filter, parsedQuery)
	if err != nil {
		r.recorder.RecordDBQuery(ctx, "unified_search", time.Since(start), false)
		return nil, 0, nil, AllDocuments, fmt.Errorf("building facets: %w", err)
	}

	r.NameMatchedColumns(ctx, parsedQuery.GetFreeText(), results)

	r.recorder.RecordDBQuery(ctx, "unified_search", time.Since(start), true)
	return results, total, facets, filter.texts.searched, nil
}

// pageWithin is page with a limit on its time.
func (r *PostgresRepository) pageWithin(ctx context.Context, limit time.Duration, filter Filter, parsedQuery *query.Query) ([]*Result, error) {
	// As in readTexts, Postgres itself keeps to the limit and the context is for what comes before it
	ctx, cancel := context.WithTimeout(ctx, limit+r.textLimit)
	defer cancel()
	filter.texts.limit = max(limit, time.Millisecond)
	return r.page(ctx, filter, parsedQuery)
}

// page reads the results that a filter asks for.
func (r *PostgresRepository) page(ctx context.Context, filter Filter, parsedQuery *query.Query) ([]*Result, error) {
	sqlQuery, params := r.buildOptimizedSearchQuery(parsedQuery.GetFreeText(), filter, parsedQuery)
	batch := r.sendSteady(ctx, sqlQuery, params, filter.texts.limit)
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

// classifyQuery determines the optimal search strategy based on query characteristics
func classifyQuery(q string) queryType {
	q = strings.TrimSpace(q)
	if q == "" {
		return queryTypeEmpty
	}

	words := strings.Fields(q)
	hasSpecialChars := strings.ContainsAny(q, searchOperatorChars)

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

// textArms are the ways a row can match a search's text, best first, and the parameters they use. No row is in two of them. The list of results and its counts both use them, so they never disagree about what matched.
func textArms(searchQuery string, texts foundTexts) ([]textArm, []any) {
	const likeness = "word_similarity($1, name)"
	var name, nameRank, tsquery string
	var params []any
	kind, searchQuery, fn, text, ranker := wordsOf(searchQuery)
	switch kind {
	case queryTypePrefix:
		name = "(lower(name) = $1 OR lower(name) LIKE $1 || '%')"
		nameRank = "CASE WHEN lower(name) = $1 THEN 1000.0 ELSE 500.0 END"
		tsquery, params = fn+"('english', $2)", []any{strings.ToLower(searchQuery), text}
	case queryTypeFuzzy:
		name = "(name %> $1 OR lower(name) = ANY($3))"
		tsquery, params = fn+"('english', $2)", []any{searchQuery, text, OtherNumbers(searchQuery)}
		// The word itself ranks 101 and its plural just after it, before the names that only hold it
		nameRank = fmt.Sprintf(`CASE
			WHEN lower(name) = ANY($3) THEN 100.999
			WHEN %[1]s >= %[2]g THEN %[1]s * 100 + similarity(name, $1)
			WHEN search_text @@ %[3]s THEN 1 + ts_rank(search_text, %[3]s, 32)
			ELSE COALESCE((SELECT ts_rank(words, %[3]s, 32) FROM search_words WHERE of_type = type AND of_id = entity_id AND words @@ %[3]s), %[1]s / 1000) END`, likeness, nearName, tsquery)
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
		params = append(params, texts.ids, texts.ranks)
		arms = append(arms, textArm{
			from:  fmt.Sprintf("unnest($%d::text[], $%d::real[]) found(of_id, of_rank) JOIN search_index ON type = 'asset' AND entity_id = of_id", len(params)-1, len(params)),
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
	arms = append([]textArm{{from: "search_index", where: name, rank: nameRank}}, arms...)
	if parts := Levels(searchQuery); len(parts) > 1 {
		// marts.refunds in full is the table refunds in marts, before what only mentions both
		params = append(params, strings.ToLower(parts[len(parts)-1]))
		there := fmt.Sprintf("(lower(name) = $%d AND COALESCE(right(mrn, length($1) + 1) IN ('.' || lower($1), '/' || lower($1)), FALSE))", len(params))
		for i := range arms {
			arms[i].but = strings.TrimPrefix(arms[i].but+" AND NOT "+there, " AND ")
		}
		arms = append([]textArm{{from: "search_index", where: there, rank: "101"}}, arms...)
	}
	return arms, params
}

// rows is the FROM and WHERE of an arm. OFFSET 0 keeps Postgres from moving the checks for earlier arms and for partitions down to the rows of the whole catalog.
func (a textArm) rows(filters, fold string) string {
	matching := fmt.Sprintf("FROM %s WHERE %s AND %s", a.from, a.where, filters)
	var last []string
	for _, clause := range []string{a.but, fold} {
		if clause != "" {
			last = append(last, clause)
		}
	}
	if len(last) == 0 {
		return matching
	}
	return fmt.Sprintf("FROM (SELECT * %s OFFSET 0) matching WHERE %s", matching, strings.Join(last, " AND "))
}

// buildTextSearchQuery lists what a search's text matches: names like it first, then what the full text holds.
func (r *PostgresRepository) buildTextSearchQuery(searchQuery string, filter Filter, parsedQuery *query.Query) (string, []interface{}) {
	arms, params := textArms(searchQuery, filter.texts)
	whereClauses, params, _ := r.buildFilterClauses(filter, parsedQuery, params, len(params))
	filters := strings.Join(whereClauses, " AND ")
	fold, params := foldClause(filter.fold, params)
	limitParam, offsetParam := len(params)+1, len(params)+2
	params = append(params, filter.Limit, filter.Offset)

	byRelevance := filter.Sort == "" || filter.Sort == SortRelevance
	places := filter.texts.places
	if len(filter.texts.ids) == 0 {
		places = nil
	}
	var ctes, all []string
	for i, arm := range arms {
		limit := ""
		if arm.windowed {
			limit = fmt.Sprintf("LIMIT %d", structuredResultWindow)
			if i > 0 && byRelevance && (arm.below > 0 || len(places) == 0) {
				// The page is full of better matches, so there is no need to look for more.
				limit = fmt.Sprintf("AND (SELECT COUNT(*) FROM (%s) better WHERE rank >= %d) < $%d::int + $%d::int ", strings.Join(all, " UNION ALL "), arm.below, limitParam, offsetParam) + limit
			}
		}
		ctes = append(ctes, fmt.Sprintf(`arm%d AS (
			SELECT type, entity_id, name, description, url_path, %s AS rank,
			       updated_at, asset_type, primary_provider, providers, tags, mrn, created_by, created_at
			%s
			%s
		)`, i, arm.rank, arm.rows(filters, fold), limit))
		all = append(all, fmt.Sprintf("SELECT * FROM arm%d", i))
	}
	from, order := "("+strings.Join(all, " UNION ALL ")+") matches", orderBy(filter.Sort, "rank DESC, updated_at DESC")
	if len(places) > 0 {
		from, order = placed(strings.Join(all[:len(all)-1], " UNION ALL "), all[len(all)-1], fmt.Sprintf("$%d::int + $%d::int", limitParam, offsetParam), places)
	}
	return fmt.Sprintf(`
		WITH %s
		SELECT type, entity_id, name, description, url_path, rank::real,
		       updated_at, asset_type, primary_provider, providers, tags, mrn, created_by, created_at
		FROM %s%s
		ORDER BY %s
		LIMIT $%d OFFSET $%d
	`, strings.Join(ctes, ", "), from, popularJoin(filter.Sort), order, limitParam, offsetParam), params
}

// windowSQL selects columns of the first structuredResultWindow rows that match a search's text and filters.
func (r *PostgresRepository) windowSQL(columns, searchQuery string, filter Filter, parsedQuery *query.Query) (string, []interface{}) {
	arms, params := []textArm{{from: "search_index", where: "TRUE"}}, []any(nil)
	if strings.TrimSpace(searchQuery) != "" {
		arms, params = textArms(searchQuery, filter.texts)
	}
	whereClauses, params, _ := r.buildFilterClauses(filter, parsedQuery, params, len(params))
	filters := strings.Join(whereClauses, " AND ")
	fold, params := foldClause(filter.fold, params)
	var ctes, all []string
	for i, arm := range arms {
		left := fmt.Sprint(structuredResultWindow)
		if i > 0 {
			left = fmt.Sprintf("%d - (SELECT COUNT(*) FROM (%s) better)", structuredResultWindow, strings.Join(all, " UNION ALL "))
		}
		ctes = append(ctes, fmt.Sprintf("arm%d AS (SELECT %s %s LIMIT %s)", i, columns, arm.rows(filters, fold), left))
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
		params = append(params, filter.Owners)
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

	facets := emptyFacets()

	baseWhere, baseParams := r.buildListingFacetWhereClause(filter)

	// Owners take as long as all the other counts together, so they are counted beside them
	owned := make(chan []OwnerFacetValue, 1)
	go func() {
		owners := []OwnerFacetValue{}
		defer func() { owned <- owners }()
		defer fault.Caught(nil, "Counting the owners of a search failed")
		owners = r.ownerFacets(ctx, baseWhere, baseParams)
	}()

	// For unfiltered empty queries, use cached facets from summary_counts
	// This avoids expensive GROUP BY and UNNEST queries on the full table
	if len(filter.AssetTypes) == 0 && len(filter.Providers) == 0 && len(filter.Tags) == 0 && len(filter.Owners) == 0 {
		facets, total, err := r.buildCachedFacets(ctx, filter)
		if err != nil {
			return facets, total, err
		}
		// The cache counts every type the viewer may see, so it answers only when the search is for all of them; otherwise the counts are computed
		if namesEveryType(filter.Types, facets.Types) {
			facets.Owners = <-owned
			return facets, total, nil
		}
	}

	// For listing queries with filters, compute facets (filtered queries are fast)
	// Type and asset_type facets (single query, no unnest)
	typeQuery := fmt.Sprintf(`
		SELECT type, asset_type, COUNT(*) as cnt
		FROM search_index
		%s
		GROUP BY type, asset_type
	`, baseWhere)

	rows, err := r.db.Query(ctx, typeQuery, baseParams...)
	if err != nil {
		return nil, 0, fmt.Errorf("querying type facets: %w", err)
	}
	defer rows.Close()

	total := 0
	assetTypeCounts := make(map[string]int)

	for rows.Next() {
		var t string
		var assetType *string
		var count int
		if err := rows.Scan(&t, &assetType, &count); err != nil {
			return nil, 0, fmt.Errorf("scanning type facet: %w", err)
		}
		facets.Types[ResultType(t)] += count
		total += count
		if assetType != nil && t == "asset" {
			assetTypeCounts[*assetType] += count
		}
	}
	if rows.Err() != nil {
		return nil, 0, rows.Err()
	}

	// Convert asset type counts to sorted slice
	for at, count := range assetTypeCounts {
		facets.AssetTypes = append(facets.AssetTypes, FacetValue{Value: at, Count: count})
	}
	sortFacetValues(facets.AssetTypes)
	if len(facets.AssetTypes) > maxFacetResults {
		facets.AssetTypes = facets.AssetTypes[:maxFacetResults]
	}

	defer func() { facets.Owners = <-owned }()

	// Provider and tag facets (with unnest, but no search filter so faster)
	if err := r.computeArrayFacets(ctx, baseWhere, baseParams, facets); err != nil {
		// Non-fatal: return partial facets
		return facets, total, nil
	}

	return facets, total, nil
}

// buildWindowFacets counts the first structuredResultWindow rows that match a search's text and filters, all in one query so that the rows are found once.
func (r *PostgresRepository) buildWindowFacets(ctx context.Context, searchQuery string, filter Filter, parsedQuery *query.Query) (*Facets, int, error) {
	facets := emptyFacets()
	matches, params := r.windowSQL("type, entity_id, asset_type, providers, tags", searchQuery, filter, parsedQuery)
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
		SELECT 'owner', o.owner_id, COUNT(*), o.owner_kind, MAX(o.owner_name)
		FROM matches JOIN (%s) o ON o.entity_type = matches.type AND o.entity_id = matches.entity_id
		GROUP BY o.owner_id, o.owner_kind
		ORDER BY 3 DESC, 5 ASC, 2 ASC`, matches, entityOwnersSQL("ARRAY(SELECT entity_id FROM matches)")), params, 0)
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

// ownerFacets counts results per owner for the owner facet of a listing. It is best effort: on failure the facet is left empty.
func (r *PostgresRepository) ownerFacets(ctx context.Context, whereSQL string, params []interface{}) []OwnerFacetValue {
	owners := []OwnerFacetValue{}
	q := fmt.Sprintf(`
		SELECT o.owner_id, o.owner_kind, MAX(o.owner_name), COUNT(*) AS cnt
		FROM (SELECT type, entity_id FROM search_index %s) si
		JOIN (%s) o ON o.entity_type = si.type AND o.entity_id = si.entity_id
		GROUP BY o.owner_id, o.owner_kind
		ORDER BY cnt DESC, 3 ASC
		LIMIT %d`, whereSQL, entityOwnersSQL(""), maxFacetResults)
	rows, err := r.db.Query(ctx, q, params...)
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

// sortFacetValues sorts facet values by count descending
func sortFacetValues(fv []FacetValue) {
	for i := 0; i < len(fv); i++ {
		for j := i + 1; j < len(fv); j++ {
			if fv[j].Count > fv[i].Count {
				fv[i], fv[j] = fv[j], fv[i]
			}
		}
	}
}

// buildListingFacetWhereClause builds WHERE clause for listing facets (no search text)
func (r *PostgresRepository) buildListingFacetWhereClause(filter Filter) (string, []interface{}) {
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
		params = append(params, filter.Owners)
	}

	if fold, folded := foldClause(filter.fold, params); fold != "" {
		whereClauses, params = append(whereClauses, fold), folded
	}
	return "WHERE " + strings.Join(whereClauses, " AND "), params
}

// computeArrayFacets computes provider and tag facets
func (r *PostgresRepository) computeArrayFacets(ctx context.Context, baseWhere string, baseParams []interface{}, facets *Facets) error {
	// Provider facets
	providerQuery := fmt.Sprintf(`
		SELECT p, COUNT(*) as cnt
		FROM (
			SELECT unnest(providers) as p
			FROM search_index
			%s
			AND type = 'asset' AND providers IS NOT NULL
		) sub
		GROUP BY p
		ORDER BY cnt DESC
		LIMIT %d
	`, baseWhere, maxFacetResults)

	rows, err := r.db.Query(ctx, providerQuery, baseParams...)
	if err != nil {
		return fmt.Errorf("querying provider facets: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var val string
		var count int
		if err := rows.Scan(&val, &count); err != nil {
			return fmt.Errorf("scanning provider facet: %w", err)
		}
		facets.Providers = append(facets.Providers, FacetValue{Value: val, Count: count})
	}
	if rows.Err() != nil {
		return rows.Err()
	}

	// Tag facets
	tagQuery := fmt.Sprintf(`
		SELECT t, COUNT(*) as cnt
		FROM (
			SELECT unnest(tags) as t
			FROM search_index
			%s
			AND tags IS NOT NULL AND array_length(tags, 1) > 0
		) sub
		WHERE t <> ''
		GROUP BY t
		ORDER BY cnt DESC
		LIMIT %d
	`, baseWhere, maxFacetResults)

	rows2, err := r.db.Query(ctx, tagQuery, baseParams...)
	if err != nil {
		return fmt.Errorf("querying tag facets: %w", err)
	}
	defer rows2.Close()

	for rows2.Next() {
		var val string
		var count int
		if err := rows2.Scan(&val, &count); err != nil {
			return fmt.Errorf("scanning tag facet: %w", err)
		}
		facets.Tags = append(facets.Tags, FacetValue{Value: val, Count: count})
	}

	return rows2.Err()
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

// namesEveryType reports whether a type filter covers every type counted.
func namesEveryType(filter []ResultType, indexed map[ResultType]int) bool {
	named := make(map[ResultType]bool, len(filter))
	for _, t := range filter {
		named[t] = true
	}
	for t, n := range indexed {
		if n > 0 && !named[t] {
			return false
		}
	}
	return true
}

// buildCachedFacets reads pre-computed facet counts from summary_counts table.
// This is used for empty/browse queries where computing facets on-the-fly is expensive.
// The summary_counts table is maintained by triggers on the source tables.
func (r *PostgresRepository) buildCachedFacets(ctx context.Context, filter Filter) (*Facets, int, error) {
	facets := &Facets{
		Types:      make(map[ResultType]int),
		AssetTypes: []FacetValue{},
		Providers:  []FacetValue{},
		Tags:       []FacetValue{},
		Owners:     []OwnerFacetValue{},
	}

	// The cache counts every asset, so what the search leaves out is taken off again.
	hidden, err := r.hiddenAssetCounts(ctx, filter)
	if err != nil {
		return nil, 0, err
	}

	rows, err := r.db.Query(ctx, `
		SELECT dimension, key, count
		FROM summary_counts
		WHERE count > 0 AND NOT (dimension = 'tag' AND key = '')
		ORDER BY
			CASE dimension
				WHEN 'entity_type' THEN 1
				WHEN 'type' THEN 2
				WHEN 'provider' THEN 3
				WHEN 'tag' THEN 4
			END,
			count DESC, key ASC
	`)
	if err != nil {
		return nil, 0, fmt.Errorf("querying cached facets: %w", err)
	}
	defer rows.Close()

	visible := map[ResultType]bool{}
	for _, t := range VisibleTypes(filter.Viewer) {
		visible[t] = true
	}
	total := 0

	for rows.Next() {
		var dimension, key string
		var count int
		if err := rows.Scan(&dimension, &key, &count); err != nil {
			return nil, 0, fmt.Errorf("scanning cached facet: %w", err)
		}
		if count -= hidden[asset.CountKey{Dimension: dimension, Key: key}]; count <= 0 {
			continue
		}

		switch dimension {
		case "entity_type":
			// A type the viewer may not see is left out altogether, so that not even its count shows
			if !visible[ResultType(key)] {
				continue
			}
			facets.Types[ResultType(key)] = count
			total += count
		case "type":
			// Asset types for the AssetTypes facet (table, dashboard, etc.)
			facets.AssetTypes = append(facets.AssetTypes, FacetValue{Value: key, Count: count})
		case "provider":
			// Providers for the Providers facet
			facets.Providers = append(facets.Providers, FacetValue{Value: key, Count: count})
		case "tag":
			facets.Tags = append(facets.Tags, FacetValue{Value: key, Count: count})
		}
	}

	if rows.Err() != nil {
		return nil, 0, rows.Err()
	}

	// Taking hidden assets off can leave a count below the one after it
	if len(hidden) > 0 {
		for _, values := range [][]FacetValue{facets.AssetTypes, facets.Providers, facets.Tags} {
			slices.SortStableFunc(values, func(a, b FacetValue) int { return b.Count - a.Count })
		}
	}
	// Limit facet slices to maxFacetResults
	if len(facets.AssetTypes) > maxFacetResults {
		facets.AssetTypes = facets.AssetTypes[:maxFacetResults]
	}
	if len(facets.Providers) > maxFacetResults {
		facets.Providers = facets.Providers[:maxFacetResults]
	}
	if len(facets.Tags) > maxFacetResults {
		facets.Tags = facets.Tags[:maxFacetResults]
	}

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
