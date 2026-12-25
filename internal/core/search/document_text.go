package search

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/marmot/internal/safetext"
	"github.com/rs/zerolog/log"
)

// searchedPlugins are the plugins whose documents a search reads. A plugin belongs here once it is known to store only items that everybody who may view assets here may see at the source too: any other, a community plugin included, counts as one that may bring restricted pages. Its documents are found from the moment its name is added, as the words of all are kept. The empty name stands for what somebody wrote through the API, which was put here for everybody to read.
var searchedPlugins = []string{"", "gitea", "github", "markdown"}

// searchedSQL holds for a row of document_words when every document of the asset may be searched.
var searchedSQL = "plugins <@ '{\"" + strings.Join(searchedPlugins, `","`) + "\"}'::text[]"

// passagePlaces are the places among the results, the first being 1, that the best matches in the text of documents take when better kinds of matches would push them further down. Without any they come after everything else.
var passagePlaces = []int{}

// placed orders results by relevance with the best matches in documents, whose rank is below 0, at the given places at the latest.
func placed(matches string, places []int) (from, order string) {
	const best = "rank DESC, updated_at DESC, entity_id ASC"
	moved := "CASE"
	for i, place := range places {
		// Half a place before the one that stands there without it, and each that moved before it takes one place itself
		moved += fmt.Sprintf(" WHEN rank < 0 AND of_kind = %d THEN LEAST(nth, %d - 0.5)", i+1, place-i)
	}
	from = fmt.Sprintf("(SELECT *, row_number() OVER (ORDER BY %[1]s) AS nth, row_number() OVER (PARTITION BY rank < 0 ORDER BY %[1]s) AS of_kind FROM (%[2]s) found) matches", best, matches)
	return from, moved + " ELSE nth END, entity_id ASC"
}

const (
	// maxPassage is how many letters of a document a result shows.
	maxPassage = 240
	// maxLead is how many of them may stand before the first word searched for.
	maxLead = 80
)

var (
	linkText = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	// linkRest is what is left of a link that the passage begins or ends in.
	linkRest = regexp.MustCompile(`\]\([^)\s]*\)?`)
	sentence = regexp.MustCompile(`[.!?:]\s+|\n+`)
	markup   = regexp.MustCompile("(^|\\s)#{1,6}\\s|\\*\\*|[|`]|(^|\\s)[-:]{3,}(\\s|$)")
)

// passage is a piece of a document as one short line, without the marks of Markdown. lead is the text just before the piece, of which the passage has what belongs to its first sentence.
func passage(lead, text string) string {
	if ends := sentence.FindAllStringIndex(lead, -1); len(ends) > 0 {
		lead = lead[ends[len(ends)-1][1]:]
	}
	begins := ""
	if letters := []rune(lead); len(letters) >= maxLead {
		// The first word may be cut
		_, lead, _ = strings.Cut(string(letters[len(letters)-maxLead:]), " ")
		begins = "…"
	}
	text = linkText.ReplaceAllString(safetext.Line(lead+text), "$1")
	text = markup.ReplaceAllString(linkRest.ReplaceAllString(text, " "), " ")
	if text = strings.Join(strings.Fields(text), " "); text == "" {
		return ""
	}
	if letters := []rune(begins + text); len(letters) > maxPassage {
		return strings.TrimSpace(string(letters[:maxPassage-1])) + "…"
	}
	return begins + text
}

// quotePassages sets the passage of its documents that an asset was found by, for the words that nothing else shown of it has. all is every word of the search, and the passage is where most of them stand together.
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
	rows, err := r.db.Query(ctx, `
		SELECT id, source, updated_at, substr(content, greatest(1, at - $4), least(at - 1, $4)), piece
		FROM (SELECT want.id, doc.*, ts_headline('english', doc.content, to_tsquery('english', $3), 'StartSel="", StopSel="", MinWords=25, MaxWords=45') AS piece
		FROM unnest($1::text[], $2::text[]) want(id, query)
		JOIN document_words ON of_type = 'asset' AND of_id = want.id AND words @@ to_tsquery('english', want.query) AND `+searchedSQL+`
		JOIN assets a ON a.id = want.id
		CROSS JOIN LATERAL (
			SELECT CASE WHEN document_plugin(d.source) = '' THEN d.source ELSE split_part(d.source, '|', -1) END AS source, d.updated_at, left(d.content, 200000) AS content FROM documentation d
			WHERE d.mrn = a.mrn AND to_tsvector('english', left(d.content, 200000)) @@ to_tsquery('english', want.query)
			ORDER BY d.updated_at DESC, d.source LIMIT 1
		) doc) found, LATERAL greatest(1, strpos(content, piece)) at`, ids, queries, strings.Join(all, " | "), maxLead)
	if err != nil {
		return fmt.Errorf("looking for passages: %w", err)
	}
	found := map[string]*MatchedPassage{}
	var id, source, lead, text string
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &source, &at, &lead, &text}, func() error {
		if text = passage(lead, text); text != "" {
			found[id] = &MatchedPassage{Text: text, Source: source, UpdatedAt: at}
		}
		return nil
	}); err != nil {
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
		f.done = true
		return nil
	}
	log.Info().Int("assets", filled).Msg("The stored documents of more assets can be searched")
	return nil
}
