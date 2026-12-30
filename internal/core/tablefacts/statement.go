package tablefacts

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/marmotdata/plugin-sdk/mrn"

	"github.com/marmotdata/marmot/internal/core/sqlwitness"
)

// statement is what is read off SQL to tell which joins it has. It is no parser: what it does not make out counts as not there, so a line too many is told and none too few.
type statement struct {
	words string
	// code is the statement in lower case with blanks for its strings and comments, and text the same with its strings, each thing at its place in both.
	code, text string
	// places are the tables read, each with the name the rest of the statement has for it.
	places []tablePlace
	equal  [][2]operand
	using  [][]string
	// within are the subqueries that have a name, in the order they end.
	within []subquery
}

// subquery is a part of a statement in parentheses, by where it stands, and what the rest calls it.
type subquery struct {
	start, end int
	called     string
}

// tablePlace has a table as it is written, its last name and what the rest of the statement calls it.
type tablePlace struct {
	path, table, called string
	at                  int
}

// operand is a column as it is written, with what stands before its dot.
type operand struct{ of, column string }

const (
	sqlName = "(?:\"[^\"]+\"|`[^`]+`|\\[[^\\]]+\\]|[\\pL_][\\pL\\pN_$]*)"
	sqlPath = sqlName + `(?:\s*\.\s*` + sqlName + `)*`
)

var (
	sqlNames    = regexp.MustCompile(sqlName)
	readsTable  = regexp.MustCompile(`\b(?:from|join)\s+(?:only\s+)?(` + sqlPath + `)(?:\s+(?:as\s+)?(` + sqlName + `))?`)
	moreTables  = regexp.MustCompile(`^\s*,\s*(` + sqlPath + `)(?:\s+(?:as\s+)?(` + sqlName + `))?`)
	isEqual     = regexp.MustCompile(`(` + sqlPath + `)\s*=\s*(` + sqlPath + `)`)
	usesNames   = regexp.MustCompile(`\busing\s*\(([^()]*)\)`)
	namesBefore = regexp.MustCompile(`(` + sqlName + `)\s*(?:\([^()]*\)\s*)?\bas\s*(?:(?:not\s+)?materialized\s*)?\(`)
	namesAfter  = regexp.MustCompile(`^\s*(?:as\s+)?(` + sqlName + `)`)
	selects     = regexp.MustCompile(`^\s*(?:select|with)\b`)
	// afterTable are the words that may follow a table and are no name for it.
	afterTable = strings.Fields("on using where group order having limit offset fetch union intersect except join inner left right full cross natural window for tablesample qualify returning set with lateral when")
)

func readStatement(sql string) statement {
	s := statement{words: strings.ToLower(sql)}
	// What a comment or a string says is not done
	blanked := sqlwitness.Code(sql, "")
	code := strings.ToLower(blanked)
	s.code, s.text = lowerInPlace(blanked), lowerInPlace(withStrings(sql, blanked))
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
			p := placeOf(rest[m[2]:m[3]], called, named)
			p.at = len(code) - len(rest) + m[2]
			s.places = append(s.places, p)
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
	s.within = subqueries(code)
	return s
}

// withStrings puts the strings of a statement back where they are blank in its code.
func withStrings(sql, code string) string {
	out := []byte(code)
	for i := 0; i < len(sql); i++ {
		if sql[i] != '\'' || code[i] != ' ' {
			if code[i] == ' ' && sql[i] != ' ' {
				// A comment goes on until there is code or a line ends
				for i+1 < len(sql) && code[i+1] == ' ' && sql[i+1] != '\n' {
					i++
				}
			}
			continue
		}
		for start := i; ; {
			out[i] = sql[i]
			i++
			if i >= len(sql) || sql[i] == '\'' && i > start {
				break
			}
		}
		if i < len(sql) {
			out[i] = sql[i]
		}
	}
	return string(out)
}

// lowerInPlace is lower case for the letters that keep their length by it, so that every place stays where it was.
func lowerInPlace(s string) string {
	return strings.Map(func(r rune) rune {
		if l := unicode.ToLower(r); utf8.RuneLen(l) == utf8.RuneLen(r) {
			return l
		}
		return r
	}, s)
}

// someRows are the words of a statement that leaves rows of a table out, or counts only some of them.
var (
	someRows   = regexp.MustCompile(`\b(?:where|prewhere|having|qualify|filter|when|join|tablesample|sample|intersect|except|offset)\b`)
	firstRows  = regexp.MustCompile(`\b(?:limit|fetch|top)\b`)
	aggregates = regexp.MustCompile(`\b(?:sum|avg|count|min|max|total|median)\s*\(`)
	onlyEmpty  = regexp.MustCompile(`\bwhere\s+(` + sqlPath + `)\s+is\s+null\s*(?:$|;|\)|group\b|order\b)`)
)

// readsAll reports whether a share of all rows of the one table that a statement reads is one of the rows it read. A statement for the rows without a value in the column counts, since it asks for that share.
func (s statement) readsAll(column string) bool {
	tables := 0
	for _, p := range s.places {
		if !slices.ContainsFunc(s.within, func(q subquery) bool { return q.called == p.path }) {
			tables++
		}
	}
	if tables > 1 || firstRows.MatchString(s.code) && !aggregates.MatchString(s.code) {
		return false
	}
	code := s.code
	if m := onlyEmpty.FindStringSubmatchIndex(code); m != nil && operandOf(code[m[2]:m[3]]).column == strings.ToLower(column) {
		code = code[:m[0]] + code[m[3]:]
	}
	return !someRows.MatchString(code)
}

// subqueries are the parts of a statement that a WITH names, or a name after them.
func subqueries(code string) []subquery {
	named := map[int]string{}
	for _, m := range namesBefore.FindAllStringSubmatchIndex(code, -1) {
		named[m[1]-1] = code[m[2]:m[3]]
	}
	// near is as far as is looked for a name or a SELECT, so that many parentheses take no longer than their number
	const near = 300
	var open []int
	var out []subquery
	for i := range len(code) {
		switch code[i] {
		case '(':
			open = append(open, i)
		case ')':
			if len(open) == 0 {
				continue
			}
			start := open[len(open)-1]
			open = open[:len(open)-1]
			called := named[start]
			if called == "" && selects.MatchString(code[start+1:min(start+near, len(code))]) {
				if m := namesAfter.FindStringSubmatch(code[i+1 : min(i+near, len(code))]); m != nil && !slices.Contains(afterTable, m[1]) {
					called = m[1]
				}
			}
			if called != "" {
				out = append(out, subquery{start: start, end: i, called: partsOf(called)[0]})
			}
		}
	}
	return out
}

// namesOf is what the statement calls a table, also by a subquery that reads it.
func (s statement) namesOf(own func(path string) bool) map[string]bool {
	out := map[string]bool{}
	last, next := -1, 0
	ended := func(before int) {
		for ; next < len(s.within) && s.within[next].end < before; next++ {
			if q := s.within[next]; last > q.start {
				out[q.called] = true
			}
		}
	}
	for _, p := range s.places {
		ended(p.at)
		if own(p.path) || out[p.path] {
			out[p.called] = true
			last = p.at
		}
	}
	ended(math.MaxInt)
	return out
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
	here := s.namesOf(own)
	var called []string
	for _, p := range s.places {
		if sameTable(p.path, table) {
			called = append(called, p.called)
		}
	}
	if len(here) == 0 || len(called) == 0 || len(columns) != len(to) {
		return false
	}
	is := func(from, other operand, column, toColumn string) bool {
		return from.column == strings.ToLower(column) && (from.of == "" || here[from.of]) &&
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
