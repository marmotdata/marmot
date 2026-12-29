package search

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/marmot/internal/query"
	"github.com/marmotdata/marmot/internal/safetext"
	"github.com/rs/zerolog/log"
)

// searchedPlugins are the plugins whose documents a search reads. A plugin belongs here once it is known to store no page that its source shows only to some of those who may open the space or repository it is in: any other, a community plugin included, counts as one that may bring restricted pages. Private repositories are in, as whoever set up the pipeline chose to bring them here for everybody who may view assets. Its documents are found from the moment its name is added, as the words of all are kept. The empty name stands for what somebody wrote through the API, which was put here for everybody to read.
var searchedPlugins = []string{"", "gitea", "github", "markdown"}

// searchedSQL holds for a row of document_words when every document of the asset may be searched.
var searchedSQL = "plugins <@ '{\"" + strings.Join(searchedPlugins, `","`) + "\"}'::text[]"

// textLimit is how long a search waits for the documents that match it, and then for their passages. Past it, and when they cannot be read, it answers without them.
const textLimit = 250 * time.Millisecond

// documentsLeft is the instance setting that is there until the documents stored by a release that did not search them are filled in.
const documentsLeft = "search.documents_left"

// foundTexts are assets whose documents have the words of a search, with how well they fit.
type foundTexts struct {
	ids   []string
	ranks []float32
	// searched says how much was looked at to find them.
	searched DocumentsSearched
	// places are where the best of them go.
	places []int
	// limit is the time that listing them among the others may take, 0 for any.
	limit time.Duration
}

// phraseWindow is how many documents with the words of a phrase are read to see whether they have the phrase. The index knows which words a document has and not where, and reading one takes a small part of what ranking it does.
const phraseWindow = 4 * structuredResultWindow

// findTexts looks for a search's words in documents, the same time and again however many have them: ranking reads all the words of a page, so it is done for the first structuredResultWindow that the index gives and for no more. counted says that only their number is of use, so they are not ranked and get a fifth of the time.
func (r *PostgresRepository) findTexts(ctx context.Context, searchQuery string, filter Filter, parsedQuery *query.Query, counted bool) foundTexts {
	if classifyQuery(searchQuery) == queryTypeEmpty {
		return foundTexts{}
	}
	_, _, fn, text, ranker := wordsOf(searchQuery)
	from, where, params := "document_words", "of_type = 'asset'", []any{text}
	if len(filter.AssetTypes)+len(filter.Providers)+len(filter.Tags)+len(filter.Owners) > 0 || parsedQuery.HasStructuredFilters() {
		// Else the first ones may all be of another kind than asked for
		var clauses []string
		clauses, params, _ = r.buildFilterClauses(filter, parsedQuery, params, len(params))
		from, where = "document_words JOIN search_index ON type = of_type AND entity_id = of_id", where+" AND "+strings.Join(clauses, " AND ")
	}
	limit, rank, phrases := r.textLimit, ranker+"(words, asked, 32)", phraseWindow
	if counted {
		limit, rank, phrases = limit/5, "0::real", structuredResultWindow
	}
	// loose is the query without the order of its words, which is for the index. Under a NOT it would leave out more than was asked, so then it is the query itself.
	found, full := foundTexts{}, false
	err := r.readTexts(ctx, limit, fmt.Sprintf(`
		WITH q AS MATERIALIZED (
			SELECT asked, CASE WHEN asked::text LIKE '%%!%%' THEN asked ELSE regexp_replace(asked::text, '<(-|\d+)>', '&', 'g')::tsquery END AS loose FROM %[1]s('english', $1) asked
		), most AS MATERIALIZED (SELECT CASE WHEN asked = loose THEN %[2]d ELSE %[3]d END AS n FROM q
		), found AS MATERIALIZED (
			SELECT of_id FROM %[4]s WHERE words @@ (SELECT loose FROM q) AND %[5]s AND %[6]s LIMIT (SELECT n FROM most)
		), fits AS (
			SELECT of_id, %[7]s AS fit FROM found JOIN document_words USING (of_id), q WHERE of_type = 'asset' AND (asked = loose OR words @@ asked) LIMIT %[2]d
		)
		SELECT (SELECT count(*) FROM found) >= n OR EXISTS (SELECT 1 FROM instance_settings WHERE key = '%[8]s'), of_id, fit FROM most LEFT JOIN fits ON TRUE`,
		fn, structuredResultWindow, phrases, from, searchedSQL, where, rank, documentsLeft), params, func(rows pgx.CollectableRow) error {
		var id *string
		var rank *float32
		if err := rows.Scan(&full, &id, &rank); err != nil || id == nil {
			return err
		}
		found.ids, found.ranks = append(found.ids, *id), append(found.ranks, *rank)
		return nil
	})
	switch {
	case err != nil && counted:
		log.Debug().Err(err).Msg("The number of a search's matches leaves out documents, as they could not be read in time")
		return foundTexts{searched: NoDocuments}
	case err != nil:
		log.Warn().Err(err).Msg("A search answers without the text of documents, as they could not be read in time")
		return foundTexts{searched: NoDocuments}
	case full && !counted:
		found.searched = SomeDocuments
	}
	return found
}

// readTexts runs a query over documents within a limit. It keeps to the indexes: the words of a page are stored apart from its row, which Postgres does not count when it takes reading all rows for the quicker way.
func (r *PostgresRepository) readTexts(ctx context.Context, limit time.Duration, sql string, params []any, row func(pgx.CollectableRow) error) error {
	// Postgres itself keeps to the limit, which spares the connection. This is for what comes before it: a free connection, and a lock on the table while the query is prepared.
	ctx, cancel := context.WithTimeout(ctx, limit+textLimit)
	defer cancel()
	batch := &pgx.Batch{}
	batch.Queue(`SELECT set_config('statement_timeout', $1, true), set_config('enable_seqscan', 'off', true), set_config('plan_cache_mode', 'force_custom_plan', true)`, fmt.Sprint(max(1, limit.Milliseconds())))
	batch.Queue(sql, params...)
	results := r.db.SendBatch(ctx, batch)
	defer func() { _ = results.Close() }()
	_, _ = results.Exec() // an error here comes back from the query too
	rows, err := results.Query()
	if err != nil {
		return err
	}
	_, err = pgx.CollectRows(rows, func(found pgx.CollectableRow) (struct{}, error) { return struct{}{}, row(found) })
	return err
}

// passagePlaces are the places among the results, the first being 1, that the best matches in the text of documents take when better kinds of matches would push them further down. Without any they come after everything else.
var passagePlaces = []int{9, 10}

// wholeWord is a word long enough to look for in documents before all names are listed. With one or two letters somebody is still typing a name.
var wholeWord = regexp.MustCompile(`[\p{L}\p{N}]{3}`)

// placesFor are the places that documents have in the results a filter asks for, none when this page ends before the first of them.
func (r *PostgresRepository) placesFor(searchQuery string, filter Filter) []int {
	if len(r.passagePlaces) == 0 || filter.Offset+filter.Limit < r.passagePlaces[0] || filter.Sort != "" && filter.Sort != SortRelevance || !wholeWord.MatchString(searchQuery) {
		return nil
	}
	return r.passagePlaces
}

// placed orders results by relevance with the best of texts, the matches in documents, at the given places at the latest. others all rank above them, and no more than the first upTo of either can be on the page.
func placed(others, texts, upTo string, places []int) (from, order string) {
	const best = "rank DESC, updated_at DESC, entity_id ASC"
	moved := "CASE"
	for i, place := range places {
		// Half a place before the one that stands there without it, and each that moved before it takes one place itself
		moved += fmt.Sprintf(" WHEN of_kind = %d THEN LEAST(nth, %d - 0.5)", i+1, place-i)
	}
	from = fmt.Sprintf(`(SELECT *, row_number() OVER (ORDER BY %[1]s) AS nth FROM (
		(SELECT *, NULL::bigint AS of_kind FROM (%[2]s) others ORDER BY %[1]s LIMIT %[4]s)
		UNION ALL
		(SELECT *, row_number() OVER (ORDER BY %[1]s) FROM (%[3]s) texts ORDER BY %[1]s LIMIT %[4]s)) found) matches`, best, others, texts, upTo)
	return from, moved + " ELSE nth END, " + best
}

const (
	// maxPassage is how many letters of a document a result shows.
	maxPassage = 180
	// maxLead is how many of them may stand before the first word searched for.
	maxLead = 80
)

var (
	linkText = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	// linkRest is what is left of a link that the passage begins or ends in.
	linkRest = regexp.MustCompile(`\]\([^)\s]*\)?`)
	sentence = regexp.MustCompile(`[.!?:]\s+|\n+`)
	// bullet is the mark of a list that the passage begins with.
	bullet = regexp.MustCompile(`^\s*[-*+]\s+`)
	markup = regexp.MustCompile("(^|\\s)#{1,6}\\s|\\*\\*|[|`]|(^|\\s)[-:]{3,}(\\s|$)")
)

// passage is a piece of a document as one short line, without the marks of Markdown. lead is the text just before the piece, of which the passage has what belongs to its first sentence.
func passage(lead, text string) string {
	if ends := sentence.FindAllStringIndex(lead, -1); len(ends) > 0 {
		lead = lead[ends[len(ends)-1][1]:]
	}
	// The words searched for are in the piece, so what is before it takes only the room that is left
	begins, room := "", min(maxLead, max(0, maxPassage-len([]rune(text))))
	if letters := []rune(lead); len(letters) >= maxLead || len(letters) > room {
		// The first word may be cut
		_, lead, _ = strings.Cut(string(letters[len(letters)-room:]), " ")
		begins = "…"
	}
	text = linkText.ReplaceAllString(safetext.Line(bullet.ReplaceAllString(lead+text, "")), "$1")
	text = markup.ReplaceAllString(linkRest.ReplaceAllString(text, " "), " ")
	if text = strings.Join(strings.Fields(text), " "); text == "" {
		return ""
	}
	if letters := []rune(begins + text); len(letters) > maxPassage {
		return strings.TrimSpace(string(letters[:maxPassage-1])) + "…"
	}
	return begins + text
}

// quotePassages sets the passage of its documents that an asset was found by, for the words that nothing else shown of it has. all is every word of the search, and the passage is where most of them stand together. A document can have none of them, when its asset was found by words of the name or the description in another form, and then it isn't quoted.
func (r *PostgresRepository) quotePassages(ctx context.Context, results []*Result, unseen map[string][]string, all []string) error {
	var ids, queries []string
	for _, res := range results {
		if res.Type == ResultTypeAsset && len(unseen[res.ID]) > 0 && res.MatchedColumn == "" && res.MatchedComment == "" {
			ids, queries = append(ids, res.ID), append(queries, strings.Join(unseen[res.ID], " | "))
		}
	}
	if len(ids) == 0 {
		return nil
	}
	found := map[string]*MatchedPassage{}
	err := r.readTexts(ctx, r.textLimit, `
		SELECT id, source, updated_at, substr(content, greatest(1, at - $4), least(at - 1, $4)), piece
		FROM (SELECT want.id, doc.*, ts_headline('english', doc.content, to_tsquery('english', $3), 'StartSel="", StopSel="", MinWords=20, MaxWords=30') AS piece
		FROM unnest($1::text[], $2::text[]) want(id, query)
		JOIN document_words ON of_type = 'asset' AND of_id = want.id AND words @@ to_tsquery('english', want.query) AND `+searchedSQL+`
		JOIN assets a ON a.id = want.id
		CROSS JOIN LATERAL (
			SELECT CASE WHEN document_plugin(d.source) = '' THEN d.source ELSE split_part(d.source, '|', -1) END AS source, d.updated_at, left(d.content, 200000) AS content FROM documentation d
			WHERE d.mrn = a.mrn AND (cardinality(plugins) = 1 OR to_tsvector('english', left(d.content, 200000)) @@ to_tsquery('english', want.query))
			ORDER BY d.updated_at DESC, d.source LIMIT 1
		) doc) found, LATERAL greatest(1, strpos(content, piece)) at
		WHERE to_tsvector('english', piece) @@ to_tsquery('english', $3)`, []any{ids, queries, strings.Join(all, " | "), maxLead}, func(rows pgx.CollectableRow) error {
		var id, source, lead, text string
		var at time.Time
		if err := rows.Scan(&id, &source, &at, &lead, &text); err != nil {
			return err
		}
		if text = passage(lead, text); text != "" {
			found[id] = &MatchedPassage{Text: text, Source: source, UpdatedAt: at}
		}
		return nil
	})
	// Past the limit those that were read stand, so that one long document does not take the passages of all
	if err != nil && len(found) == 0 {
		return fmt.Errorf("reading passages: %w", err)
	}
	for _, res := range results {
		p := found[res.ID]
		if p == nil || res.Type != ResultTypeAsset {
			continue
		}
		// The source is kept in small letters, and the asset has its name as it is written
		providers, _ := res.Metadata["providers"].([]string)
		for _, name := range providers {
			if strings.EqualFold(name, p.Source) {
				p.Source = name
			}
		}
		res.MatchedPassage = p
	}
	return nil
}

const (
	// DocumentWordsInterval is how often a server looks for documents that are stored and not searched yet, until it has found none.
	DocumentWordsInterval = time.Minute
	documentsAtOnce       = 50
)

// DocumentFiller has the documents found that were stored before searches read them. Run it on one server at a time.
type DocumentFiller struct {
	repo *PostgresRepository
	done bool
}

// NewDocumentFiller creates a filler for the documents in the repository's database.
func NewDocumentFiller(repo *PostgresRepository) *DocumentFiller { return &DocumentFiller{repo: repo} }

// Run fills in a few assets at a time, each few in a transaction of their own, and rests as long as they took. It goes on where an earlier one stopped, as it looks only for what is missing. An asset that is being saved is passed over and looked for again the next time.
func (f *DocumentFiller) Run(ctx context.Context) error {
	if f.done {
		return nil
	}
	after, filled := "", 0
	for {
		start := time.Now()
		var last *string
		var n int
		err := f.repo.db.QueryRow(ctx, `
			WITH missing AS MATERIALIZED (
				SELECT si.entity_id FROM search_index si
				WHERE si.type = 'asset' AND si.entity_id > $1 AND EXISTS (SELECT 1 FROM documentation d WHERE d.mrn = si.mrn)
				  AND NOT EXISTS (SELECT 1 FROM document_words w WHERE w.of_type = 'asset' AND w.of_id = si.entity_id)
				ORDER BY si.entity_id LIMIT $2
			), free AS MATERIALIZED (
				SELECT entity_id FROM search_index WHERE type = 'asset' AND entity_id IN (SELECT entity_id FROM missing) FOR NO KEY UPDATE SKIP LOCKED
			)
			SELECT (SELECT max(entity_id) FROM missing), (SELECT count(document_words_keep(entity_id)::text) FROM free)`, after, documentsAtOnce).Scan(&last, &n)
		if err != nil {
			return fmt.Errorf("reading the words of stored documents: %w", err)
		}
		if last == nil {
			break
		}
		after, filled = *last, filled+n
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Since(start)):
		}
	}
	if after == "" {
		if _, err := f.repo.db.Exec(ctx, `DELETE FROM instance_settings WHERE key = $1`, documentsLeft); err != nil {
			return fmt.Errorf("noting that all stored documents can be searched: %w", err)
		}
		f.done = true
		return nil
	}
	log.Info().Int("assets", filled).Msg("The stored documents of more assets can be searched")
	return nil
}
