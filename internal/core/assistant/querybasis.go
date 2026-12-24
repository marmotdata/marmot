package assistant

import (
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// A figure on a card says nothing of what it was counted over, and the answer above it may say something else: "from returned hires" stood over a sum of every hire. So a card says in a sentence what its statement covers, read from the statement alone. It is there only when every condition was read, those inside its figures too (queryfigures.go), since half of them would mislead.

// maxBasisRunes bounds the sentences, and maxFigureRunes those that go through several figures; longer ones are left to the SQL.
const (
	maxBasisRunes  = 280
	maxFigureRunes = 200
)

// plainValue is a value that reads as one without quotes around it.
var plainValue = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}_.-]*$`)

// basis is what a card's query covers, in a sentence or two for the person, or empty when that is not certain.
func (c *QueryCard) basis() string {
	r := c.reading
	if r == nil || len(r.selects) != 1 {
		return ""
	}
	s := r.selects[0]
	if s.nested || s.having || s.joinsPartial || len(s.tables) == 0 || !s.where.known() {
		return ""
	}
	where, figures, ok := r.figures(s)
	if !ok {
		return ""
	}
	text := ""
	switch rows, ok := r.rows(s, where); {
	case !ok:
		return ""
	case where != nil:
		text = "Covers only " + rows + "."
	case s.limited && !s.grouped:
		return ""
	case slices.ContainsFunc(figures, func(f ownFigure) bool { return f.rows == nil }):
		text = "Covers every row of " + s.tables[0].short()
		if len(s.tables) > 1 {
			var joined []string
			for _, t := range s.tables[1:] {
				joined = append(joined, t.short())
			}
			text += " joined to " + andList(joined, "and")
		}
		text += "."
	}
	more, ok := r.figureWords(s, where, figures)
	if !ok {
		return ""
	}
	text = strings.TrimSpace(text + more)
	var said []string
	for _, t := range where.always() {
		if _, _, lost := r.losesBlanks(s, t, where.all()); lost && !slices.Contains(said, t.column.name) {
			said = append(said, t.column.name)
			text += " Rows with no value in " + t.column.name + " are left out."
		}
		if t.leavesOut() {
			if d, ok := r.unheld(s, t); ok && strings.HasPrefix(d.key, "value ") {
				values := make([]string, 0, len(t.values))
				for _, v := range t.values {
					values = append(values, v.text)
				}
				text += " The column " + t.column.name + " never holds " + andList(values, "or") + "."
			}
		}
	}
	if n := utf8.RuneCountInString(text); n > maxBasisRunes || more != "" && n > maxFigureRunes {
		return ""
	}
	return text
}

// rows are the rows a filter keeps, in words, or false when that is not certain.
func (r *reading) rows(s *sqlSelect, c *condition) (string, bool) {
	if c == nil {
		return "rows", true
	}
	if !c.known() || slices.ContainsFunc(c.all(), func(t columnTest) bool { return r.ambiguous(s, t.column) }) {
		return "", false
	}
	rest, matches, ok := r.matches(s, c)
	if !ok {
		return "", false
	}
	text := "rows"
	if len(matches) > 0 {
		text += " of " + s.tables[0].short() + " with " + andList(matches, "and")
	}
	if rest != nil {
		phrases, ok := r.phrases(s, rest)
		if !ok {
			return "", false
		}
		text += " where " + andList(phrases, "and")
	}
	return text, true
}

// matches takes out of a filter its tests of whether a row has a match in a table joined to it with LEFT JOIN, and puts them in words: "client_id has no value" says nothing to a person of clients without a pickup. ok is false when such a table's column is tested in a way that may mean either, a missing match or a missing value.
func (r *reading) matches(s *sqlSelect, c *condition) (rest *condition, phrases []string, ok bool) {
	kids := []*condition{c}
	if c.op == "and" {
		kids = c.kids
	}
	var left []*condition
	for _, k := range kids {
		t := k.test
		if k.op == "test" && (t.op == "null" || t.op == "not null") {
			if table, _, found := r.column(s, t.column); !found && len(s.tables) > 1 {
				return nil, nil, false
			} else if table.matchedOn != "" {
				if !strings.Contains(table.matchedOn, " "+strings.ToLower(t.column.name)+" ") {
					return nil, nil, false
				}
				phrases = append(phrases, map[string]string{"null": "no match in ", "not null": "a match in "}[t.op]+table.short())
				continue
			}
		} else if slices.ContainsFunc(k.all(), func(t columnTest) bool {
			table, _, _ := r.column(s, t.column)
			return t.op == "null" && table.matchedOn != ""
		}) {
			return nil, nil, false
		}
		left = append(left, k)
	}
	switch len(left) {
	case 0:
		return nil, phrases, true
	case 1:
		return left[0], phrases, true
	}
	return &condition{op: "and", kids: left}, phrases, true
}

// andList is a list as a sentence has one.
func andList(parts []string, word string) string {
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " " + word + " " + parts[len(parts)-1]
}

// phrases are a filter's conditions in words, or false when one of them cannot be put so.
func (r *reading) phrases(s *sqlSelect, c *condition) ([]string, bool) {
	var tests []columnTest
	var out []string
	var walk func(c *condition) bool
	walk = func(c *condition) bool {
		switch c.op {
		case "and":
			for _, k := range c.kids {
				if !walk(k) {
					return false
				}
			}
			return true
		case "or":
			// A condition that keeps the rows with no value as well
			if len(c.kids) != 2 || c.kids[0].op != "test" && c.kids[0].op != "not" || c.kids[1].op != "test" || c.kids[1].test.op != "null" {
				return false
			}
			main := c.kids[0].always()
			if len(main) != 1 || !strings.EqualFold(main[0].column.name, c.kids[1].test.column.name) {
				return false
			}
			p, ok := phrase(main[0])
			out = append(out, p+" or has no value")
			return ok
		}
		found := c.always()
		if len(found) != 1 {
			return false
		}
		tests = append(tests, found[0])
		return true
	}
	if !walk(c) {
		return nil, false
	}
	for i := 0; i < len(tests); i++ {
		t := tests[i]
		if from, to, ok := span(t); ok {
			// The other end of the period, when another condition gives it
			for j := i + 1; j < len(tests) && (from.IsZero() || to.IsZero()); j++ {
				f, u, ok := span(tests[j])
				if !ok || tests[j].column != t.column || from.IsZero() == f.IsZero() {
					continue
				}
				if from.IsZero() {
					from = f
				} else {
					to = u
				}
				tests = slices.Delete(tests, j, j+1)
				break
			}
			_, info, _ := r.column(s, t.column)
			if to.Hour() != 0 && momentType.MatchString(info.Type) {
				// Up to a day, on a column with a time of day, is only up to its start
				return nil, false
			}
			out = append(out, periodPhrase(t.column.name, from, to))
			continue
		}
		p, ok := phrase(t)
		if !ok {
			return nil, false
		}
		out = append(out, p)
	}
	return out, true
}

// span is the days a test on a date keeps, the last at noon when the statement names it as the last and at midnight when it stops before the day after. An end the test does not give is zero.
func span(t columnTest) (from, to time.Time, ok bool) {
	if len(t.values) == 0 {
		return from, to, false
	}
	first, _, ok := dayOf(t.values[0])
	if !ok {
		return from, to, false
	}
	const noon = 12 * time.Hour
	switch t.op {
	case ">=":
		return first, to, true
	case "<":
		return from, first.AddDate(0, 0, -1), true
	case "<=":
		return from, first.Add(noon), true
	case "between":
		last, _, ok := dayOf(t.values[1])
		return first, last.Add(noon), ok
	}
	return from, to, false
}

func periodPhrase(column string, from, to time.Time) string {
	switch {
	case to.IsZero():
		return column + " is " + from.Format(dayWords) + " or later"
	case from.IsZero():
		return column + " is " + to.Format(dayWords) + " or earlier"
	}
	return column + " is from " + from.Format(dayWords) + " to " + to.Format(dayWords)
}

// phrase is a test in words.
func phrase(t columnTest) (string, bool) {
	values := make([]string, 0, len(t.values))
	for _, v := range t.values {
		text := v.text
		if d, _, ok := dayOf(v); ok {
			text = d.Format(dayWords)
		} else if !plainValue.MatchString(text) && v.kind == tokString {
			text = `"` + catalogueLine(text) + `"`
		}
		values = append(values, text)
	}
	column := t.column.name
	switch t.op {
	case "=", "in":
		if t.through == "day" {
			return "", false
		}
		return column + " is " + andList(values, "or"), true
	case "<>", "not in":
		if t.through == "day" {
			return "", false
		}
		return column + " is not " + andList(values, "or"), true
	case "true", "false":
		return column + " is " + t.op, true
	case "is not true":
		return column + " is false or has no value", true
	case "is not false":
		return column + " is true or has no value", true
	case "null":
		return column + " has no value", true
	case "not null":
		return column + " has a value", true
	case "like", "not like":
		text := t.values[0].text
		inner := strings.Trim(text, "%")
		if strings.ContainsAny(inner, "%_") || inner == "" || t.through != "" {
			return "", false
		}
		does := map[string][2]string{"like": {" contains ", " starts with "}, "not like": {" does not contain ", " does not start with "}}[t.op]
		switch {
		case strings.HasPrefix(text, "%") && strings.HasSuffix(text, "%"):
			return column + does[0] + inner, true
		case strings.HasSuffix(text, "%"):
			return column + does[1] + inner, true
		}
		return "", false
	}
	if t.values[0].kind != tokNumber {
		return "", false
	}
	switch t.op {
	case ">":
		return column + " is over " + values[0], true
	case ">=":
		return column + " is at least " + values[0], true
	case "<":
		return column + " is under " + values[0], true
	case "<=":
		return column + " is at most " + values[0], true
	case "between":
		return column + " is between " + values[0] + " and " + values[1], true
	}
	return "", false
}
