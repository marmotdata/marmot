package sqlwitness

import (
	"slices"
	"strings"
)

type state int

const (
	// absent means that there surely is no such column, and unknown that it cannot be told.
	absent state = iota
	unknown
	found
)

// hit is what a column's name stands for.
type hit struct {
	state state
	// at is the relation in FROM that has it, and base the catalogued table's own under it.
	at, base *relation
	// column is nil where it is worked out from e, in the selection of.
	column *Column
	e      *expr
	of     *selection
	// nullable is set when an outer join on the way may have left it empty.
	nullable bool
	// chosen is set when the rows were picked on the way, such as the last of each, so a condition on the column says nothing of the others.
	chosen bool
	// above is set for a column of a query around this one.
	above bool
}

// scope is the names given by WITH, the innermost first.
type scope struct {
	name  string
	query *query
	next  *scope
}

type reader struct {
	catalogue *Catalogue
	steps     int
	script    *script

	joins      map[string]Join
	conditions map[string]Condition
	tables     map[string]bool
}

func (r *reader) step() {
	r.script.stop.sometimes()
	if r.steps++; r.steps > maxSteps {
		panic(unreadable{})
	}
}

// bind finds what each name in FROM stands for: a query given by WITH, or a table of the catalogue.
func (r *reader) bind(q *query, names *scope, outer *selection) {
	r.step()
	for _, c := range q.ctes {
		own := &scope{name: c.name, query: c.query, next: names}
		if q.recursive {
			r.bind(c.query, own, outer)
		} else {
			r.bind(c.query, names, outer)
		}
		names = own
	}
	for _, s := range q.arms {
		s.outer = outer
		for _, rel := range s.relations {
			switch {
			case rel.query != nil && rel.lateral:
				r.bind(rel.query, names, s)
			case rel.query != nil:
				r.bind(rel.query, names, outer)
			case len(rel.path) > 0:
				if n := names.find(rel.path[0]); n != nil && len(rel.path) == 1 && !rel.template {
					rel.query = n.query
				} else if t := r.catalogue.find(rel.path); t != nil && (rel.template || r.script.means(rel.path, t)) {
					rel.table = t
					r.tables[t.ID] = true
				}
			}
		}
		for _, e := range s.expressions() {
			e.each(func(e *expr) {
				if e.query != nil {
					r.bind(e.query, names, s)
				}
			})
		}
	}
}

func (s *scope) find(name string) *scope {
	for ; s != nil; s = s.next {
		if strings.EqualFold(s.name, name) {
			return s
		}
	}
	return nil
}

func (s *selection) expressions() []*expr {
	out := slices.Clone(s.rest)
	for _, it := range s.items {
		out = append(out, it.e)
	}
	for _, o := range s.ons {
		out = append(out, o.e)
	}
	return slices.DeleteFunc(append(out, s.where), func(e *expr) bool { return e == nil })
}

// each calls fn for an expression and all in it, without what stands in a query of its own.
func (e *expr) each(fn func(*expr)) {
	fn(e)
	for _, a := range e.args {
		a.each(fn)
	}
}

// chooses reports whether a selection may leave out rows by their place among the others.
func (s *selection) chooses() bool {
	windowed := false
	for _, it := range s.items {
		if it.e != nil {
			it.e.each(func(e *expr) { windowed = windowed || e.window })
		}
	}
	return s.picks || windowed
}

// find is what a column of a relation stands for.
func (r *reader) find(rel *relation, name string) hit {
	r.step()
	h := hit{state: unknown}
	if rel.query != nil {
		h = r.output(rel.query, name)
	} else if rel.table != nil && len(rel.table.columns) > 0 {
		if column, listed := rel.table.columns[name]; !listed {
			h.state = absent
		} else if column != nil {
			h = hit{state: found, base: rel, column: column}
		}
	}
	h.at = rel
	h.nullable = h.nullable || rel.nullable
	return h
}

// output is what a column of a query's result stands for. Each is worked out once, however often the query is used. What a UNION gives is not told.
func (r *reader) output(q *query, name string) hit {
	if h, ok := q.memo[name]; ok {
		return h
	}
	if q.busy[name] || q.renamed || len(q.arms) > 1 {
		return hit{state: unknown}
	}
	q.busy[name] = true
	h := r.selected(q.arms[0], name)
	h.chosen = h.chosen || q.limited || q.arms[0].chooses()
	delete(q.busy, name)
	q.memo[name] = h
	return h
}

func (r *reader) selected(s *selection, name string) hit {
	r.step()
	var hits []hit
	unsure := false
	for _, it := range s.items {
		switch {
		case !it.star:
			if it.name == name {
				hits = append(hits, r.meaning(s, it.e))
			}
			// A name that a template fills in may be any
			unsure = unsure || it.name == "" && it.e.kind == otherExpr
		case slices.Contains(it.out, name):
		case !it.known:
			unsure = true
		default:
			from := slices.DeleteFunc(slices.Clone(s.relations), func(rel *relation) bool { return len(it.of) > 0 && !rel.called(it.of) })
			h := r.among(s, from, name)
			unsure = unsure || h.state == unknown || len(from) == 0
			if h.state == found {
				hits = append(hits, h)
			}
		}
	}
	switch {
	case len(hits) == 1:
		return hits[0]
	case len(hits) == 0 && !unsure:
		return hit{state: absent}
	default:
		return hit{state: unknown}
	}
}

// among is the one column of a name that some relations of a selection have. USING gives one for its two, taken from the left unless an outer join may leave that empty.
func (r *reader) among(s *selection, rels []*relation, name string) hit {
	var hits []hit
	for _, rel := range rels {
		h := r.find(rel, name)
		if h.state == unknown {
			return h
		}
		if h.state == found {
			hits = append(hits, h)
		}
	}
	merged := slices.ContainsFunc(s.ons, func(o *on) bool {
		return slices.Contains(o.using, name) && (!o.outer || len(o.optional) == len(o.right))
	})
	switch {
	case len(hits) == 0:
		return hit{state: absent}
	case len(hits) > 1 && !merged:
		return hit{state: unknown}
	default:
		return hits[0]
	}
}

// meaning is what an expression stands for where it is a column, or itself.
func (r *reader) meaning(s *selection, e *expr) hit {
	if e.kind != columnExpr {
		return hit{state: found, e: e, of: s}
	}
	h := r.resolve(s, e.path)
	if h.state == absent {
		h.state = unknown
	}
	return h
}

// called reports whether a name before a column means this relation.
func (rel *relation) called(path []string) bool {
	if rel.alias != "" {
		return len(path) == 1 && strings.EqualFold(path[0], rel.alias)
	}
	n := len(rel.path) - len(path)
	return n >= 0 && slices.EqualFunc(rel.path[n:], path, strings.EqualFold)
}

// owner is the relation that a column's path names, here or in a query around this one, and how many parts of the path name it.
func (s *selection) owner(path []string) (rel *relation, parts int, above bool) {
	for ; s != nil; s = s.outer {
		for n := len(path) - 1; n > 0; n-- {
			for _, rel := range s.relations {
				if rel.called(path[:n]) {
					return rel, n, above
				}
			}
		}
		above = true
	}
	return nil, 0, false
}

// resolve finds what a column's name stands for, as SQL does: in the tables here first, then in those of the queries around.
func (r *reader) resolve(s *selection, path []string) hit {
	if slices.Contains(path, "") {
		return hit{state: unknown}
	}
	if len(path) > 1 {
		rel, n, above := s.owner(path)
		if rel == nil {
			return hit{state: unknown}
		}
		h := r.find(rel, strings.ToLower(strings.Join(path[n:], ".")))
		h.above = above
		return h
	}
	for above := false; s != nil; s, above = s.outer, true {
		if h := r.among(s, s.relations, strings.ToLower(path[0])); h.state != absent {
			h.above = above
			return h
		}
	}
	return hit{state: absent}
}
