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
	at     *relation
	period bool
	day    Day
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
	// gone are relations that the statement wants no row of, as in LEFT JOIN … WHERE id IS NULL.
	gone map[*relation]bool
	// more is set when the rows are narrowed in a way that is not told.
	more bool
	// rows is what its figures are made of, once one asked.
	rows *basis
}

// readQuery reads a query and those in it. apart is set for one that rows must not be in, whose conditions say what the table's rows are not.
func (r *reader) readQuery(q *query, apart bool) {
	r.step()
	for _, s := range q.arms {
		r.readSelection(s, apart, "")
	}
	r.readNamed(q, apart)
}

// readNamed reads the queries given by WITH, those last that others may use. One that is only used for the rows it lacks, or not at all, is of rows that are not wanted.
func (r *reader) readNamed(q *query, apart bool) {
	for _, c := range slices.Backward(q.ctes) {
		r.readQuery(c.query, apart || !c.query.wanted)
	}
}

func (r *reader) readSelection(s *selection, apart bool, name string) {
	r.step()
	apart = apart || s.unwanted
	sr := r.look(s)
	for _, rel := range s.relations {
		switch unwanted := apart || sr.gone[rel]; {
		case rel.query == nil:
		case len(rel.path) > 0:
			// One that WITH gave is read there
			rel.query.wanted = rel.query.wanted || !unwanted
		default:
			r.readQuery(rel.query, unwanted)
		}
	}
	for _, t := range sr.order {
		// What a column must be in is narrowed for each row around it, so its own columns are not all that tie the two
		t.more = t.more || s.within && slices.ContainsFunc([]*relation{t.a, t.b}, func(rel *relation) bool { return s.outer != nil && slices.Contains(s.outer.relations, rel) })
		sr.say(t)
	}
	for _, c := range sr.held {
		switch {
		case c.period:
			r.days[c.day.text] = c.day
		case !apart && !sr.gone[c.at] && !sr.contradicted(c):
			r.conditions[c.text] = c.Condition
		}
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
			r.readNamed(it.e.query, apart)
		} else if !it.star {
			r.readInside(it.e, apart)
		}
	}
	for _, e := range s.expressions()[len(s.items)-stars(s):] {
		r.readInside(e, apart)
	}
}

// contradicted reports whether a statement that reads a table twice wants something else of the same column in the other role.
func (r *selectionReader) contradicted(c told) bool {
	return slices.ContainsFunc(r.held, func(o told) bool {
		return !o.period && o.at != c.at && o.Table == c.Table && o.Column == c.Column && o.text != c.text
	})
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
	if e.kind == notExpr || e.kind == inExpr && e.negated || e.kind == binaryExpr && (e.text == "<>" || slices.ContainsFunc(e.args, func(a *expr) bool { return a.kind == wordExpr && a.text == "FALSE" })) {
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
func (r *reader) look(s *selection) *selectionReader {
	if s.looked != nil {
		return s.looked
	}
	sr := &selectionReader{reader: r, s: s, ties: map[[2]*relation]*tie{}, gone: map[*relation]bool{}}
	s.looked = sr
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
	if e.kind == notExpr {
		if turned := turned(e.args[0]); turned != nil {
			return conjuncts(turned)
		}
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

var opposite = map[string]string{"=": "<>", "<>": "=", "<": ">=", ">=": "<", ">": "<=", "<=": ">"}

// turned is the opposite of a condition without a NOT around it, or nil. Both let a row through only when the condition can be answered, so they are the same.
func turned(e *expr) *expr {
	out := *e
	switch {
	case e.kind == notExpr:
		return e.args[0]
	case e.kind == orExpr:
		out.kind, out.args = andExpr, nil
		for _, a := range e.args {
			out.args = append(out.args, &expr{kind: notExpr, args: []*expr{a}})
		}
	case e.kind == binaryExpr && opposite[e.text] != "":
		out.text = opposite[e.text]
	case e.kind == inExpr || e.kind == betweenExpr || e.kind == isExpr:
		out.negated = !e.negated
	default:
		return nil
	}
	return &out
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
func (r *selectionReader) untold(e *expr, o *on) {
	r.more = true
	rels := r.mentioned(e)
	if o != nil && o.outer && len(rels) > 1 {
		// It decides which row of the joined side is taken, whichever tables it speaks of
		for _, rel := range o.right {
			if !slices.Contains(rels, rel) {
				rels = append(rels, rel)
			}
		}
	}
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
	case constant(e):
		// WHERE 1 = 1 is written to add to, and any other may leave no row
		r.more = r.more || !always(e)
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
		if a.column != nil && b.column != nil && a.at != b.at && (o == nil || !o.outer || slices.Contains(o.right, a.at) != slices.Contains(o.right, b.at)) {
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
	if e.kind == isExpr && e.text == "NULL" && !e.negated && e.args[0].kind == columnExpr && o == nil {
		// LEFT JOIN … WHERE id IS NULL looks for rows without a match
		h := r.resolve(r.s, e.args[0].path)
		if h.state == found && !h.above && h.at.nullable && (h.column == nil || !removal(h.column.Name)) {
			r.gone[h.at] = true
			r.untold(e, o)
			return
		}
	}
	if r.day(e, o) {
		return
	}
	if c, h, ok := r.condition(e); ok && !h.above && !h.chosen && r.keeps(c, h, o) {
		return
	}
	r.untold(e, o)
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
	e.query.arms[0].within = true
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
		for _, of := range r.look(e.query.arms[0]).order {
			t.more = t.more || of.a == r.first(left) || of.b == r.first(left)
		}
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
	if o != nil && (o.outer || h.at.nullable) {
		if r.binds(h, o) {
			r.held = append(r.held, told{Condition: c, at: h.at, inJoin: true})
		}
		return false
	}
	if h.nullable {
		switch c.Op {
		case "IS NULL":
			if !h.at.nullable || !removal(c.Column) {
				return false
			}
		case "IS NOT NULL", "IS NOT TRUE", "IS NOT FALSE":
			return false
		}
	}
	r.held = append(r.held, told{Condition: c, at: h.at})
	return true
}

// binds reports whether a condition in ON holds for all rows read of its table: an outer join keeps those of the other side whatever the condition says.
func (r *selectionReader) binds(h hit, o *on) bool {
	return !o.outer || slices.Contains(o.optional, h.at) && !o.both
}

// always reports whether a condition is TRUE or compares a value with itself.
func always(e *expr) bool {
	if e.kind == binaryExpr && e.text == "=" {
		return isLiteral(e.args[0]) && e.args[0].kind == e.args[1].kind && e.args[0].text == e.args[1].text && e.args[0].text != "NULL"
	}
	return e.kind == wordExpr && e.text == "TRUE"
}

// removal reports whether a column by its name says that a row was taken away, so that no value in it means the row is there.
func removal(column string) bool {
	column = strings.ToLower(column)
	return strings.Contains(column, "deleted") || strings.Contains(column, "removed") || strings.Contains(column, "archived")
}

// constant reports whether an expression reads no column and no table.
func constant(e *expr) bool {
	yes := true
	e.each(func(e *expr) {
		yes = yes && e.kind != columnExpr && e.kind != starExpr
		if e.query == nil || !yes {
			return
		}
		// Looker writes a day as (SELECT CURRENT_DATE)
		s := e.query.arms[0]
		yes = len(e.query.ctes) == 0 && len(e.query.arms) == 1 && len(s.relations) == 0 && s.where == nil && !slices.ContainsFunc(s.items, func(it item) bool { return it.star || !constant(it.e) })
	})
	return yes
}
