// Package firstquestions makes the first questions a person can ask of their own tables, from what the catalog says of them and without a model or a query. A question is offered only when its words read well and what it would return is certain not to be sensitive.
package firstquestions

import (
	"cmp"
	"math"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// Question is one a person can ask.
type Question struct {
	Ask string `json:"ask"`
	// Source is the queryable source that has the answer, and Tables are the MRNs of what to count and what it is counted by.
	Source   string   `json:"source"`
	PluginID string   `json:"plugin_id"`
	Tables   []string `json:"tables"`
	// statement would answer it, and columns are the names of what it returns, for the check that nothing sensitive would come back.
	statement string
	columns   []string
} // @name FirstQuestion

type table struct {
	mrn, schema, name string
	// from is how a statement names the table in its source's SQL.
	from string
	// rows is nil when the catalog does not know it.
	rows    *int64
	queries int64
	columns []column
	keys    []asset.ForeignKey

	// words are what the table holds as people say it, for one of them, or none when its name does not read as anything.
	words []string
	// weight says how much of the data hangs on this table: how many others point to it above all.
	weight float64
}

type column struct{ name, kind string }

const (
	// fewRows is the smallest table a chart says something about.
	fewRows = 10
	// manyRows is the largest whose rows a source that reads whole rows counts in about three seconds: PostgreSQL took up to 5.6 seconds for 10 million.
	manyRows = 5_000_000
)

// maxQuestions is how many are offered.
const maxQuestions = 3

type candidate struct {
	Question
	weight float64
	// about is the table counted, and by what the rows are counted by.
	about, by string
}

// candidates are all the questions that read well, by template: by a category and by month. The best comes first in each. fast is whether the source counts any number of rows quickly.
func candidates(tables []*table, fast bool) (byCategory, byMonth []candidate) {
	understand(tables)
	for _, t := range tables {
		if len(t.words) == 0 || !t.isCounted() || t.pointsAstray() || t.isAboutAnother(tables) || t.standsForOthers() || t.rows != nil && (*t.rows < fewRows || !fast && *t.rows > manyRows) {
			continue
		}
		things := many(t.words)
		add := func(list *[]candidate, by string, weight float64, q Question) {
			*list = append(*list, candidate{Question: q, weight: weight, about: t.mrn, by: by})
		}
		if c, words, rank := t.category(); c != nil {
			by, count := strings.Join(words, "_"), strings.ReplaceAll(things, " ", "_")
			col := quote(t.from, c.name)
			add(&byCategory, by, t.weight-float64(rank)/100, Question{
				Ask:       "How many " + things + " for each " + strings.Join(words, " ") + "?",
				statement: statement(col, by, count, t.from, col),
				Tables:    []string{t.mrn}, columns: []string{by, count},
			})
		}
		if c, happened := t.happened(); c != nil {
			ask := "How many " + things + " each month?"
			if happened != "" {
				ask = "How many " + things + " were " + happened + " each month?"
			}
			month, count := "TO_CHAR("+quote(t.from, c.name)+", 'YYYY-MM')", strings.ReplaceAll(things, " ", "_")
			add(&byMonth, "month", t.weight, Question{
				Ask:       ask,
				statement: statement(month, "month", count, t.from, month),
				Tables:    []string{t.mrn}, columns: []string{"month", count},
			})
		}
		for _, k := range t.keys {
			to := pointedTo(tables, t, k)
			// Of two keys to one table, such as where a shipment leaves from and goes to, the question would not say which
			if to == nil || len(to.words) != 1 || to.words[0] != "country" || t.pointsTwice(k) {
				continue
			}
			label := to.label()
			if label == nil {
				continue
			}
			one, count := to.words[0], strings.ReplaceAll(things, " ", "_")
			name, id := "p."+quote(to.from, label.name), "p."+quote(to.from, k.ReferencedColumns[0])
			add(&byCategory, one, t.weight+to.weight/2, Question{
				Ask: "How many " + things + " for each " + one + "?",
				statement: statement(name, one, count, t.from+" c\nLEFT JOIN "+to.from+" p ON c."+quote(t.from, k.Columns[0])+" = "+id,
					id+", "+name),
				Tables: []string{t.mrn, to.mrn}, columns: []string{one, count},
			})
		}
	}
	for _, list := range [][]candidate{byCategory, byMonth} {
		slices.SortStableFunc(list, func(a, b candidate) int { return cmp.Compare(b.weight, a.weight) })
	}
	return byCategory, byMonth
}

// choose takes the best question of each template that passes, then others about tables not asked about yet.
func choose(byCategory, byMonth []candidate, passes func(Question) bool) []Question {
	var out []Question
	var asked []candidate
	take := func(list []candidate, fresh bool) {
		for _, c := range list {
			repeats := slices.ContainsFunc(asked, func(a candidate) bool {
				return a.about == c.about && (fresh || a.by == c.by)
			})
			if !repeats && passes(c.Question) {
				out, asked = append(out, c.Question), append(asked, c)
				return
			}
		}
	}
	take(byCategory, false)
	take(byMonth, false)
	if len(out) < maxQuestions {
		take(byCategory, true)
	}
	if len(out) < 2 {
		take(byMonth, true)
	}
	return out
}

// understand works out each table's words and weight, which need all of the tables.
func understand(tables []*table) {
	for _, t := range tables {
		t.words = subject(t.name)
	}
	// Two schemas with the same table are most often one for each customer, and to say which would be to name them
	alike := map[string]int{}
	for _, t := range tables {
		if t.schema != "" && slices.ContainsFunc(split(t.schema), func(w string) bool { return slices.Contains(apart, w) }) {
			t.words = nil
		}
		alike[strings.Join(t.words, " ")]++
	}
	for _, t := range tables {
		if alike[strings.Join(t.words, " ")] > 1 {
			t.words = nil
		}
	}
	pointing := map[*table]int{}
	for _, t := range tables {
		seen := map[*table]bool{}
		for _, k := range t.keys {
			if to := pointedTo(tables, t, k); to != nil && !seen[to] {
				seen[to] = true
				pointing[to]++
			}
		}
	}
	for _, t := range tables {
		// What points elsewhere is something that happened, such as an order, and more worth counting than what is only pointed to
		t.weight = 1.5*math.Min(float64(pointing[t]), 4) + math.Min(float64(len(t.keys)), 3)
		if t.rows != nil {
			t.weight += math.Log10(float64(max(*t.rows, 1)))
		}
		t.weight += math.Log10(float64(1 + t.queries))
	}
}

// subject is what a table holds, for one of them, or nothing when any of its words is not known to be harmless.
func subject(name string) []string {
	ws := once(said(slices.DeleteFunc(split(name), func(w string) bool { return slices.Contains(wrapping, w) })))
	if len(ws) == 0 || len(ws) > 3 {
		return nil
	}
	for i, w := range ws {
		last, one := i == len(ws)-1, singular(w)
		if last && !slices.Contains(business, one) && one != "country" || !last && !slices.Contains(before, w) {
			return nil
		}
	}
	ws[len(ws)-1] = singular(ws[len(ws)-1])
	return ws
}

func many(words []string) string {
	out := slices.Clone(words)
	out[len(out)-1] = plural(out[len(out)-1])
	return strings.Join(out, " ")
}

// pointedTo is the table a key of one column names, or nil. Keys name it with or without its schema, and without one it is most likely the table's own.
func pointedTo(tables []*table, from *table, k asset.ForeignKey) *table {
	if len(k.Columns) != 1 || len(k.ReferencedColumns) != 1 {
		return nil
	}
	var found *table
	for _, t := range tables {
		bare := strings.EqualFold(t.name, k.ReferencedTable)
		if !bare && !strings.HasSuffix(strings.ToLower(k.ReferencedTable), "."+strings.ToLower(t.name)) {
			continue
		}
		if bare && t.schema == from.schema || !bare && strings.HasSuffix(strings.ToLower("."+k.ReferencedTable), strings.ToLower("."+t.schema+"."+t.name)) {
			found = t
			break
		}
		if found != nil {
			// Two schemas have one of that name, and to guess would be to join the wrong one
			return nil
		}
		found = t
	}
	if found == from {
		return nil
	}
	return found
}

// category is the column that best sorts the table's rows into a few groups, what people call it and its place in the list of categories.
func (t *table) category() (*column, []string, int) {
	var best *column
	var words []string
	// The table's own status comes before that of something in it, such as a post's before its comments'
	rank := 2 * len(categories)
	for i, c := range t.columns {
		if !c.isWords() {
			continue
		}
		ws := said(split(c.name))
		if len(ws) > 1 && ws[len(ws)-1] == "name" {
			ws = ws[:len(ws)-1]
		}
		if len(ws) == 0 || len(ws) > 2 {
			continue
		}
		at := slices.Index(categories, ws[len(ws)-1])
		if at < 0 {
			continue
		}
		if ws = withoutThing(ws, t.words); len(ws) > 1 {
			if !slices.Contains(qualifiers, ws[0]) {
				continue
			}
			at += len(categories)
		}
		if at < rank {
			best, words, rank = &t.columns[i], ws, at
		}
	}
	return best, words, rank
}

// withoutThing leaves the table's own name out of a column's, as in order_status of orders.
func withoutThing(ws, thing []string) []string {
	if len(ws) > 1 && singular(ws[0]) == thing[len(thing)-1] {
		return ws[1:]
	}
	return ws
}

// happened is the column that says when a row came to be, and the word for what happened when the question needs one.
func (t *table) happened() (*column, string) {
	var best *column
	word, rank := "", len(neutral)+len(others)
	for i, c := range t.columns {
		if !c.isDate() {
			continue
		}
		ws := withoutThing(said(split(c.name)), t.words)
		if len(ws) == 2 && slices.Contains([]string{"at", "on", "date", "time", "dt", "ts"}, ws[1]) {
			ws = ws[:1]
		}
		if len(ws) == 1 && ws[0] == "dt" {
			ws[0] = "date"
		}
		if len(ws) != 1 {
			continue
		}
		if at := slices.Index(append(slices.Clone(neutral), others...), ws[0]); at >= 0 && at < rank {
			best, rank, word = &t.columns[i], at, ""
			if at >= len(neutral) && !sayTheSame(ws[0], t.words[len(t.words)-1]) {
				word = ws[0]
			}
		}
	}
	return best, word
}

// isCounted reports whether the table's rows are something to ask the number of.
func (t *table) isCounted() bool {
	return slices.Contains(business, t.words[len(t.words)-1])
}

// pointsAstray reports whether a row points to something not known to be harmless, by a key or by a column such as patient_id.
func (t *table) pointsAstray() bool {
	astray := func(name string) bool {
		return slices.ContainsFunc(said(split(name)), func(w string) bool {
			return !slices.ContainsFunc([][]string{business, linked, qualifiers, wrapping}, func(known []string) bool { return slices.Contains(known, singular(w)) || slices.Contains(known, w) })
		})
	}
	return slices.ContainsFunc(t.keys, func(k asset.ForeignKey) bool {
		at := strings.Split(k.ReferencedTable, ".")
		return astray(at[len(at)-1])
	}) || slices.ContainsFunc(t.columns, func(c column) bool {
		ws := split(c.name)
		if len(ws) == 0 {
			return false
		}
		// patientid, where nothing says that it is two words. A shorter one is a word such as paid
		if stem, ok := strings.CutSuffix(ws[len(ws)-1], "id"); ok && len(stem) > 3 {
			return astray(stem)
		}
		return len(ws) > 1 && slices.Contains([]string{"id", "key", "fk", "uuid", "ref", "number", "no"}, ws[len(ws)-1]) && astray(strings.Join(ws[:len(ws)-1], "_"))
	})
}

// isAboutAnother reports whether what the rows belong to, such as the invoices that payments are for, points to something not known to be harmless.
func (t *table) isAboutAnother(tables []*table) bool {
	return slices.ContainsFunc(t.keys, func(k asset.ForeignKey) bool {
		to := pointedTo(tables, t, k)
		return to != nil && len(to.words) > 0 && to.isCounted() && to.pointsAstray()
	})
}

func (t *table) pointsTwice(key asset.ForeignKey) bool {
	n := 0
	for _, k := range t.keys {
		if strings.EqualFold(k.ReferencedTable, key.ReferencedTable) {
			n++
		}
	}
	return n > 1
}

// standsForOthers reports whether a row can stand for several, as one with a quantity or a day's totals does, or several rows for one, as the versions of an order do, so that the number of rows is not the number of things.
func (t *table) standsForOthers() bool {
	// An order that has a product can be one line of an order
	lines := slices.Contains([]string{"order", "purchase", "invoice"}, t.words[len(t.words)-1])
	return slices.ContainsFunc(t.columns, func(c column) bool {
		ws := split(c.name)
		return lines && slices.ContainsFunc(ws, func(w string) bool { return slices.Contains([]string{"line", "item", "product", "sku"}, w) }) ||
			len(ws) > 0 && ws[len(ws)-1] == plural(t.words[len(t.words)-1]) ||
			slices.Contains([]string{"valid from", "effective from", "is current"}, strings.Join(ws, " ")) ||
			slices.ContainsFunc(ws, func(w string) bool {
				return slices.Contains([]string{"quantity", "qty", "units", "count", "version", "revision", "snapshot"}, w)
			})
	})
}

// sayTheSame reports whether what happened is in the thing's own name, as a payment was paid.
func sayTheSame(happened, thing string) bool {
	return len(thing) > 2 && strings.HasPrefix(happened, thing[:3]) || happened == "paid" && thing == "payment"
}

// label is the column that holds the name of a country.
func (t *table) label() *column {
	for i, c := range t.columns {
		if ws := split(c.name); c.isWords() && (slices.Equal(ws, []string{"name"}) || slices.Equal(ws, []string{t.words[0], "name"})) {
			return &t.columns[i]
		}
	}
	return nil
}

// isWords reports whether the column holds words. One or two letters are codes, and a number that stands for a status tells a reader nothing.
func (c column) isWords() bool {
	kind := strings.ToLower(c.kind)
	if strings.HasSuffix(kind, "(1)") || strings.HasSuffix(kind, "(2)") || strings.HasSuffix(kind, "(3)") {
		return false
	}
	for _, not := range []string{"int", "num", "dec", "float", "double", "real", "bool", "bit", "date", "time", "json", "byte", "blob", "binary", "uuid", "array", "[]", "serial"} {
		if strings.Contains(kind, not) && !strings.HasPrefix(kind, "enum") {
			return false
		}
	}
	return kind != ""
}

func (c column) isDate() bool {
	kind := strings.ToLower(c.kind)
	return strings.HasPrefix(kind, "date") || strings.HasPrefix(kind, "timestamp") || strings.HasPrefix(kind, "nullable(date") || strings.Contains(kind, "date-time")
}
