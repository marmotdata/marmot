package tablefacts

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Declared is every value a column may hold, as its source declares them in an enum or a constraint. They are a developer's words and part of the schema, so none of them comes from a row.
type Declared struct {
	Column string
	Values []string
	// Number is set when a statement writes them without quotes.
	Number bool
}

var wholeNumber = regexp.MustCompile(`^(?:small|big|tiny|medium)?int`)

func declaredOf(columns []asset.SchemaColumn) (out []Declared) {
	for _, c := range columns {
		if len(c.Values) > 0 {
			out = append(out, Declared{Column: c.Name, Values: c.Values, Number: wholeNumber.MatchString(strings.ToLower(c.Type))})
		}
	}
	return out
}

// Said is the values, in at most most characters, with how many are left out when they do not all fit.
func (d Declared) Said(most int) string {
	parts := make([]string, len(d.Values))
	for i, v := range d.Values {
		if parts[i] = line(v); !d.Number {
			parts[i] = quote(line(v), maxValue)
		}
	}
	for n := len(parts); n > 0; n-- {
		s := "is declared to be one of " + strings.Join(parts[:n], ", ")
		if left := len(parts) - n; left == 1 {
			s += " and 1 more value"
		} else if left > 1 {
			s += " and " + strconv.Itoa(left) + " more values"
		}
		if utf8.RuneCountInString(s) <= most {
			return s
		}
	}
	return ""
}

func (d Declared) line() string {
	if s := d.Said(maxMeasured); s != "" {
		return name(d.Column) + " " + s + "."
	}
	return ""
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
func (t Table) toldDeclared(statement string, from sensitivity.Origin, judge func(sensitivity.Origin) sensitivity.Held) Table {
	declared := t.declaredIn(statement)
	t.Declared = nil
	if len(declared) == 0 {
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
