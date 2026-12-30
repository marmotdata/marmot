package assistant

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// A figure may have a condition of its own, in a CASE or a FILTER, beside others that have none: guest sessions beside all of them. The card's sentence then says which figure has which, by its name. Only the forms below are read, and a list with any other gives no sentence.

// ownFigure is one figure of a select's list: the rows it is made of, or nil for every row the select keeps, and when it is the share of those that pass a test, that test.
type ownFigure struct {
	name        string
	rows, share *condition
	// of is what the share is of when it is not of rows, such as pieces
	of string
}

// aggregate is a count, sum and the like over the rows that pass a test, or over all of them.
type aggregate struct {
	name string
	of   []sqlToken
	rows *condition
}

var (
	aggregates = wordSet("count sum avg min max")
	// overRows are the functions whose result is of many rows, so a nullif of one leaves no row out.
	overRows = wordSet("count sum avg min max countif sumif avgif minif maxif uniq uniqexact approx_count_distinct")
	// conditional are the words that may keep a row out of a figure, beside those holdsCondition knows.
	conditional = []string{"case", "when", "filter", "if", "iif", "decode", "select", "qualify"}
)

// unconditional reports whether what a list holds has no condition of its own.
func unconditional(tokens []sqlToken) bool {
	for i, t := range tokens {
		calls := i+1 < len(tokens) && tokens[i+1].is("(")
		if t.is(conditional...) || calls && t.kind == tokWord && strings.HasSuffix(strings.ToLower(t.text), "if") && !t.is("nullif") {
			return false
		}
	}
	return !holdsCondition(tokens, nil)
}

// figures are those of a select's list and the filter that goes for all of them, a condition every one of them has included. ok is false when one of them has a condition this does not read.
func (r *reading) figures(s *sqlSelect) (where *condition, out []ownFigure, ok bool) {
	var own []string
	keys := splitAt(s.group, ",")
	if len(keys[0]) > 0 && keys[0][0].is("by") {
		keys[0] = keys[0][1:]
	}
	for i, it := range s.columns {
		if it.key(i, keys) {
			continue
		}
		if unconditional(it.words) {
			if a, ok := readAggregate(it.words); (!ok || a.name != "count") && r.weighs(s, it.words) {
				return nil, nil, false
			}
			out = append(out, ownFigure{name: it.alias})
			continue
		}
		f := ownFigure{name: it.alias}
		if a, ok := readAggregate(it.words); ok && (a.name == "count" || !r.weighs(s, a.of)) {
			f.rows = r.more(s, a.rows)
		} else if top, under, ok := readShare(it.words); ok && top.rows != nil && (top.name == "count" || top.name == "sum") && top.name == under.name && slices.Equal(top.of, under.of) {
			f.rows = r.more(s, under.rows)
			if f.share, ok = beyond(r.more(s, top.rows), f.rows); !ok {
				return nil, nil, false
			}
			if len(top.of) > 0 {
				// A share of an amount worked out from several columns, or of different members, has no short words
				c, rest, ok := readColumn(top.of)
				if !ok || len(rest) > 0 || top.of[0].is("distinct") {
					return nil, nil, false
				}
				f.of = c.name
			}
		} else {
			return nil, nil, false
		}
		out, own = append(out, f), append(own, it.alias)
	}
	// A figure may be made from another by its name
	for i, it := range s.columns {
		if len(own) > 0 && !it.key(i, keys) && slices.ContainsFunc(it.words, func(t sqlToken) bool {
			return t.named() && slices.ContainsFunc(own, func(name string) bool { return strings.EqualFold(name, t.text) })
		}) {
			return nil, nil, false
		}
	}
	if len(out) == 0 {
		return s.where, []ownFigure{{}}, true
	}
	shared := out[0].rows
	if shared == nil || slices.ContainsFunc(out, func(f ownFigure) bool { return !reflect.DeepEqual(f.rows, shared) }) {
		return s.where, out, true
	}
	for i := range out {
		out[i].rows = nil
	}
	return both(s.where, shared), out, true
}

// weighs reports whether an amount is worked out with a yes or no, as sum(pieces * ruined::int) is, which leaves rows out as a condition does.
func (r *reading) weighs(s *sqlSelect, tokens []sqlToken) bool {
	for i := range tokens {
		if i > 0 && tokens[i-1].is(".") {
			continue
		}
		if c, _, ok := readColumn(tokens[i:]); ok {
			if _, info, _ := r.column(s, c); strings.HasPrefix(strings.ToLower(info.Type), "bool") {
				return true
			}
		}
	}
	return false
}

// key reports whether an item of a list is no figure: a column, a value the rows are grouped by, or a CASE that only gives a row a label. None of them keeps a row out.
func (it selectItem) key(i int, groups [][]sqlToken) bool {
	if it.column != nil {
		return true
	}
	// Postgres groups by a table's column before a figure given its name
	many := slices.ContainsFunc(it.words, func(t sqlToken) bool { return overRows[strings.ToLower(t.text)] })
	if !many && slices.ContainsFunc(groups, func(g []sqlToken) bool {
		return len(g) > 0 && (slices.Equal(g, it.words) || len(g) == 1 && (g[0] == sqlToken{tokNumber, strconv.Itoa(i + 1)} || it.alias != "" && g[0].named() && strings.EqualFold(g[0].text, it.alias) && (it.words[0].is("case") || unconditional(it.words) || !slices.ContainsFunc(it.words, func(t sqlToken) bool { return t.is("(") }))))
	}) {
		return true
	}
	n := len(it.words)
	if many || n == 0 || !it.words[0].is("case") || !it.words[n-1].is("end") || slices.ContainsFunc(it.words[1:n-1], func(t sqlToken) bool { return t.is("case", "end", "select") }) {
		return false
	}
	for i, t := range it.words {
		if t.is("(") && !it.words[i-1].is("in", "and", "or", "not", "when", "(") && keepsMeaning[strings.ToLower(it.words[i-1].text)] == "" {
			return false
		}
		if t.is("then", "else") && (it.words[i+1].kind != tokString || !it.words[i+2].is("when", "else", "end")) {
			return false
		}
	}
	return true
}

// both is the filter of two, either of which may be nil.
func both(a, b *condition) *condition {
	var kids []*condition
	for _, k := range append(a.parts(), b.parts()...) {
		if !slices.ContainsFunc(kids, func(o *condition) bool { return reflect.DeepEqual(o, k) }) {
			kids = append(kids, k)
		}
	}
	switch len(kids) {
	case 0:
		return nil
	case 1:
		return kids[0]
	}
	return &condition{op: "and", kids: kids}
}

// parts are the conditions a filter joins with AND.
func (c *condition) parts() []*condition {
	switch {
	case c == nil:
		return nil
	case c.op != "and":
		return []*condition{c}
	}
	var out []*condition
	for _, k := range c.kids {
		out = append(out, k.parts()...)
	}
	return out
}

// beyond is what a filter asks for beyond another, when every row it keeps is one the other keeps too: the one is the other and more, or names fewer of the same column's values.
func beyond(c, other *condition) (*condition, bool) {
	left := c.parts()
	for _, o := range other.parts() {
		if i := slices.IndexFunc(left, func(k *condition) bool { return reflect.DeepEqual(k, o) }); i >= 0 {
			left = slices.Delete(left, i, i+1)
			continue
		}
		if !slices.ContainsFunc(left, func(k *condition) bool {
			return k.op == "test" && o.op == "test" && k.test.column == o.test.column && k.test.through == o.test.through && (k.test.op == "=" || k.test.op == "in") && o.test.op == "in" &&
				!slices.ContainsFunc(k.test.values, func(v sqlValue) bool { return !slices.Contains(o.test.values, v) })
		}) {
			return nil, false
		}
	}
	if len(left) == 0 {
		return nil, false
	}
	return both(nil, &condition{op: "and", kids: left}), true
}

// unbracketed is a figure without what does not change which rows it is made of: brackets, a type, rounding, and 0 in place of nothing.
func unbracketed(tokens []sqlToken) []sqlToken {
	for {
		n := len(tokens)
		if n < 3 {
			return tokens
		}
		if tokens[0].is("(") && closing(tokens, 0) == n-1 {
			tokens = tokens[1 : n-1]
			continue
		}
		if cast := lastCast(tokens); cast > 0 {
			tokens = tokens[:cast]
			continue
		}
		if tokens[0].kind != tokWord || !tokens[1].is("(") || closing(tokens, 1) != n-1 {
			return tokens
		}
		inner := tokens[2 : n-1]
		args := splitAt(inner, ",")
		number := len(args) == 2 && len(args[1]) == 1 && args[1][0].kind == tokNumber
		switch {
		case tokens[0].is("round") && (len(args) == 1 || number), tokens[0].is("coalesce", "ifnull") && number && isZero(args[1]):
			tokens = args[0]
		case tokens[0].is("cast") && len(splitAt(inner, "as")) == 2:
			tokens = splitAt(inner, "as")[0]
		default:
			return tokens
		}
	}
}

// lastCast is where the ::type a figure ends with starts, or 0.
func lastCast(tokens []sqlToken) int {
	for i := len(tokens) - 2; i > 0; i-- {
		if tokens[i].is("::") {
			rest := tokens[i+2:]
			if tokens[i+1].kind == tokWord && (len(rest) == 0 || rest[0].is("(") && closing(rest, 0) == len(rest)-1) {
				return i
			}
			return 0
		}
	}
	return 0
}

func isZero(tokens []sqlToken) bool {
	return len(tokens) == 1 && tokens[0].kind == tokNumber && strings.Trim(tokens[0].text, "0.") == ""
}

// readAggregate reads a count, sum, average, least or most, with its condition in a FILTER, in its name or in the CASE or IF it is taken over.
func readAggregate(tokens []sqlToken) (aggregate, bool) {
	tokens = unbracketed(tokens)
	if len(tokens) < 3 || tokens[0].kind != tokWord || !tokens[1].is("(") {
		return aggregate{}, false
	}
	name, ifs := strings.CutSuffix(strings.ToLower(tokens[0].text), "if")
	end := closing(tokens, 1)
	of, rest := tokens[2:end], tokens[end+1:]
	if !aggregates[name] {
		return aggregate{}, false
	}
	a := aggregate{name: name, of: of}
	switch {
	case len(rest) > 0:
		if ifs || len(rest) < 4 || !rest[0].is("filter") || !rest[1].is("(") || !rest[2].is("where") || closing(rest, 1) != len(rest)-1 {
			return aggregate{}, false
		}
		a.rows = readCondition(rest[3 : len(rest)-1])
	case ifs:
		args := splitAt(of, ",")
		if len(args) != 2 && (len(args) != 1 || name != "count") {
			return aggregate{}, false
		}
		a.rows, a.of = readCondition(args[len(args)-1]), nil
		if len(args) == 2 {
			a.of = args[0]
		}
	case !unconditional(of):
		distinct := of[0].is("distinct")
		if distinct {
			of = of[1:]
		}
		when, then, other, ok := readCase(of)
		// ELSE 0 adds nothing to a sum, and is a row like any other to a count, an average or the least
		if !ok || len(then) == 0 || then[0].is("null") || len(other) > 0 && !other[0].is("null") && (name != "sum" || !isZero(other)) || name == "sum" && isZero(then) {
			return aggregate{}, false
		}
		a.rows, a.of = readCondition(when), then
		if distinct {
			a.of = append([]sqlToken{{tokWord, "distinct"}}, then...)
		}
	}
	if !unconditional(a.of) {
		return aggregate{}, false
	}
	// Ones that are summed are counted
	if one := len(a.of) == 1 && a.of[0] == (sqlToken{tokNumber, "1"}); one || name == "count" && len(a.of) == 1 && (a.of[0].is("*") || a.of[0].kind == tokNumber || a.of[0].kind == tokString) {
		if name == "sum" {
			a.name = "count"
		}
		a.of = nil
	}
	return a, true
}

// readCase reads a CASE with one WHEN, or an IF, into its condition, what it gives when that holds and what it gives otherwise.
func readCase(tokens []sqlToken) (when, then, other []sqlToken, ok bool) {
	n := len(tokens)
	if n > 3 && tokens[0].is("if", "iif") && tokens[1].is("(") && closing(tokens, 1) == n-1 {
		args := splitAt(tokens[2:n-1], ",")
		if len(args) == 2 {
			args = append(args, nil)
		}
		if len(args) != 3 || len(args[0]) == 0 {
			return nil, nil, nil, false
		}
		return args[0], args[1], args[2], true
	}
	if n < 6 || !tokens[0].is("case") || !tokens[1].is("when") || !tokens[n-1].is("end") {
		return nil, nil, nil, false
	}
	tokens = tokens[2 : n-1]
	if slices.ContainsFunc(tokens, func(t sqlToken) bool { return t.is("case", "when") }) {
		return nil, nil, nil, false
	}
	parts := splitAt(tokens, "then")
	if len(parts) != 2 {
		return nil, nil, nil, false
	}
	gives := splitAt(parts[1], "else")
	if len(gives) > 2 {
		return nil, nil, nil, false
	}
	if len(gives) == 2 {
		other = gives[1]
	}
	return parts[0], gives[0], other, true
}

// readShare reads one aggregate over another, as a share of 1 or of 100.
func readShare(tokens []sqlToken) (top, under aggregate, ok bool) {
	tokens = unbracketed(tokens)
	hundreds, tops, unders := 0, 0, 0
	start, by := 0, "*"
	for i := 0; i <= len(tokens); i++ {
		if i < len(tokens) && tokens[i].is("(") {
			i = closing(tokens, i)
			continue
		}
		if i < len(tokens) && !tokens[i].is("*", "/") {
			continue
		}
		factor := unbracketed(tokens[start:i])
		number := len(factor) == 1 && factor[0].kind == tokNumber
		switch a, read := readAggregate(withoutNullIf(factor)); {
		case number && by == "*" && slices.Contains([]string{"100", "100.0", "100.00"}, factor[0].text):
			hundreds++
		case number && by == "*" && slices.Contains([]string{"1", "1.0"}, factor[0].text):
		case read && by == "/":
			under, unders = a, unders+1
		case read:
			top, tops = a, tops+1
		case by == "*" && len(factor) < len(tokens):
			if top, under, ok = readShare(factor); !ok {
				return top, under, false
			}
			tops, unders = tops+1, unders+1
		default:
			return top, under, false
		}
		if i < len(tokens) {
			start, by = i+1, tokens[i].text
		}
	}
	return top, under, tops == 1 && unders == 1 && hundreds < 2
}

// withoutNullIf is what a NULLIF(..., 0) is over, which only keeps a division from failing.
func withoutNullIf(tokens []sqlToken) []sqlToken {
	if len(tokens) > 3 && tokens[0].is("nullif") && tokens[1].is("(") && closing(tokens, 1) == len(tokens)-1 {
		if args := splitAt(tokens[2:len(tokens)-1], ","); len(args) == 2 && isZero(args[1]) {
			return args[0]
		}
	}
	return tokens
}

// figureWords are the sentences on the figures with a condition of their own, each starting with a space.
func (r *reading) figureWords(s *sqlSelect, where *condition, figures []ownFigure) (string, bool) {
	var rows []string
	names := map[string][]string{}
	type said struct{ name, of string }
	var shares []said
	// whole are the shares of every row the select keeps
	whole := map[string]bool{}
	for _, f := range figures {
		if f.rows == nil && f.share == nil {
			continue
		}
		name := "The figure"
		if len(figures) > 1 {
			same := 0
			for _, o := range figures {
				if strings.EqualFold(o.name, f.name) {
					same++
				}
			}
			if f.name == "" || same > 1 {
				return "", false
			}
			name = f.name
			if !plainValue.MatchString(name) {
				name = `"` + catalogueLine(name) + `"`
			}
		}
		if f.rows != nil {
			text, ok := r.rows(s, r.withValues(s, f.rows, where))
			if !ok {
				return "", false
			}
			if names[text] == nil {
				rows = append(rows, text)
			}
			names[text] = append(names[text], name)
		}
		if f.share != nil {
			text, ok := r.rows(s, r.withValues(s, f.share, both(where, f.rows)))
			if !ok {
				return "", false
			}
			if f.of != "" {
				text = strings.Replace(text, "rows", f.of, 1)
			}
			shares, whole[name] = append(shares, said{name, text}), f.rows == nil && f.of == ""
		}
	}
	var text strings.Builder
	for _, of := range rows {
		isFor := " is for "
		if len(names[of]) > 1 {
			isFor = " are for "
		}
		text.WriteString(" " + andList(names[of], "and") + isFor + of + ".")
		shares = slices.DeleteFunc(shares, func(x said) bool {
			theirs := x.of == of && whole[x.name]
			if theirs {
				text.WriteString(" " + x.name + " is their share.")
			}
			return theirs
		})
	}
	for _, x := range shares {
		text.WriteString(" " + x.name + " is the share of " + x.of + ".")
	}
	return text.String(), true
}

// dropsBlanks reports whether a test, one of those every row a filter keeps has passed, drops rows with no value in its column that the filter's other tests would keep.
func (r *reading) dropsBlanks(s *sqlSelect, t columnTest, in *condition) bool {
	if _, _, lost := r.losesBlanks(s, t, in.always()); lost {
		return true
	}
	table, _, ok := r.column(s, t.column)
	return ok && table.optional && t.leavesOut() && !slices.ContainsFunc(in.always(), func(o columnTest) bool { return o.op == "not null" && o.column == t.column })
}

// oneName reports whether each column the conditions are on has a name of its own, as the sentences do not say which table a column is of.
func (r *reading) oneName(s *sqlSelect, where *condition, figures []ownFigure) bool {
	tests := where.all()
	for _, f := range figures {
		tests = append(append(tests, f.rows.all()...), f.share.all()...)
	}
	of := map[string]string{}
	for _, t := range tests {
		alias := strings.ToLower(t.column.table)
		if table, _, ok := r.column(s, t.column); ok {
			if table.matchedOn != "" && (t.op == "null" || t.op == "not null") {
				// Said as a match in the table, by its name
				continue
			}
			alias = strings.ToLower(table.alias)
		}
		name := strings.ToLower(t.column.name)
		if known, ok := of[name]; ok && known != alias {
			return false
		}
		of[name] = alias
	}
	return true
}

// withValues adds to a figure's filter that a column has a value, where the filter leaves some values out and loses the rows with none with them, unless another filter lost those before.
func (r *reading) withValues(s *sqlSelect, c, before *condition) *condition {
	for _, t := range c.always() {
		if r.dropsBlanks(s, t, both(before, c)) && t.op != "false" && !slices.ContainsFunc(before.always(), func(o columnTest) bool { return o.leavesOut() && o.column == t.column }) {
			c = both(c, &condition{op: "test", test: columnTest{column: t.column, op: "not null"}})
		}
	}
	return c
}
