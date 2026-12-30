package tablefacts

import (
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

const (
	// maxSaid is the characters of a person's description beside a query's result, as many as a source's comment has there.
	maxSaid = 160
	// maxTerms is how many glossary terms of one column are named.
	maxTerms = 3
	// maxJudged is how many columns' words are put to the gate for one table, which reads the catalogue anew each time. Two or three find room.
	maxJudged = 5
)

// Word is what people wrote of one column: a description, glossary terms or both.
type Word struct {
	// Path is the column's name, a nested field's with the names above it.
	Path        string
	Description string
	Terms       []string
}

// With is the table with what people wrote of the columns it has. Those on one that is gone or was renamed are left out, and those on a name that the key and the value of a message both have, since a line could not say which is meant.
func (t Table) With(schema map[string]string, marks []assetdetail.FieldAnnotation) Table {
	// A mark has a column's name without the sign of a list
	columns := map[string]string{}
	for _, c := range asset.Columns(schema) {
		columns[asset.FieldPath(c.Name)] = c.Name
	}
	documents := map[string]int{}
	for key, raw := range schema {
		if strings.HasPrefix(strings.TrimSpace(raw), "[") {
			continue
		}
		seen := map[string]bool{}
		for _, c := range asset.Columns(map[string]string{key: raw}) {
			if !seen[c.Name] {
				seen[c.Name] = true
				documents[c.Name]++
			}
		}
	}
	for _, m := range marks {
		w := Word{Path: columns[asset.FieldPath(m.Path)]}
		if m.Description != nil {
			w.Description = line(*m.Description)
		}
		for _, term := range m.Terms {
			if name := line(term.Name); name != "" && len(w.Terms) < maxTerms {
				w.Terms = append(w.Terms, name)
			}
		}
		if (w.Description != "" || len(w.Terms) > 0) && w.Path != "" && documents[w.Path] < 2 {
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

func (w Word) line() string { return name(w.Path) + " is " + w.Said(maxSaid) + "." }

// WithoutAddresses is the table without a declaration that holds an email address and with the words cut of them, before a cut to length could leave half of one that nothing knows for an address.
func (t Table) WithoutAddresses() Table {
	t.Words = slices.Clone(t.Words)
	for i, w := range t.Words {
		w.Description, w.Terms = sensitivity.NoAddress(w.Description), slices.Clone(w.Terms)
		for j := range w.Terms {
			w.Terms[j] = sensitivity.NoAddress(w.Terms[j])
		}
		t.Words[i] = w
	}
	t.Declared = slices.DeleteFunc(slices.Clone(t.Declared), func(d Declared) bool {
		return slices.ContainsFunc(d.Values, func(v string) bool { return sensitivity.NoAddress(v) != v })
	})
	return t
}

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

// Without is the table without the words on columns that held names and what is declared of them, and tells their types without the values listed in them, for a card for a model of Marmot's: a card is catalogue text as a whole, and what is written of a marked column may quote what it holds.
func (t Table) Without(held func(column string) bool) Table {
	t.Words = slices.DeleteFunc(slices.Clone(t.Words), func(w Word) bool { return held(w.Path) })
	t.Declared = slices.DeleteFunc(slices.Clone(t.Declared), func(d Declared) bool { return held(d.Column) })
	if before := t.held; before != nil {
		t.held = func(column string) bool { return before(column) || held(column) }
	} else {
		t.held = held
	}
	return t
}

// WithoutAny is Without for a table nobody can tell the held columns of, so every one counts as held.
func (t Table) WithoutAny() Table {
	t = t.Without(func(string) bool { return true })
	t.unread = true
	return t
}

// HidesLists reports whether a text of the table's, such as its DDL, may list the values of a held column. The SQL may give a column a type that its schema has not, so any held column counts.
func (t Table) HidesLists(schema map[string]string) bool {
	if t.held == nil {
		return false
	}
	columns := asset.Columns(schema)
	return t.unread || len(columns) == 0 || slices.ContainsFunc(columns, func(c asset.SchemaColumn) bool { return t.held(c.Name) })
}

// TypeOf is a column's type, without the values it lists when the column is held. To a reader who may not have what is held, a schema that cannot be read has none.
func (t Table) TypeOf(c asset.SchemaColumn) string {
	switch {
	case t.held == nil:
		return c.Type
	case slices.Contains(t.notRead, c.Name):
		return asset.NotRead
	case t.held(c.Name):
		return asset.TypeAlone(c.Type)
	}
	return c.Type
}

// Told is the table with the words and measurements that may stand beside the result of a query of it, and the origin of the two together. from is the result's and mrn the table's in it. Words on a column count as a read of it, so that they are judged again with the result whenever it is; those that would change how sensitive it is are left out, and so are those Lines would have no Room for.
func (t Table) Told(statement, mrn string, from sensitivity.Origin, judge func(sensitivity.Origin) sensitivity.Held) (Table, sensitivity.Origin) {
	t = t.MeasuredIn(from.Source)
	if t.MRN == "" {
		t.MRN = mrn
	}
	t, from = t.toldOutside(statement, mrn, from, judge)
	t, from = t.toldTwice(statement, mrn, from, judge)
	// Words come first and found joins last, so each is chosen as if nothing after it were known
	declared, measured, joins := t.Declared, t.Measured, t.Joins
	t.Declared, t.Measured, t.Joins = nil, nil, nil
	t, from = t.toldWords(statement, mrn, from, judge)
	t.Declared = declared
	t = t.toldDeclared(statement, mrn, from, judge)
	t.Measured = measured
	t, from = t.toldMeasured(statement, mrn, from, judge)
	t.Joins = joins
	return t, from
}

func (t Table) toldWords(statement, mrn string, from sensitivity.Origin, judge func(sensitivity.Origin) sensitivity.Held) (Table, sensitivity.Origin) {
	words := t.named(statement)
	t.Words = nil
	if len(words) == 0 || from.Kind != sensitivity.Rows || !slices.Contains(from.MRNs, mrn) {
		return t, from
	}
	room := Room
	for _, l := range t.rest(statement, Room) {
		room -= utf8.RuneCountInString(l)
	}
	words = slices.DeleteFunc(words, func(w Word) bool { return utf8.RuneCountInString(w.line()) > room })
	if len(words) == 0 {
		return t, from
	}
	alone := judge(from).Class.Known()
	for _, w := range words[:min(len(words), maxJudged)] {
		n := utf8.RuneCountInString(w.line())
		with := from
		with.Columns = append(slices.Clone(from.Columns), w.Path)
		if n <= room && judge(with).Class.Known() == alone {
			t.Words, from = append(t.Words, w), with
			room -= n
		}
	}
	return t, from
}
