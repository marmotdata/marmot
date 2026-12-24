package sqlwitness

import (
	"slices"
	"strings"
)

// tie is what holds two relations of FROM together.
type tie struct {
	a, b *relation
	// pairs are the columns put equal, by the tables they are of.
	pairs map[[2]*relation]*pairs
	more  bool
}

type pairs struct {
	a, b      *table
	columns   [][2]string
	converted bool
}

type told struct {
	Condition
	at *relation
	// inJoin is set in an outer join, which keeps the rows without a match.
	inJoin bool
}

// selectionReader reads what one SELECT says.
type selectionReader struct {
	*reader
	s    *selection
	ties map[[2]*relation]*tie
	// order keeps the ties in the order they were found, as a map does not.
	order []*tie
	// held are the conditions told, with the relation each is of.
	held []told
	days map[string]Day
	// gone are relations that the statement wants no row of, as in LEFT JOIN … WHERE id IS NULL.
	gone map[*relation]bool
	// more is set when the rows are narrowed in a way that is not told.
	more bool
	// apart is set in a query that rows must not be in, whose conditions say what the table's rows are not.
	apart bool
	// rows is what its figures are made of, once one asked.
	rows *basis
}

func (r *reader) readQuery(q *query, apart bool) {
	for _, c := range q.ctes {
		r.readQuery(c.query, apart)
	}
	for _, s := range q.arms {
		r.readSelection(s, apart, "")
	}
}

func (r *reader) readSelection(s *selection, apart bool, name string) {
	r.step()
	for _, rel := range s.relations {
		// One that WITH gave was read there
		if rel.query != nil && len(rel.path) == 0 {
			r.readQuery(rel.query, apart)
		}
	}
	sr := r.look(s, apart)
	for _, t := range sr.order {
		sr.say(t)
	}
	if !apart {
		for _, c := range sr.held {
			if !sr.gone[c.at] {
				r.conditions[c.text] = c.Condition
			}
		}
	}
	for k, d := range sr.days {
		r.days[k] = d
	}
	for _, d := range sr.grouped() {
		r.days[d.text] = d
	}
	if !apart {
		for _, it := range s.items {
			if it.star {
				continue
			}
			called := it.written
			if len(s.items) == 1 && called == "" {
				called = name
			}
			if f, ok := sr.figure(it.e, called); ok {
				r.figures[f.text] = f
			}
		}
	}
	// The queries inside expressions. A query for one number takes its name from the column it fills
	for _, it := range s.items {
		if !it.star && it.e.kind == queryExpr {
			for _, inner := range it.e.query.arms {
				r.readInner(it.e.query, inner, apart, it.written)
			}
		} else if !it.star {
			r.readInside(it.e, apart)
		}
	}
	for _, e := range s.expressions()[len(s.items)-stars(s):] {
		r.readInside(e, apart)
	}
}

func stars(s *selection) int {
	n := 0
	for _, it := range s.items {
		if it.star {
			n++
		}
	}
	return n
}

func (r *reader) readInner(q *query, s *selection, apart bool, name string) {
	for _, c := range q.ctes {
		r.readQuery(c.query, apart)
	}
	if len(q.arms) > 1 {
		name = ""
	}
	r.readSelection(s, apart, name)
}

// readInside reads the queries in an expression. Under a NOT their conditions are of rows that are not wanted.
func (r *reader) readInside(e *expr, apart bool) {
	if e == nil {
		return
	}
	r.step()
	if e.kind == notExpr || e.kind == inExpr && e.negated || e.kind == binaryExpr && e.text == "<>" {
		apart = true
	}
	if e.query != nil {
		r.readQuery(e.query, apart)
	}
	for _, a := range slices.Concat(e.args, e.within, []*expr{e.operand, e.otherwise, e.filter}) {
		r.readInside(a, apart)
	}
}

// look goes through all that the rows of a SELECT must meet.
func (r *reader) look(s *selection, apart bool) *selectionReader {
	sr := &selectionReader{reader: r, s: s, ties: map[[2]*relation]*tie{}, days: map[string]Day{}, gone: map[*relation]bool{}, apart: apart}
	for _, o := range s.ons {
		sr.more = sr.more || o.natural
		for _, name := range o.using {
			sr.using(o, name)
		}
		for _, e := range conjuncts(o.e) {
			sr.meet(e, o)
		}
	}
	for _, e := range conjuncts(s.where) {
		sr.meet(e, nil)
	}
	if s.having != nil || s.qualify != nil {
		sr.more = true
	}
	return sr
}

func conjuncts(e *expr) []*expr {
	if e == nil {
		return nil
	}
	if e.kind != andExpr {
		return []*expr{e}
	}
	var out []*expr
	for _, a := range e.args {
		out = append(out, conjuncts(a)...)
	}
	return out
}

func (r *selectionReader) tie(a, b *relation) (t *tie, turned bool) {
	if t := r.ties[[2]*relation{a, b}]; t != nil {
		return t, false
	}
	if t := r.ties[[2]*relation{b, a}]; t != nil {
		return t, true
	}
	t = &tie{a: a, b: b, pairs: map[[2]*relation]*pairs{}}
	r.ties[[2]*relation{a, b}] = t
	r.order = append(r.order, t)
	return t, false
}

// pair notes that two columns are put equal.
func (r *selectionReader) pair(a, b hit, converted bool) {
	t, turned := r.tie(a.at, b.at)
	if turned {
		a, b = b, a
	}
	key := [2]*relation{a.base, b.base}
	p := t.pairs[key]
	if p == nil {
		p = &pairs{a: a.base.table, b: b.base.table}
		t.pairs[key] = p
	}
	p.columns = append(p.columns, [2]string{a.column.Name, b.column.Name})
	p.converted = p.converted || converted
}

func (r *selectionReader) using(o *on, name string) {
	side := func(rels []*relation) (hit, bool) {
		var hits []hit
		for _, rel := range rels {
			h := r.find(rel, name)
			if h.state == unknown {
				return h, false
			}
			if h.state == found {
				hits = append(hits, h)
			}
		}
		if len(hits) == 0 || len(hits) > 1 && !r.s.merges(name) {
			return hit{}, false
		}
		return hits[0], true
	}
	a, known := side(o.left)
	b, also := side(o.right)
	switch {
	case known && also && a.column != nil && b.column != nil:
		r.pair(a, b, false)
	default:
		r.more = true
		for _, left := range o.left {
			for _, right := range o.right {
				t, _ := r.tie(left, right)
				t.more = true
			}
		}
	}
}

// say tells what one tie says.
func (r *selectionReader) say(t *tie) {
	for _, p := range t.pairs {
		a, b, columns := p.a, p.b, slices.Clone(p.columns)
		if a == b {
			// The same column of two rows of a table says nothing, and which row comes first neither
			if !slices.ContainsFunc(columns, func(c [2]string) bool { return c[0] != c[1] }) {
				continue
			}
			i := slices.IndexFunc(columns, func(c [2]string) bool { return c[0] != c[1] })
			if columns[i][0] > columns[i][1] {
				for i := range columns {
					columns[i][0], columns[i][1] = columns[i][1], columns[i][0]
				}
			}
		} else if a.said > b.said {
			a, b = b, a
			for i := range columns {
				columns[i][0], columns[i][1] = columns[i][1], columns[i][0]
			}
		}
		j := newJoin(a, b, columns, p.converted, t.more || len(t.pairs) > 1)
		r.joins[j.String()] = j
	}
}

// side is a column that stands alone on one side of a comparison, or is changed there in a way that leaves it the same thing.
func (r *selectionReader) side(e *expr) (h hit, converted bool) {
	for {
		switch {
		case e.kind == castExpr:
			e, converted = e.args[0], true
			continue
		case e.kind == callExpr && len(e.args) == 1 && sameThing[e.text] && !e.window:
			e, converted = e.args[0], true
			continue
		case e.kind == callExpr && e.text == "date_trunc" && len(e.args) == 2:
			unit, of := e.args[0], e.args[1]
			if unit.kind == columnExpr || unit.kind == castExpr {
				unit, of = of, unit
			}
			if strings.EqualFold(unit.text, "day") {
				e, converted = of, true
				continue
			}
		case e.kind == columnExpr:
			h := r.resolve(r.s, e.path)
			if h.state == found && h.e != nil {
				if inner := h.e; !aggregated(inner) && !windowed(inner) {
					deeper := &selectionReader{reader: r.reader, s: h.of}
					r.step()
					if under, c := deeper.side(inner); under.state == found && under.column != nil && !under.above {
						under.at, under.nullable = h.at, under.nullable || h.nullable
						under.above = h.above
						return under, converted || c
					}
				}
				return hit{state: unknown, at: h.at}, false
			}
			return h, converted
		}
		return hit{state: unknown}, false
	}
}

var sameThing = wordSet(`lower upper trim ltrim rtrim btrim date to_date to_char str toString todate`)

// mentioned are the relations an expression speaks of.
func (r *selectionReader) mentioned(e *expr) []*relation {
	var out []*relation
	add := func(rel *relation) {
		if rel != nil && !slices.Contains(out, rel) {
			out = append(out, rel)
		}
	}
	e.each(func(e *expr) {
		if e.kind != columnExpr {
			return
		}
		if len(e.path) > 1 {
			rel, _, _ := r.s.owner(e.path)
			add(rel)
			return
		}
		add(r.resolve(r.s, e.path).at)
	})
	return out
}

// untold notes a condition that is not told, which may tie relations all the same.
func (r *selectionReader) untold(e *expr) {
	r.more = true
	rels := r.mentioned(e)
	for i, a := range rels {
		for _, b := range rels[i+1:] {
			t, _ := r.tie(a, b)
			t.more = true
		}
	}
}

// meet reads one condition that all rows meet, of a join when o is given.
func (r *selectionReader) meet(e *expr, o *on) {
	r.step()
	switch {
	case constant(e) && e.kind != paramExpr && !hasParam(e):
		return
	case e.kind == binaryExpr && (e.text == "=" || e.text == "<=>"):
		if e.args[0].kind == tupleExpr && e.args[1].kind == tupleExpr && len(e.args[0].args) == len(e.args[1].args) {
			for i, a := range e.args[0].args {
				r.meet(&expr{kind: binaryExpr, text: "=", args: []*expr{a, e.args[1].args[i]}}, o)
			}
			return
		}
		a, turned := r.side(e.args[0])
		b, also := r.side(e.args[1])
		if a.column != nil && b.column != nil && a.at != b.at {
			r.pair(a, b, turned || also)
			return
		}
	case e.kind == inExpr && e.query != nil:
		r.among(e)
		r.more = true
		return
	case e.kind == existsExpr, e.kind == notExpr && e.args[0].kind == existsExpr:
		r.more = true
		return
	}
	if r.day(e) {
		return
	}
	if c, h, ok := r.condition(e); ok && !h.above && r.keeps(c, h, o) {
		return
	}
	r.untold(e)
}

// among reads a column that must be, or must not be, in what a query gives.
func (r *selectionReader) among(e *expr) {
	left := []*expr{e.args[0]}
	if left[0].kind == tupleExpr {
		left = left[0].args
	}
	if len(e.query.arms) != 1 || len(e.query.arms[0].items) != len(left) {
		return
	}
	inside := &relation{query: e.query}
	arm := &selectionReader{reader: r.reader, s: e.query.arms[0]}
	whole := true
	for i, it := range e.query.arms[0].items {
		if it.star {
			return
		}
		a, turned := r.side(left[i])
		b, also := arm.side(it.e)
		if a.column == nil || b.column == nil || b.above {
			whole = false
			continue
		}
		b.at = inside
		r.pair(a, b, turned || also)
	}
	if t := r.ties[[2]*relation{r.first(left), inside}]; t != nil {
		t.more = t.more || !whole
	}
}

func (r *selectionReader) first(es []*expr) *relation {
	for _, e := range es {
		if h, _ := r.side(e); h.at != nil {
			return h.at
		}
	}
	return nil
}

// keeps notes a condition and reports whether that tells all the condition does to the rows.
func (r *selectionReader) keeps(c Condition, h hit, o *on) bool {
	if o != nil && o.outer {
		// The other side of an outer join keeps its rows whatever the condition says
		if slices.Contains(o.optional, h.at) && !o.both {
			r.held = append(r.held, told{c, h.at, true})
		}
		return false
	}
	if h.nullable {
		switch c.Op {
		case "IS NULL":
			if !h.at.nullable {
				return false
			}
			if !removal(c.Column) {
				r.gone[h.at] = true
				return false
			}
		case "IS NOT NULL", "IS NOT TRUE", "IS NOT FALSE":
			return false
		}
	}
	r.held = append(r.held, told{c, h.at, false})
	return true
}

// removal reports whether a column by its name says that a row was taken away, so that no value in it means the row is there.
func removal(column string) bool {
	column = strings.ToLower(column)
	return strings.Contains(column, "deleted") || strings.Contains(column, "removed") || strings.Contains(column, "archived")
}

// constant reports whether an expression reads no column and no query.
func constant(e *expr) bool {
	yes := true
	e.each(func(e *expr) { yes = yes && e.kind != columnExpr && e.kind != starExpr && e.query == nil })
	return yes
}

func hasParam(e *expr) bool {
	yes := false
	e.each(func(e *expr) { yes = yes || e.kind == paramExpr })
	return yes
}
