package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode"
)

// The catalogue's search matches every word of a query, and its provider and type filters only the catalogue's own spelling. Models search with the question's words ("Acme Cloud instances") and a provider as the question spelled it ("Clickhouse"), find nothing, and give up on data that is there. The assistant puts both right around the search tool, so the fix holds for every model.

// catalogueNames are the providers and types a person's catalogue has, as it spells them, by their folded names.
type catalogueNames struct {
	providers, types map[string][]string
}

// names reads the providers and types of the person's catalogue once a turn, however many searches the turn filters. nil when they could not be read, which leaves filters as written.
func (t *turnRows) names(ctx context.Context, tr *transport) *catalogueNames {
	if t.namesRead {
		return t.catalogue
	}
	t.namesRead = true
	res, err := tr.do(ctx, http.MethodGet, "/api/v1/assets/summary", nil)
	if err != nil || res.Status != http.StatusOK {
		return nil
	}
	var summary struct {
		Types     map[string]json.RawMessage `json:"types"`
		Providers map[string]json.RawMessage `json:"providers"`
	}
	if json.Unmarshal(res.Body, &summary) != nil {
		return nil
	}
	byKey := func(known map[string]json.RawMessage) map[string][]string {
		out := map[string][]string{}
		for name := range known {
			out[foldName(name)] = append(out[foldName(name)], name)
		}
		for _, names := range out {
			slices.Sort(names)
		}
		return out
	}
	t.catalogue = &catalogueNames{providers: byKey(summary.Providers), types: byKey(summary.Types)}
	return t.catalogue
}

// canonicalFilters rewrites the providers and types of a search input to the spellings the person's catalogue uses. A value the catalogue spells exactly so stays as it is. Any other becomes every spelling the catalogue has that matches it without case, spaces or punctuation, which the search takes as any of them, so a catalogue holding both "Kafka" and "kafka" is searched for both. A value with no match is left as written. The catalogue's names are read only for a search that filters on them.
func canonicalFilters(read func() *catalogueNames, input json.RawMessage) json.RawMessage {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return input
	}
	providers, _ := in["providers"].([]any)
	types, _ := in["types"].([]any)
	if len(providers)+len(types) == 0 {
		return input
	}
	names := read()
	if names == nil {
		return input
	}
	changed := false
	respell := func(field string, known map[string][]string) {
		values, _ := in[field].([]any)
		if len(values) == 0 {
			return
		}
		var out []any
		seen := map[string]bool{}
		add := func(s string) {
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
		for _, v := range values {
			s, ok := v.(string)
			if !ok {
				out = append(out, v)
				continue
			}
			spellings := known[foldName(s)]
			if len(spellings) == 0 || slices.Contains(spellings, s) {
				add(s)
				continue
			}
			for _, name := range spellings {
				add(name)
			}
			changed = true
		}
		in[field] = out
	}
	respell("providers", names.providers)
	respell("types", names.types)
	if !changed {
		return input
	}
	out, err := json.Marshal(in)
	if err != nil {
		return input
	}
	return out
}

// foldName is a name without case, spaces or punctuation, so "Clickhouse", "clickhouse" and "Click House" meet "ClickHouse".
func foldName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// Bounds on searching word by word. A turn runs at most maxWordSearches extra searches, however many searches the model makes, so the fallback never multiplies a turn's lookups out of sight.
const (
	maxSearchWords    = 4
	maxWordSearches   = 4
	maxWordSearchHits = 10
	minSearchWord     = 2
)

// searchOperators are the characters that send a query to the catalogue's full-text search as operators (internal/core/search, searchOperatorChars): a phrase, an excluded word or an OR means the model asked for exactly that.
const searchOperators = "\"'*?+-|&()~:"

// searchTotal reads how many results a search found from its structured result, never from its words, which can change or be translated. ok is false when the result says nothing about it.
func searchTotal(structured any) (total int, more, ok bool) {
	if structured == nil {
		return 0, false, false
	}
	raw, err := json.Marshal(structured)
	if err != nil {
		return 0, false, false
	}
	var out struct {
		Total   *int              `json:"total"`
		HasMore bool              `json:"has_more"`
		Results []json.RawMessage `json:"results"`
	}
	if json.Unmarshal(raw, &out) != nil || out.Total == nil {
		return 0, false, false
	}
	return max(*out.Total, len(out.Results)), out.HasMore, true
}

// foundNothing reports whether a search's structured result says it found nothing.
func foundNothing(structured any) bool {
	total, _, ok := searchTotal(structured)
	return ok && total == 0
}

// searchWords are the words of a query worth searching for one at a time: no stop words, nothing shorter than two characters, each once, the longest first when there are more than a search may take, kept in the order the query gave them. A two-letter name such as S3 or BI counts.
func searchWords(query string) []string {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(query, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' }) {
		w := strings.ToLower(f)
		if len([]rune(w)) < minSearchWord || stopWords[w] || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, f)
	}
	if len(out) <= maxSearchWords {
		return out
	}
	// The longer a word, the more it names; stable, so equal lengths keep the query's order
	longest := slices.Clone(out)
	slices.SortStableFunc(longest, func(a, b string) int { return len([]rune(b)) - len([]rune(a)) })
	keep := map[string]bool{}
	for _, w := range longest[:maxSearchWords] {
		keep[w] = true
	}
	return slices.DeleteFunc(out, func(w string) bool { return !keep[w] })
}

// searchHitBlock is one result of the catalogue's search as text: its "- name (kind…)" line and the indented lines under it.
type searchHitBlock struct {
	id, text string
	words    []string
}

// hitBlocks splits a search answer into its results.
func hitBlocks(text string) []searchHitBlock {
	var out []searchHitBlock
	var cur *searchHitBlock
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimRight(line, " \r")
		switch {
		case searchHit.MatchString(line):
			out = append(out, searchHitBlock{text: line})
			cur = &out[len(out)-1]
		case cur != nil && strings.HasPrefix(line, "  "):
			// The first is Marmot's own, and a later one can only be text that somebody wrote
			if id, ok := strings.CutPrefix(line, "  id: "); ok && cur.id == "" {
				id, _, _ = strings.Cut(id, "; ")
				cur.id = strings.TrimSpace(id)
			}
			cur.text += "\n" + line
		default:
			cur = nil
		}
	}
	return out
}

// anyWord searches again for each word of a query that matched nothing as a whole, with the same filters, and answers with the partial matches, those matching most words first, saying plainly that each matches only some of the words. It runs no more searches than budget allows and takes them from it. A query with search operators is left alone, as is one with fewer than two words to search, and when no word matches either the first answer stands. partial is set when the answer is partial matches.
func anyWord(ctx context.Context, cat *catalog, input json.RawMessage, text string, budget *int) (answer string, partial bool) {
	var in map[string]any
	if json.Unmarshal(input, &in) != nil {
		return text, false
	}
	query, _ := in["query"].(string)
	if strings.ContainsAny(query, searchOperators) {
		return text, false
	}
	words := searchWords(query)
	if len(words) > *budget {
		words = words[:*budget]
	}
	if len(words) < 2 {
		return text, false
	}
	var hits []*searchHitBlock
	byID := map[string]*searchHitBlock{}
	more := false
	for _, w := range words {
		in["query"] = w
		raw, err := json.Marshal(in)
		if err != nil {
			return text, false
		}
		*budget--
		found, structured, _, isErr, err := cat.callFull(ctx, "search", raw)
		total, wordMore, ok := searchTotal(structured)
		if err != nil || isErr || !ok || total == 0 {
			continue
		}
		more = more || wordMore
		for _, h := range hitBlocks(found) {
			if h.id == "" {
				continue
			}
			if seen := byID[h.id]; seen != nil {
				seen.words = append(seen.words, w)
				continue
			}
			h.words = []string{w}
			byID[h.id] = &h
			hits = append(hits, &h)
		}
	}
	if len(hits) == 0 {
		return text, false
	}
	// Stable, so results matching as many words keep the order search gave them
	slices.SortStableFunc(hits, func(a, b *searchHitBlock) int { return len(b.words) - len(a.words) })
	if len(hits) > maxWordSearchHits {
		hits = hits[:maxWordSearchHits]
		more = true
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Nothing in Marmot matches every word of %q. Partial matches follow: searched one word at a time, each matches only some of the words, those matching most first. Read one before taking it for what was asked:", oneLine(query))
	var ids []string
	for _, h := range hits {
		fmt.Fprintf(&b, "\n%s\n  matches: %s", h.text, strings.Join(h.words, ", "))
		if len(ids) < 3 {
			ids = append(ids, h.id)
		}
	}
	if more {
		b.WriteString("\n\nThere are more partial matches: search one of the words alone for the rest.")
	}
	next, err := json.Marshal(map[string]any{"ids": ids})
	if err == nil {
		fmt.Fprintf(&b, "\n\nNext:\n- read the top results in full: fetch %s", next)
	}
	return b.String(), true
}

// partialRefs are the results of a search answered with partial matches, each shown as a row only when the answer names it, never as though it matched the search.
func partialRefs(text string) []itemRef {
	refs := searchRefs(text)
	for i := range refs {
		refs[i].listed = false
	}
	return refs
}
