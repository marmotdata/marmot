package sqlwitness

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// plainValue is text that reads as a label, and longNumber digits enough for a phone or an account, as tablefacts has them.
var (
	plainValue  = regexp.MustCompile(`^[\pL\pN][\pL\pN\pM _./&+:#%()-]*$`)
	longNumber  = regexp.MustCompile(`(?:[0-9][^0-9]*){7}`)
	plainNumber = regexp.MustCompile(`^-?\d{1,6}(?:\.\d{0,6})?$`)
	plainName   = regexp.MustCompile(`^[\pL_][\pL\pN\pM_ %().:/$&+#-]*$`)
	plainSpan   = regexp.MustCompile(`^\d{1,4}(?: [a-z]+)*$`)
	isSwitch    = regexp.MustCompile(`(?i)^(?:is|has)_|^(?:is|has)[A-Z]`)
	yesNoType   = regexp.MustCompile(`(?i)^(?:bool|boolean|bit|bit\(1\)|tinyint\(1\))$`)
)

const (
	maxValue = 40
	maxName  = 60
	// maxTold is the most conditions told of one figure.
	maxTold = 10
)

func (c *Column) yesNo() bool { return yesNoType.MatchString(c.Type) || isSwitch.MatchString(c.Name) }

// kept is a value as SQL writes it, or false when it may not be kept beside the column. Nought says nothing of anybody, and yes and no are all that a switch holds.
func (c *Column) kept(e *expr) (string, bool) {
	if c.Held {
		return "", false
	}
	switch e.kind {
	case wordExpr:
		return strings.ToLower(e.text), e.text != "NULL" && (c.yesNo() || c.Type == "")
	case numberExpr:
		return e.text, e.text == "0" || e.text == "1" && c.yesNo() || c.Values && plainNumber.MatchString(e.text)
	case stringExpr:
		if !c.Values || utf8.RuneCountInString(e.text) > maxValue || !plainValue.MatchString(e.text) || longNumber.MatchString(e.text) {
			return "", false
		}
		return "'" + e.text + "'", true
	case castExpr:
		// A cast to a size may cut the value short
		if strings.Contains(e.text, "(") {
			return "", false
		}
		return c.kept(e.args[0])
	default:
		return "", false
	}
}

var flipped = map[string]string{"=": "=", "<>": "<>", "<": ">", "<=": ">=", ">": "<", ">=": "<="}

// round reports whether a number has at most three digits that count, as 100, 3600, 1.25 and 0.001 have and a number of somebody seldom.
func round(text string) bool {
	return plainNumber.MatchString(text) && len(strings.Trim(strings.NewReplacer("-", "", ".", "").Replace(strings.TrimRight(text, "0")), "0")) <= 3
}

func isLiteral(e *expr) bool {
	return e.kind == stringExpr || e.kind == numberExpr || e.kind == wordExpr || e.kind == castExpr && isLiteral(e.args[0])
}

// condition reads a condition on one column, with the column. It is none when a value in it may not be kept.
func (r *selectionReader) condition(e *expr) (Condition, hit, bool) {
	var on *expr
	var op string
	var values []*expr
	switch {
	case e.kind == columnExpr:
		on, op, values = e, "=", []*expr{{kind: wordExpr, text: "TRUE"}}
	case e.kind == notExpr && e.args[0].kind == columnExpr:
		on, op, values = e.args[0], "=", []*expr{{kind: wordExpr, text: "FALSE"}}
	case e.kind == isExpr && e.text != "UNKNOWN":
		on, op = e.args[0], "IS "+e.text
		if e.negated {
			op = "IS NOT " + e.text
		}
	case e.kind == inExpr && e.query == nil:
		on, op, values = e.args[0], "IN", e.args[1:]
		if e.negated {
			op = "NOT IN"
		}
	case e.kind == binaryExpr && flipped[e.text] != "":
		on, op, values = e.args[0], e.text, e.args[1:]
		if isLiteral(on) {
			on, op, values = e.args[1], flipped[op], e.args[:1]
		}
	case e.kind == orExpr:
		// a = 1 OR a = 2 is a list
		for _, a := range e.args {
			c, same := a, false
			if c.kind == binaryExpr && c.text == "=" && c.args[0].kind == columnExpr {
				same = on == nil || strings.EqualFold(strings.Join(on.path, "."), strings.Join(c.args[0].path, "."))
			}
			if !same {
				return Condition{}, hit{}, false
			}
			on, values = c.args[0], append(values, c.args[1])
		}
		op = "IN"
	default:
		return Condition{}, hit{}, false
	}
	// Text of any length is what it was, and any other type may change the value
	if on.kind == castExpr && plainText[on.text] && !slices.ContainsFunc(values, func(v *expr) bool {
		return v.kind != stringExpr && (v.kind != castExpr || !plainText[v.text] || v.args[0].kind != stringExpr)
	}) {
		on = on.args[0]
	}
	if on.kind != columnExpr {
		return Condition{}, hit{}, false
	}
	h := r.resolve(r.s, on.path)
	if h.state != found || h.column == nil || len(values) > maxValues {
		return Condition{}, hit{}, false
	}
	c := Condition{Table: h.base.table.ID, Column: h.column.Name, Op: op}
	for _, v := range values {
		text, ok := h.column.kept(v)
		if !ok {
			return Condition{}, hit{}, false
		}
		c.Values = append(c.Values, text)
	}
	slices.Sort(c.Values)
	c.Values = slices.Compact(c.Values)
	if len(c.Values) == 1 && strings.HasSuffix(c.Op, "IN") {
		c.Op = map[string]string{"IN": "=", "NOT IN": "<>"}[c.Op]
	}
	c.text = h.base.table.said + "." + c.Column + " " + c.Op
	switch {
	case strings.HasSuffix(c.Op, "IN"):
		c.text += " (" + strings.Join(c.Values, ", ") + ")"
	case len(c.Values) == 1:
		c.text += " " + c.Values[0]
	}
	return c, h, true
}

var (
	temporal = regexp.MustCompile(`(?i)date|time`)
	dayText  = regexp.MustCompile(`^\d{4}-\d{2}(?:-\d{2})?(?:[ T].*)?$`)
	// dayFunctions make a day or a period of the column they are given.
	dayFunctions = wordSet(`date date_trunc trunc timestamp_trunc datetime_trunc datetrunc year quarter month week day hour dayofweek dayofmonth dayofyear weekofyear yearweek extract date_part datepart datename date_format format_date format_timestamp format_datetime
		to_char to_date eomonth last_day strftime time_slice day_name monthname dayname $__timegroup $__timegroupalias timestamp datetime to_timestamp format_date`)
	now = wordSet(`current_date current_timestamp localtimestamp sysdate systimestamp now getdate getutcdate sysdatetime sysutcdatetime curdate utc_date utc_timestamp today to_date to_timestamp date timestamp str_to_date parse_date from_unixtime datefromparts date_from_parts make_date from_iso8601_date date_trunc dateadd date_add date_sub`)
)

// repeating are parts of a date that come again, so that a condition on one keeps to no period.
var repeating = wordSet(`hour minute second dayofweek dayofmonth dayofyear weekday day_name dayname day dow isodow dw doy dy hh mi ss dd d`)

// ofDay reports whether a function takes such a part of a date.
func ofDay(e *expr) bool {
	if slices.Contains([]string{"extract", "date_part", "datepart", "datename"}, e.text) && len(e.args) > 0 {
		return repeating[strings.ToLower(e.args[0].text)]
	}
	return repeating[e.text]
}

// dated is the column of days under the functions that make a period of it.
func (r *selectionReader) dated(e *expr) (h hit, changed, ok bool) {
	for depth := 0; depth < maxDepth; depth++ {
		switch {
		case e.kind == castExpr && strings.HasPrefix(e.text, "time") && !strings.HasPrefix(e.text, "timestamp") && e.text != "time zone":
			return hit{}, false, false
		case e.kind == callExpr && ofDay(e):
			return hit{}, false, false
		case e.kind == castExpr:
			changed = changed || strings.Contains(e.text, "date") || strings.Contains(e.text, "time")
			e = e.args[0]
			continue
		case e.kind == callExpr && dayFunctions[e.text] && !e.window:
			var of *expr
			for _, a := range e.args {
				if !constant(a) {
					if of != nil {
						return hit{}, false, false
					}
					of = a
				}
			}
			if of == nil {
				return hit{}, false, false
			}
			e, changed = of, true
			continue
		case e.kind == columnExpr:
			h = r.resolve(r.s, e.path)
			if h.state == found && h.column == nil {
				under := &selectionReader{reader: r.reader, s: h.of}
				r.step()
				if aggregated(h.e) || windowed(h.e) {
					return hit{}, false, false
				}
				inner, c, ok := under.dated(h.e)
				inner.at, inner.nullable, inner.above, inner.plain = h.at, inner.nullable || h.nullable, h.above, inner.plain && h.plain
				return inner, changed || c, ok
			}
			return h, changed, h.state == found && !h.column.Held && (temporal.MatchString(h.column.Type) || h.column.Type == "" && changed)
		}
		break
	}
	return hit{}, false, false
}

func (h hit) day() Day {
	t := h.base.table
	return Day{Table: t.ID, Column: h.column.Name, text: t.said + "." + h.column.Name}
}

// day reads a condition that keeps a column of days to some period.
func (r *selectionReader) day(e *expr, o *on) bool {
	var on *expr
	var against []*expr
	switch {
	case e.kind == binaryExpr && flipped[e.text] != "" && e.text != "<>":
		on, against = e.args[0], e.args[1:]
		if constant(on) {
			on, against = e.args[1], e.args[:1]
		}
	case e.kind == betweenExpr && !e.negated:
		on, against = e.args[0], e.args[1:]
	case e.kind == callExpr && (e.text == "$__timefilter" || e.text == "$__unixepochfilter") && len(e.args) == 1:
		on = e.args[0]
	default:
		return false
	}
	h, _, ok := r.dated(on)
	if !ok && on.kind == columnExpr && slices.ContainsFunc(against, looksDated) {
		h = r.resolve(r.s, on.path)
		ok = h.state == found && h.column != nil && h.column.Type == "" && !h.column.Held
	}
	if !ok || slices.ContainsFunc(against, func(a *expr) bool { return !constant(a) }) || h.above || h.chosen {
		return false
	}
	inJoin := o != nil && (o.outer || h.at.nullable)
	if inJoin && !r.binds(h, o) {
		return false
	}
	r.held = append(r.held, told{at: h.at, period: true, day: h.day(), inJoin: inJoin})
	r.more = r.more || inJoin
	return true
}

func looksDated(e *expr) bool {
	yes := false
	e.each(func(e *expr) {
		yes = yes || e.kind == dateExpr || e.kind == callExpr && now[e.text] || e.kind == stringExpr && dayText.MatchString(e.text)
	})
	return yes
}

// grouped are the columns of days that a SELECT puts its rows together by.
func (r *selectionReader) grouped() []Day {
	by := r.s.group
	if r.s.groupAll {
		for _, it := range r.s.items {
			if !it.star && !aggregated(it.e) {
				by = append(by, it.e)
			}
		}
	}
	var out []Day
	for _, e := range by {
		if n, err := strconv.Atoi(e.text); e.kind == numberExpr && err == nil {
			if n < 1 || n > len(r.s.items) || slices.ContainsFunc(r.s.items[:n], func(it item) bool { return it.star }) {
				continue
			}
			e = r.s.items[n-1].e
		} else if e.kind == columnExpr && len(e.path) == 1 && r.resolve(r.s, e.path).state == absent {
			i := slices.IndexFunc(r.s.items, func(it item) bool { return it.given && it.name == strings.ToLower(e.path[0]) })
			if i < 0 {
				continue
			}
			e = r.s.items[i].e
		}
		if e.kind == columnExpr && len(e.path) == 1 {
			// GROUP BY day, where day is a name given to a function of a column that is called day as well
			if i := slices.IndexFunc(r.s.items, func(it item) bool {
				return it.given && it.name == strings.ToLower(e.path[0]) && it.e.kind != columnExpr
			}); i >= 0 {
				e = r.s.items[i].e
			}
		}
		h, changed, ok := r.dated(e)
		if ok && !h.above && (changed || strings.EqualFold(h.column.Type, "date")) {
			out = append(out, h.day())
		}
	}
	return out
}

// figure reads how a column of a result is worked out from many rows.
func (r *selectionReader) figure(e *expr, name string) (Figure, bool) {
	counts, others, rows := false, false, false
	e.each(func(e *expr) {
		if e.kind != callExpr || e.window {
			return
		}
		counts = counts || figures[e.text]
		others = others || gathered[e.text]
		if e.text == "count" || e.text == "count_big" {
			rows = rows || len(e.args) == 0 || len(e.args) == 1 && constant(e.args[0]) || e.args[0].kind == starExpr
		}
	})
	if !counts || others || windowed(e) || name == "" || utf8.RuneCountInString(name) > maxName || !plainName.MatchString(name) || longNumber.MatchString(name) {
		return Figure{}, false
	}
	f := Figure{Name: name}
	basis := r.basis()
	// Of a table read twice the two roles would go by one name
	if basis.twice || rows && (basis.cut || basis.strange || len(basis.tables) == 0) {
		return f, false
	}
	w := &writer{r: r}
	w.expr(e, 0)
	if w.failed || !rows && !w.column {
		return f, false
	}
	f.Expression = w.b.String()
	f.Tables = basis.tables
	f.More = basis.more || basis.cut || basis.strange
	f.Where, f.Periods = basis.conditions, basis.periods
	f.text = name + " = " + f.Expression + basis.text
	if f.More {
		f.text += " and more"
	}
	return f, true
}

// basis is the rows a figure is made of.
type basis struct {
	tables, said []string
	where        map[string]Condition
	days         map[string]Day
	// more is set for a condition that is not told, cut for a query in FROM that gives other rows than its tables have and strange for a relation the catalogue does not know.
	more, cut, strange bool
	// conditions, periods and text are the same for all figures of a selection.
	conditions []Condition
	periods    []Day
	text       string
	// twice is set when a table is read in two roles.
	twice bool
}

func (r *selectionReader) basis() basis {
	if r.rows == nil {
		// What a query that reads itself finds of itself
		r.rows = &basis{cut: true}
		b := r.gather()
		r.rows = &b
	}
	return *r.rows
}

func (r *selectionReader) gather() basis {
	b := basis{where: map[string]Condition{}, days: map[string]Day{}, more: r.more}
	for _, c := range r.held {
		// One of an outer join is in more already, and leaves the rows
		switch {
		case r.gone[c.at] || c.inJoin:
			b.more = true
		case c.period:
			b.days[c.day.text] = c.day
		default:
			b.where[c.text] = c.Condition
		}
	}
	for _, rel := range r.s.relations {
		r.step()
		switch {
		case rel.table != nil:
			b.more = b.more || rel.part
			b.tables, b.said = append(b.tables, rel.table.ID), append(b.said, rel.table.said)
		case rel.query != nil && len(rel.query.arms) == 1 && !rel.query.limited && rel.query.arms[0].plain():
			inner := r.look(rel.query.arms[0]).basis()
			b.tables, b.said = append(b.tables, inner.tables...), append(b.said, inner.said...)
			b.twice = b.twice || inner.twice
			b.more, b.cut, b.strange = b.more || inner.more, b.cut || inner.cut, b.strange || inner.strange
			if rel.nullable && len(inner.where)+len(inner.days) > 0 {
				b.more = true
				continue
			}
			for k, c := range inner.where {
				b.where[k] = c
			}
			for k, d := range inner.days {
				b.days[k] = d
			}
		case rel.query != nil:
			b.cut = true
		default:
			b.strange = true
		}
	}
	slices.Sort(b.tables)
	all := len(b.tables)
	b.tables = slices.Compact(b.tables)
	b.twice = b.twice || len(b.tables) < all
	slices.Sort(b.said)
	b.said = slices.Compact(b.said)
	b.finish()
	return b
}

// finish puts what was gathered in order. Of more than maxTold conditions the rest goes untold.
func (b *basis) finish() {
	b.text = " over " + strings.Join(b.said, ", ")
	where, periods := sortedKeys(b.where), sortedKeys(b.days)
	if len(where) > maxTold {
		where, b.more = where[:maxTold], true
	}
	for _, k := range where {
		b.conditions = append(b.conditions, b.where[k])
	}
	for _, k := range periods {
		b.periods = append(b.periods, b.days[k])
	}
	if len(where) > 0 {
		b.text += " where " + strings.Join(where, " and ")
	}
	if len(periods) > 0 {
		b.text += " in a period of " + strings.Join(periods, ", ")
	}
}

// writer writes an expression with the tables' own names. It fails on what cannot be said, on a value that may not be kept and past maxSaid.
type writer struct {
	r      *selectionReader
	b      strings.Builder
	failed bool
	column bool
	depth  int
}

// numbers says which numbers may stand in a place. One beside a column can be a value of it, whatever stands between them.
type numbers int

const (
	noughtOnly numbers = iota
	unitsOnly
	// anyFactor lets through what something is multiplied or divided by, or rounded to.
	anyFactor
)

// part writes one part of an expression, which may be a number.
func (w *writer) part(e *expr, above int, which numbers) {
	if e.kind != numberExpr {
		w.expr(e, above)
		return
	}
	ok := e.text == "0"
	switch which {
	case unitsOnly:
		ok = ok || e.text == "1" || e.text == "-1"
	case anyFactor:
		ok = round(e.text)
	}
	w.failed = w.failed || !ok
	w.write(e.text)
}

// roundings are functions whose numbers say how a figure is worked out.
var roundings = wordSet(`round trunc truncate power pow percentile_cont percentile_disc`)

func (w *writer) write(s string) {
	w.b.WriteString(s)
	if w.b.Len() > maxSaid {
		w.failed = true
	}
}

var plainType = regexp.MustCompile(`^[a-z0-9_]+(?: varying| precision| unsigned| signed| integer)?(?:\(\d{1,4}(?:,\d{1,4})?\))?(?: with(?:out)? time zone| with local time zone)?$`)

var functionName = regexp.MustCompile(`^[a-z_][a-z0-9_.]{0,40}$`)

// binds is how much an operator binds, as SQL has it.
func binds(e *expr) int {
	switch e.kind {
	case orExpr:
		return 1
	case andExpr:
		return 2
	case notExpr:
		return 3
	case isExpr, inExpr, betweenExpr:
		return 4
	case binaryExpr:
		switch {
		case compares[e.text]:
			return 4
		case e.text == "+" || e.text == "-":
			return 6
		case e.text == "*" || e.text == "/" || e.text == "%":
			return 7
		}
		return 5
	default:
		return 9
	}
}

func (w *writer) expr(e *expr, above int) {
	if w.depth++; w.depth > maxDepth {
		w.failed = true
	}
	defer func() { w.depth-- }()
	w.r.step()
	if w.failed {
		return
	}
	own := binds(e)
	if own < above {
		w.write("(")
		defer w.write(")")
	}
	switch e.kind {
	case columnExpr:
		w.named(e, above)
	case starExpr:
		w.write("*")
	case numberExpr:
		w.part(e, above, unitsOnly)
	case wordExpr:
		w.write(e.text)
	case unitExpr:
		w.write(e.text)
	case spanExpr:
		w.failed = w.failed || len(e.args) > 0 || !plainSpan.MatchString(e.text)
		w.write("INTERVAL '" + e.text + "'")
	case castExpr:
		w.write("CAST(")
		w.expr(e.args[0], 0)
		w.write(" AS " + e.text + ")")
		base, _, _ := strings.Cut(e.text, "(")
		base, _, _ = strings.Cut(base, " with")
		w.failed = w.failed || !knownTypes[strings.TrimSuffix(strings.Fields(base + " x")[0], "[]")] || !plainType.MatchString(e.text)
	case unaryExpr:
		w.failed = w.failed || e.args[0].kind == unaryExpr
		w.write(e.text)
		w.expr(e.args[0], 8)
	case callExpr:
		w.call(e)
	case andExpr, orExpr:
		word := map[exprKind]string{andExpr: " AND ", orExpr: " OR "}[e.kind]
		for i, a := range e.args {
			if i > 0 {
				w.write(word)
			}
			w.expr(a, own+1)
		}
	case notExpr:
		w.write("NOT ")
		w.expr(e.args[0], own+1)
	case binaryExpr:
		switch {
		case compares[e.text]:
			w.compared(e.args[0], strings.ToUpper(e.text), e.args[1:])
		case strings.Contains("+-*/%", e.text):
			which := unitsOnly
			if own == 7 && e.text != "%" && !constant(e) {
				which = anyFactor
			}
			w.part(e.args[0], own, which)
			w.write(" " + e.text + " ")
			w.part(e.args[1], own+1, which)
		default:
			w.failed = true
		}
	case inExpr:
		op := "IN"
		if e.negated {
			op = "NOT IN"
		}
		if e.query != nil {
			w.failed = true
			return
		}
		w.compared(e.args[0], op, e.args[1:])
	case isExpr:
		w.expr(e.args[0], 5)
		w.write(" IS ")
		if e.negated {
			w.write("NOT ")
		}
		w.write(e.text)
	case caseExpr:
		w.cases(e)
	default:
		w.failed = true
	}
}

// named writes a column, or what it is worked out from.
func (w *writer) named(e *expr, above int) {
	h := w.r.resolve(w.r.s, e.path)
	if h.state != found || !h.plain || h.above {
		w.failed = true
		return
	}
	if h.column != nil {
		w.column = true
		w.write(h.base.table.said + "." + h.column.Name)
		return
	}
	if aggregated(h.e) || windowed(h.e) {
		w.failed = true
		return
	}
	outer := w.r
	w.r = &selectionReader{reader: outer.reader, s: h.of}
	w.expr(h.e, above)
	w.r = outer
}

func (w *writer) call(e *expr) {
	if !functionName.MatchString(e.text) || e.window || e.query != nil {
		w.failed = true
		return
	}
	w.write(strings.ToUpper(e.text))
	if noBrackets[e.text] && len(e.args) == 0 {
		return
	}
	w.write("(")
	if e.distinct {
		w.write("DISTINCT ")
	}
	for i, a := range e.args {
		switch {
		case i > 0 && e.text == "extract":
			w.write(" FROM ")
		case i > 0:
			w.write(", ")
		}
		if a.kind == starExpr && len(a.path) > 0 {
			// It leaves out the rows an outer join left empty, which * does not say
			w.failed = true
		}
		if a.kind == stringExpr && unitFunctions[e.text] && units[strings.ToLower(a.text)] {
			w.write("'" + strings.ToLower(a.text) + "'")
			continue
		}
		which := noughtOnly
		switch {
		case roundings[e.text] && !constant(e), len(e.within) > 0, constant(e) && unitFunctions[e.text]:
			which = anyFactor
		case constant(e), i > 0 && (e.text == "if" || e.text == "iff" || e.text == "iif"):
			which = unitsOnly
		}
		w.part(a, 0, which)
	}
	w.write(")")
	if len(e.within) > 0 {
		w.write(" WITHIN GROUP (ORDER BY ")
		for i, by := range e.within {
			if i > 0 {
				w.write(", ")
			}
			w.expr(by, 0)
			if by.descending {
				w.write(" DESC")
			}
		}
		w.write(")")
	}
	if e.filter != nil {
		w.write(" FILTER (WHERE ")
		w.expr(e.filter, 0)
		w.write(")")
	}
}

// compared writes a comparison. A value is written only beside a column that may show it, or when it is nought.
func (w *writer) compared(on *expr, op string, values []*expr) {
	if isLiteral(on) && len(values) == 1 && flipped[op] != "" {
		on, op, values = values[0], flipped[op], []*expr{on}
	}
	var column *Column
	if under := on; under.kind == columnExpr {
		column = w.r.resolve(w.r.s, under.path).column
	}
	w.expr(on, 5)
	w.write(" " + op + " ")
	list := strings.HasSuffix(op, "IN")
	if list {
		w.write("(")
	}
	for i, v := range values {
		if i > 0 {
			w.write(", ")
		}
		switch {
		case !isLiteral(v):
			w.expr(v, 5)
		case column != nil:
			text, ok := column.kept(v)
			w.failed = w.failed || !ok
			w.write(text)
		default:
			w.failed = w.failed || v.text != "0"
			w.write("0")
		}
	}
	if list {
		w.write(")")
	}
}

func (w *writer) cases(e *expr) {
	w.write("CASE")
	for i := 0; i < len(e.args); i += 2 {
		w.write(" WHEN ")
		if e.operand != nil {
			// CASE a WHEN 1 is written as CASE WHEN a = 1
			w.compared(e.operand, "=", e.args[i:i+1])
		} else {
			w.expr(e.args[i], 0)
		}
		w.write(" THEN ")
		w.expr(e.args[i+1], 0)
	}
	if e.otherwise != nil {
		w.write(" ELSE ")
		w.expr(e.otherwise, 0)
	}
	w.write(" END")
}
