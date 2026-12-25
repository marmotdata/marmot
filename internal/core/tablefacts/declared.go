package tablefacts

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// acceptedList is the metadata that holds the values tests allow.
const acceptedList = "accepted_values"

// Declared is every value a column may hold, as its source declares them in an enum or a constraint or a test of it lists them. They are a developer's words and part of the schema, so none of them comes from a row.
type Declared struct {
	Column string
	Values []string
	// Number is set when a statement writes those that are numbers without quotes, and Nullable when the column may have no value as well.
	Number, Nullable bool
	// tested is whether only a test says so, who runs it and the day it last passed, which is empty when no result of it is known.
	tested  bool
	by, day string
}

var (
	wholeNumber = regexp.MustCompile(`^(?:small|big|tiny|medium)?int`)
	digits      = regexp.MustCompile(`^-?[0-9]{1,20}$`)
)

func declaredOf(columns []asset.SchemaColumn) (out []Declared) {
	for _, c := range columns {
		if len(c.Values) > 0 {
			out = append(out, Declared{Column: c.Name, Values: c.Values, Number: wholeNumber.MatchString(strings.ToLower(c.Type)), Nullable: c.Nullable != nil && *c.Nullable})
		}
	}
	return out
}

func sameValues(a, b []string) bool {
	return slices.Equal(slices.Compact(slices.Sorted(slices.Values(a))), slices.Compact(slices.Sorted(slices.Values(b))))
}

// ListsAccepted reports whether metadata has values that tests allow, which are told in words of their own.
func ListsAccepted(metadata map[string]any) bool { return len(acceptedIn(metadata)) > 0 }

func acceptedIn(metadata map[string]any) (out []Declared) {
	if metadata[acceptedList] == nil {
		return nil
	}
	raw, err := json.Marshal(metadata[acceptedList])
	var entries []json.RawMessage
	if err != nil || json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	for _, entry := range entries[:min(len(entries), maxTestedRead)] {
		var a struct {
			Column string            `json:"column"`
			Values []json.RawMessage `json:"values"`
			Source string            `json:"source"`
			Tested string            `json:"tested"`
		}
		if json.Unmarshal(entry, &a) != nil || strings.TrimSpace(a.Column) == "" || len(a.Values) == 0 {
			continue
		}
		d := Declared{Column: a.Column, Number: true, tested: true, by: a.Source, day: a.Tested}
		for _, v := range a.Values {
			var s string
			if json.Unmarshal(v, &s) == nil {
				d.Number = false
			} else {
				s = string(v)
			}
			d.Values = append(d.Values, s)
		}
		out = append(out, d)
	}
	return out
}

// acceptedOf is what tests allow in columns by the names they have in the schema, or where it allows other values than the source. One with a day nobody can read is left out. One that names a column the schema lacks stays, as only the test may know of it.
func acceptedOf(columns []asset.SchemaColumn, metadata map[string]any) (out []Declared) {
	for _, d := range acceptedIn(metadata) {
		if _, err := time.Parse(time.DateOnly, d.day); err != nil && d.day != "" {
			continue
		}
		if len(columns) > 0 {
			i := lastColumn(columns, func(name string) bool { return name == d.Column })
			if i < 0 {
				i = lastColumn(columns, func(name string) bool { return strings.EqualFold(name, d.Column) })
			}
			if i >= 0 && sameValues(columns[i].Values, d.Values) {
				continue
			}
			c := asset.SchemaColumn{Name: d.Column}
			if i >= 0 {
				c = columns[i]
			}
			d.Column, d.Nullable = c.Name, c.Nullable != nil && *c.Nullable
			if c.Type != "" {
				d.Number = wholeNumber.MatchString(strings.ToLower(c.Type))
			}
		}
		if !slices.ContainsFunc(out, func(o Declared) bool { return o.Column == d.Column }) {
			out = append(out, d)
		}
	}
	return out
}

// Said is the values, in at most most characters, with how many are left out: those that do not fit and those that cannot be written as they are, since another form of one would find no row.
func (d Declared) Said(most int) string { return d.said("", "it", most) }

// said starts with before when the source declares the values, and names the column as it when a test lists them.
func (d Declared) said(before, it string, most int) string {
	var parts []string
	for _, v := range d.Values {
		if len(parts) == maxKinds {
			break
		}
		if d.Number && digits.MatchString(v) {
			parts = append(parts, v)
		} else if q := `"` + v + `"`; quote(line(v), maxValue) == q {
			parts = append(parts, q)
		} else if line(v) == v && !strings.Contains(v, "'") && utf8.RuneCountInString(v) <= maxValue {
			parts = append(parts, "'"+v+"'")
		}
	}
	start, end := before+"is declared to be one of ", ""
	if d.tested {
		who := name(cut(line(d.by), maxSource))
		if who == "" {
			who = "its source"
		}
		if at, err := time.Parse(time.DateOnly, d.day); err == nil {
			start = fmt.Sprintf("%s tested on %s that %s is one of ", who, at.Format("2 January 2006"), it)
		} else {
			start, end = fmt.Sprintf("%s has a test that %s is one of ", who, it), " (no result of it is known)"
		}
	}
	if d.Nullable {
		end = ", or no value (NULL)" + end
	}
	for n := len(parts); n > 0; n-- {
		s := start + strings.Join(parts[:n], ", ")
		if left := len(d.Values) - n; left == 1 {
			s += " and 1 more value"
		} else if left > 1 {
			s += " and " + strconv.Itoa(left) + " more values"
		}
		if s += end; utf8.RuneCountInString(s) <= most {
			return s
		}
	}
	return ""
}

func (d Declared) line() string {
	if s := d.said(name(d.Column)+" ", name(d.Column), maxMeasured); s != "" {
		return s + "."
	}
	return ""
}

// AcceptedBeside is what tests allow in the columns that are not among those shown or whose source declares other values, for a card that tells the rest at their columns.
func (t Table) AcceptedBeside(shown []asset.SchemaColumn) string {
	var out []string
	for _, d := range t.Declared {
		if at, _ := t.DeclaredOn(d.Column); d.tested && (!at.tested || !slices.ContainsFunc(shown, func(c asset.SchemaColumn) bool { return c.Name == d.Column })) {
			out = append(out, d.line())
		}
	}
	return strings.Join(out, " ")
}

// DeclaredOn is what the source declares a column may hold, or false when it does not.
func (t Table) DeclaredOn(column string) (Declared, bool) {
	i := slices.IndexFunc(t.Declared, func(d Declared) bool { return d.Column == column })
	if i < 0 {
		return Declared{}, false
	}
	return t.Declared[i], true
}

// declaredIn is what is declared of the columns a statement names.
func (t Table) declaredIn(statement string) (out []Declared) {
	statement = strings.ToLower(statement)
	for _, d := range t.Declared {
		if Names(statement, strings.ToLower(d.Column)) {
			out = append(out, d)
		}
	}
	return out
}

// toldDeclared is the table with only what is declared of columns whose name makes the result no more sensitive than it is.
func (t Table) toldDeclared(statement, mrn string, from sensitivity.Origin, judge func(sensitivity.Origin) sensitivity.Held) Table {
	declared := t.declaredIn(statement)
	t.Declared = nil
	if len(declared) == 0 || from.Kind != sensitivity.Rows || !slices.Contains(from.MRNs, mrn) {
		return t
	}
	alone := judge(from).Class.Known()
	for _, d := range declared[:min(len(declared), maxJudged)] {
		with := from
		with.Columns = append(slices.Clone(from.Columns), d.Column)
		if judge(with).Class.Known() == alone {
			t.Declared = append(t.Declared, d)
		}
	}
	return t
}
