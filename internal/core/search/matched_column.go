package search

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/safetext"
	"github.com/rs/zerolog/log"
)

var (
	camelBreak = regexp.MustCompile(`([\p{Ll}\p{Nd}])(\p{Lu})`)
	notWord    = regexp.MustCompile(`[^\p{L}\p{N}]+`)
)

// spelled writes a name or a word as its parts between underscores, so that _email begins a word in _work_email_ and not in _voicemail_.
func spelled(s string) string {
	return "_" + strings.Trim(notWord.ReplaceAllString(strings.ToLower(camelBreak.ReplaceAllString(s, "${1}_${2}")), "_"), "_") + "_"
}

// Words writes text as an external index is asked for it: in small letters, with names such as fct_orders and OrderItems split into their words.
func Words(text string) string {
	return strings.TrimSpace(strings.ReplaceAll(spelled(text), "_", " "))
}

// IndexedWords is text as an external index holds it: its Words, and a name in camel case as one word too.
func IndexedWords(text string) string {
	words := []string{}
	for _, w := range strings.Fields(text) {
		words = append(words, Words(w))
		if camelBreak.MatchString(w) {
			words = append(words, strings.TrimSpace(notWord.ReplaceAllString(strings.ToLower(w), " ")))
		}
	}
	return strings.Join(words, " ")
}

// has reports whether a word begins a word in text, or is one of its words in the plural or the singular.
func has(text, word string) bool {
	word = strings.Trim(word, "_")
	return strings.Contains(text, "_"+word) || slices.ContainsFunc(OtherNumbers(word), func(form string) bool { return strings.Contains(text, "_"+form+"_") })
}

// maxColumnsTried bounds how many columns of one asset are compared with a word.
const maxColumnsTried = 50

// NameMatchedColumns sets the column and the comment in the source that an asset was found by, or else the passage of a document, when a word searched for is not in what a result shows of it. It is best effort: a failure is logged and leaves them out.
func (r *PostgresRepository) NameMatchedColumns(ctx context.Context, searchQuery string, results []*Result) {
	words := strings.Fields(searchQuery)
	typing := !strings.ContainsAny(searchQuery, searchOperatorChars)
	// Only the last word may be the start of one
	queryOf := func(i int) string { return wordQuery(words[i], typing && i == len(words)-1 && len(searchQuery) > 2) }
	var all []string
	for i := range words {
		if query := queryOf(i); query != "" {
			all = append(all, query)
		}
	}
	unseen := map[string][]string{}
	var ids []string
	for _, res := range results {
		if res.Type != ResultTypeAsset {
			continue
		}
		shown := []string{res.Name}
		if res.Description != nil {
			shown = append(shown, *res.Description)
		}
		tags, _ := res.Metadata["tags"].([]string)
		text := spelled(strings.Join(append(shown, tags...), " "))
		for i, w := range words {
			if query := queryOf(i); query != "" && !has(text, spelled(w)) {
				unseen[res.ID] = append(unseen[res.ID], query)
			}
		}
		if len(unseen[res.ID]) > 0 {
			ids = append(ids, res.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	columns, comments, err := r.matchesIn(ctx, ids, unseen)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to name the columns and comments that search results matched by")
		return
	}
	for _, res := range results {
		if res.Type == ResultTypeAsset {
			res.MatchedColumn, res.MatchedComment = columns[res.ID], safetext.Line(comments[res.ID])
		}
	}
	if err := r.quotePassages(ctx, results, unseen, all); err != nil {
		log.Warn().Err(err).Msg("Failed to quote the documents that search results matched by")
	}
}

// wordQuery is the tsquery for one word of a search, or for what begins with it, and empty where there is nothing to look for: signs alone, or a word after a minus, which is one to leave out.
func wordQuery(w string, begins bool) string {
	if spelled(w) == "__" || w[0] == '-' {
		return ""
	}
	query := "'" + notWord.ReplaceAllString(w, "_") + "'"
	if begins {
		query += ":*"
	}
	return query
}

// What a query may match of an asset, the best first for each result: a comment of the asset itself, the name of a column, or else the comment of one.
const (
	byComment = iota
	byColumn
	byColumnComment
)

// matchesIn returns for each asset the shortest name of a column that one of its queries matches, or else of one whose comment does, and the asset's own comment when a query matches that. Postgres decides, as it did for the search, on the columns that look most like it.
func (r *PostgresRepository) matchesIn(ctx context.Context, ids []string, queries map[string][]string) (columns, comments map[string]string, err error) {
	schemas, said, err := r.described(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	var of, shown, texts, asked []string
	var by []int
	try := func(id string, kind int, show, text, query string) {
		of, by, shown, texts, asked = append(of, id), append(by, kind), append(shown, show), append(texts, text), append(asked, query)
	}
	for id, schema := range schemas {
		all := asset.Columns(schema)
		for _, q := range queries[id] {
			word := strings.Trim(q, "':*")
			if said[id] != "" {
				try(id, byComment, said[id], said[id], q)
			}
			alike := func(c asset.SchemaColumn) int {
				name := spelled(c.Name)
				switch {
				case has(name, spelled(word)), strings.HasPrefix(strings.ToLower(c.Name), strings.ToLower(word)):
					return 0
				case strings.Contains(name, "_"+string([]rune(strings.ToLower(word))[:1])):
					return 1
				case c.Comment != "":
					return 2
				}
				return 3
			}
			tried := slices.DeleteFunc(slices.Clone(all), func(c asset.SchemaColumn) bool { return alike(c) == 3 })
			slices.SortStableFunc(tried, func(a, b asset.SchemaColumn) int {
				return cmp.Or(cmp.Compare(alike(a), alike(b)), cmp.Compare(len(a.Name), len(b.Name)))
			})
			for _, c := range tried[:min(len(tried), maxColumnsTried)] {
				try(id, byColumn, c.Name, c.Name+" "+strings.ReplaceAll(spelled(c.Name), "_", " "), q)
				if c.Comment != "" {
					try(id, byColumnComment, c.Name, c.Comment, q)
				}
			}
		}
	}
	rows, err := r.db.Query(ctx, `
		SELECT DISTINCT ON (id, matched = 0) id, matched = 0, shown
		FROM unnest($1::text[], $2::int[], $3::text[], $4::text[], $5::text[]) AS c(id, matched, shown, words, query)
		WHERE to_tsvector('english', words) @@ to_tsquery('english', query)
		ORDER BY id, matched = 0, matched, length(shown), shown`, of, by, shown, texts, asked)
	if err != nil {
		return nil, nil, fmt.Errorf("matching columns: %w", err)
	}
	defer rows.Close()
	columns, comments = map[string]string{}, map[string]string{}
	for rows.Next() {
		var id, show string
		var comment bool
		if err := rows.Scan(&id, &comment, &show); err != nil {
			return nil, nil, fmt.Errorf("scanning matched columns: %w", err)
		}
		if comment {
			comments[id] = show
		} else {
			columns[id] = show
		}
	}
	return columns, comments, rows.Err()
}

// described reads the schemas of assets and what their sources say of each as a whole.
func (r *PostgresRepository) described(ctx context.Context, ids []string) (map[string]map[string]string, map[string]string, error) {
	rows, err := r.db.Query(ctx, `SELECT id, schema, left(asset_comment(metadata), 1000) FROM assets WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("reading schemas: %w", err)
	}
	defer rows.Close()
	schemas, comments := map[string]map[string]string{}, map[string]string{}
	for rows.Next() {
		var id, comment string
		var raw map[string]any
		if err := rows.Scan(&id, &raw, &comment); err != nil {
			return nil, nil, fmt.Errorf("scanning a schema: %w", err)
		}
		comments[id] = comment
		schemas[id] = make(map[string]string, len(raw))
		for k, v := range raw {
			text, ok := v.(string)
			if !ok {
				doc, _ := json.Marshal(v)
				text = string(doc)
			}
			schemas[id][k] = text
		}
	}
	return schemas, comments, rows.Err()
}
