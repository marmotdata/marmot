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
	isSwitch    = regexp.MustCompile(`(?i)^(?:is|has)_|^(?:is|has)[A-Z]`)
	yesNoType   = regexp.MustCompile(`(?i)^(?:bool|boolean|bit|bit\(1\)|tinyint\(1\))$`)
)

const maxValue = 40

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
				inner.at, inner.nullable, inner.above = h.at, inner.nullable || h.nullable, h.above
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
	r.held = append(r.held, told{at: h.at, period: true, day: h.day()})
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
