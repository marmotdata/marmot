package assistant

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The checks of a query leave alone a condition they do not read (sqlread.go). The sentence on a card has to have every one, so it reads a few more, each into what it says of a column.

var (
	numberType = regexp.MustCompile(`(?i)^(?:u?int|integer|bigint|smallint|tinyint|numeric|decimal|number|float|double|real)`)
	// someDays is how many days an interval is, as '14 days' or '14'.
	someDays = regexp.MustCompile(`(?i)^(\d{1,4})(?: days?)?$`)
)

// more is a filter with what was not read in it read, where this can.
func (r *reading) more(s *sqlSelect, c *condition) *condition {
	if c == nil || c.op == "test" || c.op == "not" {
		// Not what a NOT is over, since what is read here takes rows with no value into account, which NOT turns round too
		return c
	}
	if c.op != "unknown" {
		out := &condition{op: c.op}
		for _, k := range c.kids {
			out.kids = append(out.kids, r.more(s, k))
		}
		return out
	}
	for _, read := range []func(*sqlSelect, []sqlToken) *condition{r.readDistinct, r.readInstead, r.readTrimmed, r.readBeside, r.readToday} {
		if got := read(s, c.words); got != nil {
			return got
		}
	}
	return c
}

func testOf(t columnTest) *condition { return &condition{op: "test", test: t} }

// orNone is a test that a row with no value in its column passes too.
func orNone(t columnTest) *condition {
	return &condition{op: "or", kids: []*condition{testOf(t), testOf(columnTest{column: t.column, op: "null"})}}
}

// readDistinct reads a IS DISTINCT FROM 'x', which takes no value for a value like any other.
func (r *reading) readDistinct(_ *sqlSelect, tokens []sqlToken) *condition {
	column, rest, ok := readColumn(tokens)
	if !ok || len(rest) < 4 || !rest[0].is("is") {
		return nil
	}
	rest, op := rest[1:], "<>"
	if rest[0].is("not") {
		rest, op = rest[1:], "="
	}
	if len(rest) < 3 || !rest[0].is("distinct") || !rest[1].is("from") {
		return nil
	}
	v, ok := readValue(rest[2:])
	if !ok || v.kind == tokWord {
		return nil
	}
	t := columnTest{column: column, op: op, values: []sqlValue{v}}
	if op == "=" {
		return testOf(t)
	}
	return orNone(t)
}

// readInstead reads coalesce(a, 'N') <> 'Y', where a row with no value goes by the value given in its place.
func (r *reading) readInstead(_ *sqlSelect, tokens []sqlToken) *condition {
	if len(tokens) < 6 || !tokens[0].is("coalesce", "ifnull", "nvl") || !tokens[1].is("(") {
		return nil
	}
	end := closing(tokens, 1)
	args := splitAt(tokens[2:end], ",")
	if len(args) != 2 {
		return nil
	}
	column, rest, ok := readColumn(args[0])
	instead, given := readValue(args[1])
	if !ok || !given || len(rest) > 0 || instead.kind == tokNumber || instead.text == "null" && instead.kind == tokWord {
		return nil
	}
	op, v := "=", sqlValue{"true", tokWord}
	if after := tokens[end+1:]; len(after) > 0 {
		if !after[0].is("=", "<>", "!=") {
			return nil
		}
		if !after[0].is("=") {
			op = "<>"
		}
		if v, ok = readValue(after[1:]); !ok {
			return nil
		}
	}
	// Texts that differ in case or spaces alone are the same in some databases
	same := instead == v
	if v.kind != instead.kind || !same && strings.EqualFold(strings.TrimSpace(v.text), strings.TrimSpace(instead.text)) {
		return nil
	}
	t := columnTest{column: column, op: op, values: []sqlValue{v}}
	if v.kind == tokWord {
		if v.text == "null" {
			return nil
		}
		t.op, t.values = strconv.FormatBool((v.text == "true") == (op == "=")), nil
	}
	if same == (op == "=") {
		return orNone(t)
	}
	return testOf(t)
}

// readTrimmed reads a trimmed text that is to be empty, which has nothing in it but spaces.
func (r *reading) readTrimmed(_ *sqlSelect, tokens []sqlToken) *condition {
	if len(tokens) < 6 || !tokens[0].is("trim", "btrim", "ltrim", "rtrim") || !tokens[1].is("(") {
		return nil
	}
	end := closing(tokens, 1)
	column, rest, ok := readColumn(tokens[2:end])
	if !ok || len(rest) > 0 || len(tokens) != end+3 || !tokens[end+1].is("=") || tokens[end+2] != (sqlToken{tokString, ""}) {
		return nil
	}
	return testOf(columnTest{column: column, through: "trim", op: "=", values: []sqlValue{{"", tokString}}})
}

// readBeside reads a comparison of two columns. Whether one is under the other is said of numbers alone, and that they differ only where both always have a value.
func (r *reading) readBeside(s *sqlSelect, tokens []sqlToken) *condition {
	column, rest, ok := readColumn(tokens)
	if !ok || len(rest) < 2 || !rest[0].is("<", "<=", ">", ">=", "<>", "!=") {
		return nil
	}
	other, after, ok := readColumn(rest[1:])
	// A name in quotes is a text in MySQL and BigQuery
	if !ok || len(after) > 0 || strings.EqualFold(column.name, other.name) || slices.ContainsFunc(rest, func(t sqlToken) bool { return t.kind == tokQuoted }) {
		return nil
	}
	of, a, ok1 := r.column(s, column)
	with, b, ok2 := r.column(s, other)
	_, _, alone := r.column(s, columnRef{name: other.name})
	if !ok1 || !ok2 || !alone || a.Type == "" || b.Type == "" {
		return nil
	}
	op := rest[0].text
	if op == "!=" {
		op = "<>"
	}
	always := func(null *bool) bool { return null != nil && !*null }
	if op == "<>" && (of.optional || with.optional || !always(a.Nullable) || !always(b.Nullable)) || op != "<>" && (!numberType.MatchString(a.Type) || !numberType.MatchString(b.Type)) {
		return nil
	}
	return testOf(columnTest{column: column, through: "column", op: op, values: []sqlValue{{other.name, tokWord}}})
}

// readToday reads a date compared with CURRENT_DATE, or with some days before it.
func (r *reading) readToday(s *sqlSelect, tokens []sqlToken) *condition {
	column, rest, ok := readColumn(tokens)
	if !ok || len(rest) < 2 || !rest[0].is("=", "<", "<=", ">", ">=") || !rest[1].is("current_date") {
		return nil
	}
	if _, info, ok := r.column(s, column); !ok || !strings.EqualFold(info.Type, "date") {
		return nil
	}
	days, back := "0", rest[2:]
	if len(back) > 0 {
		// - INTERVAL '14 days' and - INTERVAL 14 DAY
		if len(back) < 3 || !back[0].is("-") || !back[1].is("interval") || back[2].kind != tokString && back[2].kind != tokNumber {
			return nil
		}
		m := someDays.FindStringSubmatch(back[2].text)
		unit := len(back) == 4 && back[3].is("day", "days")
		if m == nil || len(back) != 3 && !unit || unit == strings.Contains(back[2].text, " ") || !slices.Contains([]string{"<", "<="}, rest[0].text) {
			return nil
		}
		days = strings.TrimLeft(m[1], "0")
		if days == "" {
			return nil
		}
	}
	return testOf(columnTest{column: column, through: "today", op: rest[0].text, values: []sqlValue{{days, tokNumber}}})
}

// sinceToday is a test against the day a query runs, in words that stay true when the card is read later.
func sinceToday(op, days string) string {
	const ran = "the day of the query"
	if days == "0" {
		return map[string]string{"=": "", "<": "before ", "<=": "on or before ", ">": "after ", ">=": "on or after "}[op] + ran
	}
	unit := " days"
	if days == "1" {
		unit = " day"
	}
	return map[string]string{"<": "more than ", "<=": "at least "}[op] + days + unit + " before " + ran
}
