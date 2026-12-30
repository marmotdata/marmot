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
	read := *r.selects[0]
	s := &read
	s.where = r.more(s, s.where)
	if s.nested || s.having || s.joinsPartial || len(s.tables) == 0 || !s.where.known() {
		return ""
	}
	where, figures, ok := r.figures(s)
	if !ok || !r.oneName(s, where, figures) {
		return ""
	}
	text := ""
	switch rows, ok := r.rows(s, where); {
	case !ok:
		return ""
	case where != nil:
		text = "Covers only " + rows + "."
	case s.limited && !s.grouped, c.Truncated, c.Chart != nil && c.Chart.Cut, cutsRows(c.Statement, c.RowCount):
		// True of what was added up, but beside the top ten it reads as if they were all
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
		if r.dropsBlanks(s, t, where) && !slices.Contains(said, t.column.name) {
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
	tests := c.always()
	if slices.ContainsFunc(tests, func(t columnTest) bool {
		return t.op == "null" && slices.ContainsFunc(tests, func(o columnTest) bool { return o.column == t.column && o.op != "null" })
	}) {
		// No row passes both, though the words would let some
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
	var out, either []string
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
			p, whole, ok := r.either(s, c)
			if whole {
				either = append(either, p)
			} else {
				out = append(out, p)
			}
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
		_, info, _ := r.column(s, t.column)
		if t.op == ">" && len(t.values) == 1 {
			// After a day is from the next one on, where the column has no time of day
			if d, _, ok := dayIn(t.values[0]); ok {
				if t.through != "day" && !strings.EqualFold(info.Type, "date") {
					return nil, false
				}
				t.op, t.values = ">=", []sqlValue{{d.AddDate(0, 0, 1).Format(time.DateOnly), tokString}}
			}
		}
		if t.through == "" && momentType.MatchString(info.Type) && slices.Contains([]string{"=", "in", "<>", "not in"}, t.op) && slices.ContainsFunc(t.values, func(v sqlValue) bool { _, _, ok := dayIn(v); return ok }) {
			// A moment that is a day is only its midnight
			return nil, false
		}
		if from, to, ok := span(t); ok {
			// The other end of the period, when another condition gives it
			for j := i + 1; j < len(tests) && (from.IsZero() || to.IsZero()); j++ {
				f, u, ok := span(tests[j])
				if !ok || tests[j].column != t.column || from.IsZero() == f.IsZero() || to.IsZero() == u.IsZero() {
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
			if to.Hour() == 12 && momentType.MatchString(info.Type) {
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
	for _, p := range either {
		// Last, so that what follows cannot be read as part of it
		if len(out)+len(either) > 1 {
			p = "either " + p
		}
		out = append(out, p)
	}
	return out, true
}

// either is an OR in words. whole is set when it stands as an either ... or, rather than as one condition that keeps the rows with no value too.
func (r *reading) either(s *sqlSelect, c *condition) (text string, whole, ok bool) {
	if len(c.kids) == 2 {
		for i, k := range c.kids {
			main := c.kids[1-i].always()
			if k.op != "test" || k.test.op != "null" || len(main) != 1 || c.kids[1-i].op == "and" || main[0].column != k.test.column {
				continue
			}
			p, ok := r.phrases(s, c.kids[1-i])
			return strings.Join(p, "") + " or has no value", false, ok && len(p) == 1 && main[0].op != "null"
		}
	}
	var parts []string
	for _, k := range c.kids {
		// A row with no value in what one part leaves out is lost to that part alone, which has no short words
		p, ok := r.phrases(s, k)
		if !ok || len(p) != 1 || k.op == "or" || slices.ContainsFunc(k.all(), func(t columnTest) bool { return t.leavesOut() && t.op != "false" }) || slices.ContainsFunc(k.always(), func(t columnTest) bool { return t.leavesOut() && t.op != "false" }) {
			return "", true, false
		}
		parts = append(parts, p[0])
	}
	return strings.Join(parts, " or "), true, true
}

// dayIn is dayOf for a value that may say it is in UTC, or that is the last second of a day, which it then gives with its time.
func dayIn(v sqlValue) (day time.Time, last, ok bool) {
	v.text = strings.TrimSuffix(strings.TrimSuffix(v.text, "+00:00"), "+00")
	if day, _, ok = dayOf(v); ok || v.kind != tokString {
		return day, false, ok
	}
	d, err := time.Parse("2006-01-02 15:04:05", strings.Replace(v.text, "T", " ", 1))
	return d, true, err == nil && d.Nanosecond() == 0 && d.Format(time.TimeOnly) == "23:59:59"
}

// span is the days a test on a date keeps, the last at noon when the statement names it as the last, at its last second when it names that and at midnight when it stops before the day after. An end the test does not give is zero.
func span(t columnTest) (from, to time.Time, ok bool) {
	if len(t.values) == 0 {
		return from, to, false
	}
	first, last, ok := dayIn(t.values[0])
	if !ok || last && t.op != "<=" {
		return from, to, false
	}
	upTo := func(d time.Time, last bool) time.Time {
		if last {
			return d
		}
		return d.Add(12 * time.Hour)
	}
	switch t.op {
	case ">=":
		return first, to, true
	case "<":
		return from, first.AddDate(0, 0, -1), true
	case "<=":
		return from, upTo(first, last), true
	case "between":
		second, last, ok := dayIn(t.values[1])
		return first, upTo(second, last), ok
	}
	return from, to, false
}

func periodPhrase(column string, from, to time.Time) string {
	end := to.Format(dayWords)
	if to.Second() == 59 {
		end += " at 23:59:59"
	}
	switch {
	case to.IsZero():
		return column + " is " + from.Format(dayWords) + " or later"
	case from.IsZero():
		return column + " is " + end + " or earlier"
	}
	return column + " is from " + from.Format(dayWords) + " to " + end
}

// phrase is a test in words.
func phrase(t columnTest) (string, bool) {
	values := make([]string, 0, len(t.values))
	for _, v := range t.values {
		text := v.text
		if v.kind == tokWord && text == "null" && t.through != "column" {
			// No row is the same as no value
			return "", false
		}
		if t.through == "lower" && text != strings.ToLower(text) || t.through == "upper" && text != strings.ToUpper(text) {
			// It holds for no row, whatever the words would say
			return "", false
		}
		if d, _, ok := dayOf(v); ok {
			text = d.Format(dayWords)
		} else if !plainValue.MatchString(text) && v.kind == tokString {
			text = `"` + catalogueLine(text) + `"`
		}
		values = append(values, text)
	}
	column := t.column.name
	switch t.through {
	case "column":
		return column + map[string]string{"<>": " is not the same as ", "<": " is under ", "<=": " is at most ", ">": " is over ", ">=": " is at least "}[t.op] + values[0], true
	case "today":
		return column + " is " + sinceToday(t.op, values[0]), true
	case "trim":
		return column + " is empty or only spaces", true
	}
	switch t.op {
	case "=", "in":
		if t.through == "day" {
			return "", false
		}
		if len(values) == 1 && t.values[0] == (sqlValue{"", tokString}) {
			return column + " is empty", true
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
		if strings.Contains(inner, "_") || inner != strings.TrimSpace(inner) || inner == "" || t.through == "day" {
			return "", false
		}
		does := map[string][4]string{"like": {" contains ", " starts with ", " ends with ", " is "}, "not like": {" does not contain ", " does not start with ", " does not end with ", " is not "}}[t.op]
		before, after := strings.HasPrefix(text, "%"), strings.HasSuffix(text, "%")
		switch {
		case before && after:
			return column + does[0] + strings.Join(strings.FieldsFunc(inner, func(r rune) bool { return r == '%' }), " then "), true
		case strings.Contains(inner, "%"):
			return "", false
		case after:
			return column + does[1] + inner, true
		case before:
			return column + does[2] + inner, true
		}
		return column + does[3] + values[0], true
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
