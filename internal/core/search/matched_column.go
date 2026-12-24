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

// NameMatchedColumns sets the column that an asset was found by, when a word searched for is not in what a result shows of it. It is best effort: a failure is logged and leaves it out.
func (r *PostgresRepository) NameMatchedColumns(ctx context.Context, searchQuery string, results []*Result) {
	words := strings.Fields(searchQuery)
	typing := !strings.ContainsAny(searchQuery, searchOperatorChars)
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
			// Only the last word may be the start of one, and a word after a minus is one to leave out
			if spelled(w) == "__" || w[0] == '-' || has(text, spelled(w)) {
				continue
			}
			w = notWord.ReplaceAllString(w, "_")
			query := "'" + w + "'"
			if typing && i == len(words)-1 && len(searchQuery) > 2 {
				query += ":*"
			}
			unseen[res.ID] = append(unseen[res.ID], query)
		}
		if len(unseen[res.ID]) > 0 {
			ids = append(ids, res.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	found, err := r.columnsWith(ctx, ids, unseen)
	if err != nil {
		log.Warn().Err(err).Msg("Failed to name the columns that search results matched by")
		return
	}
	for _, res := range results {
		if res.Type == ResultTypeAsset {
			res.MatchedColumn = found[res.ID]
		}
	}
}

// columnsWith returns for each asset the shortest name of a column that one of its queries matches. Postgres decides, as it did for the search, on the columns that look most like it.
func (r *PostgresRepository) columnsWith(ctx context.Context, ids []string, queries map[string][]string) (map[string]string, error) {
	schemas, err := r.schemas(ctx, ids)
	if err != nil {
		return nil, err
	}
	var of, columns, texts, asked []string
	for id, schema := range schemas {
		all := asset.Columns(schema)
		for _, q := range queries[id] {
			word := strings.Trim(q, "':*")
			alike := func(c asset.SchemaColumn) int {
				name := spelled(c.Name)
				switch {
				case has(name, spelled(word)), strings.HasPrefix(strings.ToLower(c.Name), strings.ToLower(word)):
					return 0
				case strings.Contains(name, "_"+string([]rune(strings.ToLower(word))[:1])):
					return 1
				}
				return 2
			}
			tried := slices.DeleteFunc(slices.Clone(all), func(c asset.SchemaColumn) bool { return alike(c) == 2 })
			slices.SortStableFunc(tried, func(a, b asset.SchemaColumn) int {
				return cmp.Or(cmp.Compare(alike(a), alike(b)), cmp.Compare(len(a.Name), len(b.Name)))
			})
			for _, c := range tried[:min(len(tried), maxColumnsTried)] {
				of, columns, asked = append(of, id), append(columns, c.Name), append(asked, q)
				texts = append(texts, c.Name+" "+strings.ReplaceAll(spelled(c.Name), "_", " "))
			}
		}
	}
	rows, err := r.db.Query(ctx, `
		SELECT DISTINCT ON (id) id, name
		FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]) AS c(id, name, words, query)
		WHERE to_tsvector('english', words) @@ to_tsquery('english', query)
		ORDER BY id, length(name), name`, of, columns, texts, asked)
	if err != nil {
		return nil, fmt.Errorf("matching columns: %w", err)
	}
	defer rows.Close()
	found := map[string]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, fmt.Errorf("scanning matched columns: %w", err)
		}
		found[id] = name
	}
	return found, rows.Err()
}

func (r *PostgresRepository) schemas(ctx context.Context, ids []string) (map[string]map[string]string, error) {
	rows, err := r.db.Query(ctx, `SELECT id, schema FROM assets WHERE id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading schemas: %w", err)
	}
	defer rows.Close()
	schemas := map[string]map[string]string{}
	for rows.Next() {
		var id string
		var raw map[string]any
		if err := rows.Scan(&id, &raw); err != nil {
			return nil, fmt.Errorf("scanning a schema: %w", err)
		}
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
	return schemas, rows.Err()
}
