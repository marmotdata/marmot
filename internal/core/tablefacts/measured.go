package tablefacts

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// maxMeasured is the most characters of what was measured of one column, a little over half of Room.
const maxMeasured = 170

// Value is one value of a column and how many rows have it.
type Value struct {
	Value string `json:"value"`
	// Number is set when a statement writes the value without quotes.
	Number bool  `json:"number,omitempty"`
	Rows   int64 `json:"rows"`
} // @name MeasuredValue

// Measured is what Marmot counted in one column of a table, by statements it wrote itself.
type Measured struct {
	// ID names the line for turning it off.
	ID     string `json:"id"`
	Column string `json:"column"`
	// Rows is how many the table had, and Empty how many of them had no value.
	Rows  int64 `json:"rows"`
	Empty int64 `json:"empty"`
	// Values are those of a column that holds a few that many rows share, the most frequent first, and OtherValues how many more it had, which are not told since few rows have them or they read like text.
	Values      []Value `json:"values,omitempty"`
	OtherValues int     `json:"other_values,omitempty"`
	// First and Last are the lowest and the highest value of a column that names a period or a day, as a statement writes them, a moment as its day in UTC.
	First string `json:"first,omitempty"`
	Last  string `json:"last,omitempty"`
	// Repeats are values of the column whose rows add up to the same as other rows do.
	Repeats   []Repeat  `json:"repeats,omitempty"`
	CheckedAt time.Time `json:"checked_at"`
	// Source and Statement say what was run where.
	Source    string `json:"source"`
	Statement string `json:"statement"`
	// columnType is what the column was when it was counted.
	columnType string
} // @name ColumnFact

// share is a part of a whole in words that never round a few to none or most to all.
func share(part, whole int64) string {
	switch p := 100 * float64(part) / float64(whole); {
	case p < 1:
		return "under 1%"
	case p > 99 && part < whole:
		return "over 99%"
	default:
		return strconv.FormatFloat(p, 'f', 0, 64) + "%"
	}
}

func cut(s string, most int) string {
	if r := []rune(s); len(r) > most {
		return strings.TrimRight(string(r[:most-1]), " ") + "…"
	}
	return s
}

func (v Value) said() string {
	if v.Number {
		return v.Value
	}
	return `"` + v.Value + `"`
}

// Said is what was counted, in at most most characters, or "" when nothing is worth saying or fits. It says when, since the data may have changed, and how many values are left out, since a value that is not named may be there.
func (m Measured) Said(most int) string {
	did, span := "counted", m.span()
	if m.Rows <= 0 {
		// A large table has only its span read
		if span == "" {
			return ""
		}
		did = "read"
	}
	day := "(" + did + " on " + m.CheckedAt.UTC().Format("2 January 2006") + " in " + cut(line(m.Source), maxSource) + ")"
	fits := func(parts ...string) (string, bool) {
		s := strings.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" }), ", ")
		s += " " + day
		return s, utf8.RuneCountInString(s) <= most
	}
	empty := ""
	if m.Empty > 0 && m.Rows > 0 {
		empty = "no value (NULL) in " + share(m.Empty, m.Rows) + " of rows"
	}
	for n := len(m.Values); n > 0 && m.Rows > 0; n-- {
		parts := make([]string, 0, n+1)
		for _, v := range m.Values[:n] {
			parts = append(parts, v.said()+" ("+share(v.Rows, m.Rows)+")")
		}
		if left := len(m.Values) - n + m.OtherValues; left == 1 {
			parts = append(parts, "1 more value")
		} else if left > 1 {
			parts = append(parts, fmt.Sprintf("%d more values", left))
		}
		if empty != "" {
			parts = append(parts, empty)
		}
		if s, ok := fits(span, "had "+strings.Join(parts, ", ")); ok {
			return s
		}
	}
	if empty != "" {
		empty = "had " + empty
	}
	for _, parts := range [][]string{{span, empty}, {span}, {empty}} {
		if strings.Join(parts, "") == "" {
			continue
		}
		if s, ok := fits(parts...); ok {
			return s
		}
	}
	return ""
}

func (m Measured) line() string {
	if s := m.Said(maxMeasured); s != "" {
		return name(m.Column) + " " + s + "."
	}
	return ""
}

// origin is where the values came from, as if the statement had just been run.
func (m Measured) origin(mrn string) sensitivity.Origin {
	return sensitivity.Origin{Kind: sensitivity.Rows, Source: m.Source, Statement: m.Statement, Columns: []string{m.Column, "count"}, MRNs: []string{mrn}}
}

// WithMeasured is the table with what was measured of its columns, as Reader gives it.
func (t Table) WithMeasured(measured []Measured) Table {
	t.Measured = slices.Clone(measured)
	for i, m := range t.Measured {
		// Models are told what is known of a table by what this gives, and of no guess
		t.Measured[i].Repeats = slices.DeleteFunc(slices.Clone(m.Repeats), func(p Repeat) bool { return p.Guess })
	}
	return t
}

// MeasuredIn is the table with only what was measured and found in one source, which is what a query of that source may be told: another may hold a copy with other values.
func (t Table) MeasuredIn(source string) Table {
	t.Measured = slices.DeleteFunc(slices.Clone(t.Measured), func(m Measured) bool { return m.Source != source })
	t.Joins = slices.DeleteFunc(slices.Clone(t.Joins), func(j KnownJoin) bool { return j.Source != source })
	return t
}

// MeasuredOn is what was measured of a column, or false when nothing was.
func (t Table) MeasuredOn(column string) (Measured, bool) {
	i := slices.IndexFunc(t.Measured, func(m Measured) bool { return m.Column == column })
	if i < 0 {
		return Measured{}, false
	}
	return t.Measured[i], true
}

// columnsOf is what was measured of the columns a statement names, those with values first. A share of empty values is of all rows of the table, so it goes where the statement reads only some: a model took one for a reason to call a right total too low. A span is told by outsideLine alone.
func (t Table) columnsOf(statement string) []Measured {
	words := strings.ToLower(statement)
	sql, read := readStatement(""), false
	var out []Measured
	for _, m := range t.Measured {
		if !Names(words, strings.ToLower(m.Column)) {
			continue
		}
		m.First, m.Last = "", ""
		if m.Empty > 0 {
			if !read {
				sql, read = readStatement(statement), true
			}
			if !sql.readsAll(m.Column) {
				m.Empty = 0
			}
		}
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b Measured) int { return cmp.Compare(min(1, len(b.Values)), min(1, len(a.Values))) })
	return out
}

// toldMeasured is the table with what was measured that may stand beside a result of a query of it and finds room there, and the origin of the two together. Values count as the result of the statement that listed them, so that they are judged with the query's whenever it is. What would change how sensitive the result is stays out.
func (t Table) toldMeasured(statement, mrn string, from sensitivity.Origin, judge func(sensitivity.Origin) sensitivity.Held) (Table, sensitivity.Origin) {
	measured := t.MeasuredIn(from.Source).columnsOf(statement)
	t.Measured = nil
	if len(measured) == 0 {
		return t, from
	}
	room := Room
	for _, l := range t.rest(statement, Room) {
		room -= utf8.RuneCountInString(l)
	}
	for _, m := range measured {
		n := utf8.RuneCountInString(m.line())
		if n == 0 || n > room {
			continue
		}
		if len(m.Values) > 0 {
			if from.Kind != sensitivity.Rows || !slices.Contains(from.MRNs, mrn) {
				continue
			}
			with := from
			with.Beside = append(slices.Clone(from.Beside), m.origin(mrn))
			if judge(with).Class.Known() != judge(from).Class.Known() {
				continue
			}
			from = with
		}
		t.Measured, room = append(t.Measured, m), room-n
	}
	return t, from
}
