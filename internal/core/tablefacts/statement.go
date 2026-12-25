package tablefacts

import (
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"

	"github.com/marmotdata/marmot/internal/core/sqlwitness"
)

// statement is what is read off SQL to tell which joins it has. It is no parser: what it does not make out counts as not there, so a line too many is told and none too few.
type statement struct {
	words string
	// places are the tables read, each with the name the rest of the statement has for it.
	places []tablePlace
	equal  [][2]operand
	using  [][]string
}

// tablePlace has a table as it is written, its last name and what the rest of the statement calls it.
type tablePlace struct{ path, table, called string }

// operand is a column as it is written, with what stands before its dot.
type operand struct{ of, column string }

const (
	sqlName = "(?:\"[^\"]+\"|`[^`]+`|\\[[^\\]]+\\]|[\\pL_][\\pL\\pN_$]*)"
	sqlPath = sqlName + `(?:\s*\.\s*` + sqlName + `)*`
)

var (
	sqlNames   = regexp.MustCompile(sqlName)
	readsTable = regexp.MustCompile(`\b(?:from|join)\s+(?:only\s+)?(` + sqlPath + `)(?:\s+(?:as\s+)?(` + sqlName + `))?`)
	moreTables = regexp.MustCompile(`^\s*,\s*(` + sqlPath + `)(?:\s+(?:as\s+)?(` + sqlName + `))?`)
	isEqual    = regexp.MustCompile(`(` + sqlPath + `)\s*=\s*(` + sqlPath + `)`)
	usesNames  = regexp.MustCompile(`\busing\s*\(([^()]*)\)`)
	// afterTable are the words that may follow a table and are no name for it.
	afterTable = strings.Fields("on using where group order having limit offset fetch union intersect except join inner left right full cross natural window for tablesample qualify returning set with lateral when")
)

func readStatement(sql string) statement {
	s := statement{words: strings.ToLower(sql)}
	// What a comment or a string says is not done
	code := strings.ToLower(sqlwitness.Code(sql, ""))
	for rest := code; ; {
		m := readsTable.FindStringSubmatchIndex(rest)
		if m == nil {
			break
		}
		// The search goes on after the list, so that no table is read twice
		for m != nil {
			called := ""
			if m[4] >= 0 {
				called = rest[m[4]:m[5]]
			}
			named := !slices.Contains(afterTable, called)
			s.places = append(s.places, placeOf(rest[m[2]:m[3]], called, named))
			end := m[1]
			if !named {
				end = m[4]
			}
			rest = rest[end:]
			m = moreTables.FindStringSubmatchIndex(rest)
		}
	}
	for _, m := range isEqual.FindAllStringSubmatchIndex(code, -1) {
		// One of a sum is no column alone
		before, after := strings.TrimRight(code[:m[0]], " \t\n\r"), strings.TrimLeft(code[m[1]:], " \t\n\r")
		if before != "" && strings.ContainsAny(before[len(before)-1:], "+-*/%|.") || after != "" && strings.ContainsAny(after[:1], "+-*/%|(.") {
			continue
		}
		s.equal = append(s.equal, [2]operand{operandOf(code[m[2]:m[3]]), operandOf(code[m[4]:m[5]])})
	}
	for _, m := range usesNames.FindAllStringSubmatch(code, -1) {
		s.using = append(s.using, partsOf(m[1]))
	}
	return s
}

func placeOf(path, called string, named bool) tablePlace {
	parts := partsOf(path)
	p := tablePlace{path: strings.Join(parts, "."), table: parts[len(parts)-1], called: parts[len(parts)-1]}
	if called != "" && named {
		p.called = partsOf(called)[0]
	}
	return p
}

func operandOf(path string) operand {
	parts := partsOf(path)
	o := operand{column: parts[len(parts)-1]}
	if len(parts) > 1 {
		o.of = parts[len(parts)-2]
	}
	return o
}

// partsOf are the names in a path, without their quotes.
func partsOf(path string) []string {
	parts := sqlNames.FindAllString(path, -1)
	for i, p := range parts {
		parts[i] = strings.Trim(p, "\"`[]")
	}
	return parts
}

// joins reports whether the statement reads a table to join the one it is told of to it. itself is whether the two are the same, which are joined only when it is read twice.
func (s statement) joins(table string, itself bool) bool {
	target := lastName(table)
	if itself {
		n := 0
		for _, p := range s.places {
			if p.table == target {
				n++
			}
		}
		return n > 1
	}
	// Where nothing else is read there is nothing to join
	alone := len(s.places) == 1 && s.places[0].table == target
	return !alone && Names(s.words, target)
}

// has reports whether the statement joins the table that own knows to another on these columns already.
func (s statement) has(own func(path string) bool, table string, columns, to []string) bool {
	var here, called []string
	for _, p := range s.places {
		if own(p.path) {
			here = append(here, p.called)
		}
		if sameTable(p.path, table) {
			called = append(called, p.called)
		}
	}
	if len(here) == 0 || len(called) == 0 || len(columns) != len(to) {
		return false
	}
	is := func(from, other operand, column, toColumn string) bool {
		return from.column == strings.ToLower(column) && (from.of == "" || slices.Contains(here, from.of)) &&
			other.column == strings.ToLower(toColumn) && (other.of == "" || slices.Contains(called, other.of))
	}
	for i := range columns {
		if !slices.ContainsFunc(s.equal, func(e [2]operand) bool { return is(e[0], e[1], columns[i], to[i]) || is(e[1], e[0], columns[i], to[i]) }) &&
			(!strings.EqualFold(columns[i], to[i]) || !slices.ContainsFunc(s.using, func(names []string) bool { return slices.Contains(names, strings.ToLower(columns[i])) })) {
			return false
		}
	}
	return true
}

func lastName(table string) string {
	return strings.ToLower(table[strings.LastIndex(table, ".")+1:])
}

// itself reports whether a table that a reference names is this one, as far as both say where they are.
func (t Table) itself(table string) bool {
	m, err := mrn.ParseMRN(t.MRN)
	if err != nil {
		return false
	}
	return sameTable(m.Name, table)
}

// sameTable reports whether two names may be of one table, as far as both say where it is.
func sameTable(a, b string) bool {
	a, b = "."+strings.ToLower(a), "."+strings.ToLower(b)
	return strings.HasSuffix(a, b) || strings.HasSuffix(b, a)
}
