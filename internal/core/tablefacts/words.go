package tablefacts

import (
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

const (
	// maxSaid is the characters of a person's description beside a query's result, as many as a source's comment has there.
	maxSaid = 160
	// maxTerms is how many glossary terms of one column are named.
	maxTerms = 3
)

// Word is what people wrote of one column: a description, glossary terms or both.
type Word struct {
	// Path is the column's name, a nested field's with the names above it.
	Path        string
	Description string
	Terms       []string
}

// With is the table with what people wrote of the columns it has. A mark on one that is gone or was renamed is left out.
func (t Table) With(schema map[string]string, marks []assetdetail.FieldAnnotation) Table {
	columns := asset.Columns(schema)
	for _, m := range marks {
		w := Word{Path: m.Path}
		if m.Description != nil {
			w.Description = line(*m.Description)
		}
		for _, term := range m.Terms {
			if name := line(term.Name); name != "" && len(w.Terms) < maxTerms {
				w.Terms = append(w.Terms, name)
			}
		}
		if (w.Description != "" || len(w.Terms) > 0) && slices.ContainsFunc(columns, func(c asset.SchemaColumn) bool { return c.Name == m.Path }) {
			t.Words = append(t.Words, w)
		}
	}
	return t
}

// On gives the words on a column, or false when nobody wrote any.
func (t Table) On(column string) (Word, bool) {
	i := slices.IndexFunc(t.Words, func(w Word) bool { return w.Path == column })
	if i < 0 {
		return Word{}, false
	}
	return t.Words[i], true
}

// Column is the column's name as a line has it.
func (w Word) Column() string { return line(w.Path) }

// Said is the words, the description cut to most characters. They stand in quotes, so that they read as somebody's and not as what Marmot says of the table.
func (w Word) Said(most int) string {
	var parts []string
	if w.Description != "" {
		parts = append(parts, "described as "+quote(w.Description, most))
	}
	if len(w.Terms) > 0 {
		terms := make([]string, len(w.Terms))
		for i, term := range w.Terms {
			terms[i] = quote(term, 80)
		}
		parts = append(parts, "linked to the glossary term "+strings.Join(terms, " and "))
	}
	return strings.Join(parts, " and ")
}

func quote(s string, most int) string {
	if r := []rune(s); len(r) > most {
		s = strings.TrimRight(string(r[:most-1]), " ") + "…"
	}
	return `"` + strings.ReplaceAll(s, `"`, "'") + `"`
}

// named is the words on columns the statement names.
func (t Table) named(statement string) []Word {
	statement = strings.ToLower(statement)
	var out []Word
	for _, w := range t.Words {
		if Names(statement, strings.ToLower(strings.ReplaceAll(w.Path, "[]", ""))) {
			out = append(out, w)
		}
	}
	return out
}

// Without is the table without the words on columns that held names, which a card for a model of Marmot's leaves out: a card is catalogue text as a whole, and what is written of a marked column may quote what it holds.
func (t Table) Without(held func(column string) bool) Table {
	t.Words = slices.DeleteFunc(slices.Clone(t.Words), func(w Word) bool { return held(w.Path) })
	return t
}

// Told is the table with the words that may stand beside the result of a query of it, and the origin of the two together. from is the result's and mrn the table's in it. Words on a column count as a read of it, so that they are judged again with the result whenever it is; those that would make the whole more sensitive than the result alone are left out.
func (t Table) Told(statement, mrn string, from sensitivity.Origin, judge func(sensitivity.Origin) sensitivity.Held) (Table, sensitivity.Origin) {
	words := t.named(statement)
	t.Words = nil
	if len(words) == 0 || from.Kind != sensitivity.Rows || !slices.Contains(from.MRNs, mrn) {
		return t, from
	}
	alone := judge(from)
	for _, w := range words {
		with := from
		with.Columns = append(slices.Clone(from.Columns), w.Path)
		if alone.With(judge(with)).Class == alone.Class.Known() {
			t.Words, from = append(t.Words, w), with
		}
	}
	return t, from
}
