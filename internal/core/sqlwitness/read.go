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
}

// selectionReader reads what one SELECT says.
type selectionReader struct {
	*reader
	s *selection
	// ties are in the order they were found.
	ties []*tie
	// held are the conditions told, with the relation each is of.
	held []told
	// gone are relations that the statement wants no row of, as in LEFT JOIN … WHERE id IS NULL.
	gone map[*relation]bool
}

// readQuery reads a query and those in it. apart is set for one that rows must not be in, whose conditions say what the table's rows are not.
func (r *reader) readQuery(q *query, apart bool) {
	r.step()
	for _, s := range q.arms {
		r.readSelection(s, apart || s.unwanted)
	}
	// Those given by WITH are read last, as others may use them. One that is only used for the rows it lacks, or not at all, is of rows that are not wanted
	for _, c := range slices.Backward(q.ctes) {
		r.readQuery(c.query, apart || !c.query.wanted)
	}
}

func (r *reader) readSelection(s *selection, apart bool) {
	sr := r.look(s)
	for _, rel := range s.relations {
		if unwanted := apart || sr.gone[rel]; rel.query != nil && len(rel.path) > 0 {
			// One that WITH gave is read there
			rel.query.wanted = rel.query.wanted || !unwanted
		} else if rel.query != nil {
			r.readQuery(rel.query, unwanted)
		}
	}
	for _, t := range sr.ties {
		// What a column must be in is narrowed for each row around it, so its own columns are not all that tie the two
		t.more = t.more || s.within && s.outer != nil && (slices.Contains(s.outer.relations, t.a) || slices.Contains(s.outer.relations, t.b))
		sr.say(t)
	}
	for _, c := range sr.held {
		// A statement that reads a table twice may want something else of the same column in the other role
		if !apart && !sr.gone[c.at] && !slices.ContainsFunc(sr.held, func(o told) bool {
			return o.at != c.at && o.Table == c.Table && o.Column == c.Column && o.text != c.text
		}) {
			r.conditions[c.text] = c.Condition
		}
	}
	for _, e := range s.expressions() {
		r.readInside(e, apart)
	}
}

// none reports whether what is compared with this by op is not to be: = FALSE, or = 0 for a count.
func (e *expr) none(op string) bool { return e.text == "FALSE" || e.text == "0" && op == "=" }

// readInside reads the queries in an expression. Under a NOT their conditions are of rows that are not wanted.
func (r *reader) readInside(e *expr, apart bool) {
	r.step()
	apart = apart || e.kind == notExpr || e.negated || e.kind == compareExpr && (e.text == "<>" || e.args[0].none(e.text) || e.args[1].none(e.text)) || e.kind == isExpr && e.text == "FALSE"
	if e.query != nil {
		r.readQuery(e.query, apart)
	}
	for _, a := range e.args {
		r.readInside(a, apart)
	}
}

// look goes through all that the rows of a SELECT must meet.
func (r *reader) look(s *selection) *selectionReader {
	r.step()
	if s.looked != nil {
		return s.looked
	}
	sr := &selectionReader{reader: r, s: s, gone: map[*relation]bool{}}
	s.looked = sr
	for _, o := range s.ons {
		for _, name := range o.using {
			if a, b := r.among(s, o.left, name), r.among(s, o.right, name); a.column != nil && b.column != nil {
				sr.pair(a, b, false)
			} else {
				sr.untold(slices.Concat(o.left, o.right))
			}
		}
		for _, e := range conjuncts(o.e) {
			sr.meet(e, o)
		}
	}
	for _, e := range conjuncts(s.where) {
		sr.meet(e, nil)
	}
	for _, rel := range s.relations {
		if rel.query == nil || !rel.lateral {
			continue
		}
		// What a LATERAL query asks of two tables beside it ties them
		for _, arm := range rel.query.arms {
			asked := conjuncts(arm.where)
			for _, o := range arm.ons {
				asked = append(asked, conjuncts(o.e)...)
			}
			for _, e := range asked {
				sr.untold(sr.beside(arm, []*expr{e}))
			}
		}
	}
	return sr
}

// holds is what must be true for e to be. MySQL stores NOT EXISTS (…) as EXISTS (…) IS FALSE, and so with IN. What is not true may be NULL, so that says less than NOT.
func holds(e *expr) *expr {
	switch {
	case e.kind == notExpr:
		return refuted(e.args[0])
	case e.kind == isExpr && e.args[0].test() && e.text != "NULL":
		of := e.args[0]
		if sure := of.kind == isExpr || of.kind == callExpr; e.negated && !sure {
			return e
		}
		if (e.text == "TRUE") != e.negated {
			return holds(of)
		}
		return refuted(of)
	}
	return e
}

// refuted is what must be true for e to be false.
func refuted(e *expr) *expr {
	switch e.kind {
	case notExpr:
		return holds(e.args[0])
	case isExpr, inExpr:
		not := *e
		not.negated = !e.negated
		return holds(&not)
	}
	return &expr{kind: notExpr, args: []*expr{e}}
}

func conjuncts(e *expr) []*expr {
	if e != nil {
		e = holds(e)
	}
	switch {
	case e == nil:
		return nil
	case e.kind != andExpr:
		return []*expr{e}
	}
	var out []*expr
	for _, a := range e.args {
		out = append(out, conjuncts(a)...)
	}
	return out
}

func (r *selectionReader) tie(a, b *relation) *tie {
	for _, t := range r.ties {
		if t.a == a && t.b == b || t.a == b && t.b == a {
			return t
		}
	}
	t := &tie{a: a, b: b, pairs: map[[2]*relation]*pairs{}}
	r.ties = append(r.ties, t)
	return t
}

// pair notes that two columns are put equal.
func (r *selectionReader) pair(a, b hit, converted bool) *tie {
	t := r.tie(a.at, b.at)
	if t.a != a.at {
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
	return t
}

// say tells what one tie says.
func (r *selectionReader) say(t *tie) {
	for _, p := range t.pairs {
		a, b := p.a, p.b
		swap := a.said > b.said
		if a == b {
			// The same column of two rows of a table says nothing, and which row comes first neither
			i := slices.IndexFunc(p.columns, func(c [2]string) bool { return c[0] != c[1] })
			if i < 0 {
				continue
			}
			swap = p.columns[i][0] > p.columns[i][1]
		}
		if swap {
			a, b = b, a
			for i, c := range p.columns {
				p.columns[i] = [2]string{c[1], c[0]}
			}
		}
		j := newJoin(a, b, p.columns, p.converted, t.more || len(t.pairs) > 1)
		r.joins[j.String()] = j
	}
}

var sameThing = wordSet(`lower upper trim ltrim rtrim btrim date to_date to_char str`)

// side is a column that stands alone on one side of a comparison, or is changed there in a way that leaves it the same thing.
func (r *selectionReader) side(s *selection, e *expr) (h hit, converted bool) {
	cast := false
	for e.kind == castExpr || e.kind == callExpr && len(e.args) == 1 && sameThing[e.text] {
		plain := e.kind == castExpr && plainText[e.text]
		e, cast, converted = e.args[0], cast || plain, converted || !plain
	}
	if e.kind != columnExpr {
		return hit{state: unknown}, false
	}
	h = r.resolve(s, e.path)
	// PostgreSQL casts each varchar to text in its views, which leaves it as it is
	return h, converted || cast && (h.column == nil || !textType.MatchString(h.column.Type))
}

// untold notes that relations are tied by something that is not told.
func (r *selectionReader) untold(rels []*relation) {
	for i, a := range rels {
		for _, b := range rels[i+1:] {
			r.step()
			r.tie(a, b).more = true
		}
	}
}

// meet reads one condition that all rows meet, of a join when o is given.
func (r *selectionReader) meet(e *expr, o *on) {
	r.step()
	if e.kind == compareExpr && e.text == "=" {
		a, changed := r.side(r.s, e.args[0])
		b, also := r.side(r.s, e.args[1])
		// Of two tables on the kept side of an outer join an equality holds for no row for sure
		if a.column != nil && b.column != nil && a.at != b.at && (o == nil || !o.outer || slices.Contains(o.right, a.at) != slices.Contains(o.right, b.at)) {
			r.pair(a, b, changed || also)
			if a.at.lateral || b.at.lateral {
				// It ties the tables that the lateral's column is made from as well
				r.entangle(e, true)
			}
			return
		}
	}
	if e.kind == inExpr && e.query != nil {
		r.within(e)
		return
	}
	if e.kind == isExpr && e.text == "NULL" && !e.negated && e.args[0].kind == columnExpr && o == nil {
		// LEFT JOIN … WHERE id IS NULL looks for rows without a match
		if h := r.resolve(r.s, e.args[0].path); h.at != nil && h.at.nullable && !h.above && (h.column == nil || !removal(h.column.Name)) {
			r.gone[h.at] = true
			return
		}
	}
	if c, h, ok := r.condition(e); ok && !h.above && !h.chosen && r.binds(h, o) {
		// What an outer join left empty was not so in the table
		if o != nil || !h.nullable || !strings.HasPrefix(c.Op, "IS ") || c.Op == "IS NULL" && h.at.nullable {
			r.held = append(r.held, told{c, h.at})
		}
		return
	}
	r.entangle(e, false)
}

// entangle notes that all the relations a condition takes a column of are tied by it. For a column of VALUES or of a LATERAL query, those are the relations it is made from, row by row. When paired is set the relations themselves are tied already by a pair of columns.
func (r *selectionReader) entangle(e *expr, paired bool) {
	var rels []*relation
	used := map[*relation][]string{}
	e.each(func(e *expr) {
		if e.kind != columnExpr {
			return
		}
		rel, n, _ := r.s.owner(e.path)
		if rel == nil {
			rel = r.resolve(r.s, e.path).at
		}
		if rel == nil {
			return
		}
		if !slices.Contains(rels, rel) {
			rels = append(rels, rel)
		}
		used[rel] = append(used[rel], strings.ToLower(strings.Join(e.path[n:], ".")))
	})
	if !paired {
		r.untold(rels)
	}
	for _, rel := range rels {
		for _, row := range r.madeFrom(rel, used[rel]) {
			all := slices.Clone(rels)
			if paired {
				all = slices.DeleteFunc(all, func(of *relation) bool { return of == rel })
			}
			for _, from := range row {
				if !slices.Contains(all, from) {
					all = append(all, from)
				}
			}
			r.untold(all)
		}
	}
}

// madeFrom lists for each row of VALUES, or each SELECT of a LATERAL query, the relations beside it that some of its columns are made from.
func (r *selectionReader) madeFrom(rel *relation, columns []string) [][]*relation {
	var out [][]*relation
	for _, row := range rel.values {
		made := row
		if len(rel.names) == len(row) {
			made = nil
			for i, e := range row {
				if slices.Contains(columns, rel.names[i]) {
					made = append(made, e)
				}
			}
		}
		out = append(out, r.beside(r.s, made))
	}
	if rel.query != nil && rel.lateral {
		first := rel.query.arms[0].items
		all := rel.query.renamed
		for _, s := range rel.query.arms {
			all = all || len(s.items) != len(first) || slices.ContainsFunc(s.items, func(it item) bool { return it.star })
		}
		for _, s := range rel.query.arms {
			var made []*expr
			for i, it := range s.items {
				// A UNION has the names of its first SELECT
				if it.e != nil && (all || slices.Contains(columns, first[i].name)) {
					made = append(made, it.e)
				}
			}
			out = append(out, r.beside(s, made))
		}
	}
	return out
}

// beside lists the relations of this SELECT that expressions in s, which is it or one in it, take columns of, be it through other queries.
func (r *selectionReader) beside(s *selection, in []*expr) []*relation {
	var out []*relation
	seen := map[*relation]bool{}
	var look func(s *selection, in []*expr)
	within := func(q *query) {
		for _, arm := range q.arms {
			look(arm, arm.expressions())
		}
	}
	look = func(s *selection, in []*expr) {
		for _, e := range in {
			e.each(func(e *expr) {
				r.step()
				if e.query != nil {
					within(e.query)
				}
				if e.kind != columnExpr {
					return
				}
				at, _, _ := s.owner(e.path)
				if at == nil {
					at = r.resolve(s, e.path).at
				}
				if at == nil || seen[at] {
					return
				}
				seen[at] = true
				here := slices.Contains(r.s.relations, at)
				if here {
					out = append(out, at)
				}
				if at.query != nil && (at.lateral || !here) {
					within(at.query)
				}
				of := s
				for of != nil && !slices.Contains(of.relations, at) {
					of = of.outer
				}
				for _, row := range at.values {
					look(of, row)
				}
			})
		}
	}
	look(s, in)
	return out
}

// within reads a column that must be, or must not be, in what a query gives.
func (r *selectionReader) within(e *expr) {
	arm := e.query.arms[0]
	arm.within = true
	if len(e.query.arms) > 1 || len(arm.items) != 1 || arm.items[0].star {
		return
	}
	a, changed := r.side(r.s, e.args[0])
	b, also := r.side(arm, arm.items[0].e)
	if a.column == nil || b.column == nil || b.above {
		return
	}
	b.at = &relation{query: e.query}
	t := r.pair(a, b, changed || also)
	for _, of := range r.look(arm).ties {
		t.more = t.more || of.a == a.at || of.b == a.at
	}
}

// binds reports whether a condition holds for all rows read of its table: an outer join keeps those of the other side whatever its ON says.
func (r *selectionReader) binds(h hit, o *on) bool {
	return o == nil || !o.outer || slices.Contains(o.optional, h.at) && !o.both
}

// removal reports whether a column by its name says that a row was taken away, so that no value in it means the row is there.
func removal(column string) bool {
	column = strings.ToLower(column)
	return strings.Contains(column, "deleted") || strings.Contains(column, "removed") || strings.Contains(column, "archived")
}
