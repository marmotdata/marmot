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
	column   *Column
	// e is what the column is worked out from, in the selection of, when it is no table's column as it is.
	e  *expr
	of *selection
	// plain is set when every row of the table comes through once, with nothing grouped, counted or cut off on the way, and nullable when an outer join on the way may have left it empty.
	plain, nullable bool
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
	dialect   Dialect
	steps     int
	script    *script

	joins      map[string]Join
	conditions map[string]Condition
	days       map[string]Day
	figures    map[string]Figure
	tables     map[string]bool
}

func (r *reader) step() {
	if r.steps++; r.steps > maxSteps {
		panic(unreadable{})
	}
}

// bind finds what each name in FROM stands for: a query given by WITH, or a table of the catalogue.
func (r *reader) bind(q *query, names *scope, outer *selection) {
	r.step()
	for _, c := range q.ctes {
		inside := names
		if q.recursive {
			inside = &scope{name: strings.ToLower(c.name), query: c.query, next: names}
		}
		r.bind(c.query, inside, outer)
		if len(c.columns) > 0 {
			rename(c.query, c.columns)
		}
		names = &scope{name: strings.ToLower(c.name), query: c.query, next: names}
	}
	for _, s := range q.arms {
		s.outer = outer
		for _, rel := range s.relations {
			switch {
			case rel.query != nil:
				// Many databases let a query in FROM see the tables beside it only with LATERAL
				if rel.lateral {
					r.bind(rel.query, names, s)
				} else {
					r.bind(rel.query, names, outer)
				}
			case len(rel.path) > 0:
				if len(rel.path) == 1 && !rel.template {
					if n := names.find(rel.path[0]); n != nil {
						rel.query = n.query
						if rel.alias == "" {
							rel.alias = n.name
						}
						continue
					}
				}
				if rel.table = r.catalogue.find(rel.path); rel.table != nil && (rel.template || r.script.means(rel.path, rel.table)) {
					r.tables[rel.table.ID] = true
				} else {
					rel.table = nil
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
	for name = strings.ToLower(name); s != nil; s = s.next {
		if s.name == name {
			return s
		}
	}
	return nil
}

// rename gives the first query's columns the names that WITH t(a, b) has for them.
func rename(q *query, columns []string) {
	items := q.arms[0].items
	if len(items) != len(columns) || slices.ContainsFunc(items, func(it item) bool { return it.star }) {
		panic(unreadable{})
	}
	for i := range items {
		items[i].name = strings.ToLower(columns[i])
	}
}

func (s *selection) expressions() []*expr {
	var out []*expr
	for _, it := range s.items {
		if it.e != nil {
			out = append(out, it.e)
		}
	}
	for _, o := range s.ons {
		if o.e != nil {
			out = append(out, o.e)
		}
	}
	out = append(append(out, s.group...), s.order...)
	for _, e := range []*expr{s.where, s.having, s.qualify} {
		if e != nil {
			out = append(out, e)
		}
	}
	return out
}

// each calls fn for an expression and all in it, without what stands in a query of its own.
func (e *expr) each(fn func(*expr)) {
	if e == nil {
		return
	}
	fn(e)
	for _, a := range e.args {
		a.each(fn)
	}
	for _, a := range e.within {
		a.each(fn)
	}
	e.operand.each(fn)
	e.otherwise.each(fn)
	e.filter.each(fn)
}

// plain reports whether each row of a selection is one of its tables' rows.
func (s *selection) plain() bool {
	return !s.distinct && !s.limited && !s.grouped && s.having == nil && s.qualify == nil && !slices.ContainsFunc(s.items, func(it item) bool { return it.e != nil && (aggregated(it.e) || spreads(it.e)) })
}

// picks reports whether a selection may leave out rows by their place among the others.
func (s *selection) picks() bool {
	return s.first || s.limited || s.qualify != nil || slices.ContainsFunc(s.items, func(it item) bool { return it.e != nil && windowed(it.e) })
}

// spreads reports whether an expression makes several rows of one.
func spreads(e *expr) bool {
	yes := false
	e.each(func(e *expr) { yes = yes || e.kind == callExpr && manyRows[e.text] })
	return yes
}

var (
	// figures are functions that make one number, or one day, of many rows.
	figures = wordSet(`sum count avg min max mean countif count_if sumif avgif median approx_count_distinct approx_distinct uniq uniqexact count_big percentile_cont percentile_disc stddev stddev_pop stddev_samp variance var_pop var_samp`)
	// gathered are the others that make one of many.
	gathered = wordSet(`array_agg string_agg group_concat listagg any_value arbitrary bool_and bool_or every max_by min_by json_agg jsonb_agg json_object_agg jsonb_object_agg object_agg first last mode corr
		approx_quantiles approx_percentile approx_top_count array_concat_agg logical_or logical_and bit_and bit_or bit_xor hll_count.init arg_max arg_min argmax argmin grouping json_arrayagg json_objectagg stdev stdevp var varp boolor_agg booland_agg array_unique_agg checksum_agg geometric_mean`)
)

// manyRows are functions that give several rows for one.
var manyRows = wordSet(`unnest explode explode_outer posexplode generate_series generate_subscripts regexp_split_to_table regexp_matches string_to_table json_array_elements json_array_elements_text jsonb_array_elements jsonb_array_elements_text json_each jsonb_each json_each_text jsonb_each_text json_object_keys jsonb_object_keys jsonb_path_query split_to_table flatten`)

func aggregated(e *expr) bool {
	yes := false
	e.each(func(e *expr) {
		yes = yes || e.kind == callExpr && !e.window && (figures[e.text] || gathered[e.text] || len(e.within) > 0 || e.filter != nil)
	})
	return yes
}

func windowed(e *expr) bool {
	yes := false
	e.each(func(e *expr) { yes = yes || e.window })
	return yes
}

// find is what a column of a relation stands for.
func (r *reader) find(rel *relation, name string) hit {
	r.step()
	if len(rel.columns) > 0 {
		i := slices.Index(rel.columns, name)
		if i < 0 || rel.query == nil {
			return hit{state: unknown, at: rel}
		}
		if first := rel.query.arms[0]; i >= len(first.items) || slices.ContainsFunc(first.items[:i+1], func(it item) bool { return it.star }) {
			return hit{state: unknown, at: rel}
		}
		if name = rel.query.arms[0].items[i].name; name == "" {
			return hit{state: unknown, at: rel}
		}
	}
	h := hit{state: unknown}
	switch {
	case rel.table != nil && len(rel.table.columns) > 0:
		column, listed := rel.table.columns[name]
		switch {
		case !listed:
			h.state = absent
		case column != nil:
			h = hit{state: found, base: rel, column: column, plain: true}
		}
	case rel.query != nil:
		h = r.output(rel.query, name)
	}
	h.at = rel
	h.nullable = h.nullable || rel.nullable
	return h
}

// output is what a column of a query's result stands for. Each is worked out once, however often the query is used.
func (r *reader) output(q *query, name string) hit {
	if h, ok := q.memo[name]; ok {
		return h
	}
	if q.busy[name] {
		return hit{state: unknown}
	}
	q.busy[name] = true
	h := r.selected(q.arms[0], name)
	if h.state == found && (len(q.arms) > 1 || q.limited) {
		h.plain = false
		h.chosen = h.chosen || q.limited
	}
	if len(q.arms) > 1 && h.state != unknown {
		h = r.united(q, name, h)
	}
	delete(q.busy, name)
	q.memo[name] = h
	return h
}

// united is a column that all SELECTs of a UNION take from the same column of the same table, but for those that read the UNION itself.
func (r *reader) united(q *query, name string, first hit) hit {
	at := -1
	for i, it := range q.arms[0].items {
		if it.star {
			return hit{state: unknown}
		}
		if it.name == name {
			at = i
		}
	}
	if at < 0 || first.column == nil {
		return hit{state: unknown}
	}
	for _, s := range q.arms[1:] {
		if at >= len(s.items) || slices.ContainsFunc(s.items, func(it item) bool { return it.star }) {
			return hit{state: unknown}
		}
		if slices.ContainsFunc(s.relations, func(rel *relation) bool { return rel.query == q }) && s.items[at].e.kind == columnExpr {
			if own := r.resolve(s, s.items[at].e.path); own.at != nil && own.at.query == q {
				continue
			}
		}
		h := r.meaning(s, s.items[at].e)
		if h.state != found || h.column != first.column {
			return hit{state: unknown}
		}
	}
	return first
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
			} else if it.e.kind == paramExpr && it.name == "" {
				unsure = true
			}
		case slices.Contains(it.out, name):
		case !it.known:
			unsure = true
		default:
			var from []*relation
			for _, rel := range s.relations {
				if len(it.of) == 0 || rel.called(it.of) {
					from = append(from, rel)
				}
			}
			if len(from) == 0 {
				unsure = true
			}
			var starred []hit
			for _, rel := range from {
				h := r.find(rel, name)
				unsure = unsure || h.state == unknown
				if h.state == found {
					starred = append(starred, h)
				}
			}
			// USING gives one column for the two
			if len(starred) > 1 && len(it.of) == 0 && s.merges(name) {
				starred = starred[:1]
			}
			hits = append(hits, starred...)
		}
	}
	switch {
	case len(hits) == 1:
		h := hits[0]
		h.plain, h.chosen = h.plain && s.plain(), h.chosen || s.picks()
		return h
	case len(hits) == 0 && !unsure:
		return hit{state: absent}
	default:
		return hit{state: unknown}
	}
}

// merges reports whether USING makes one column of those with this name, from a side that always has it.
func (s *selection) merges(name string) bool {
	merged := false
	for _, o := range s.ons {
		if slices.Contains(o.using, name) {
			if o.outer && len(o.optional) != len(o.right) {
				return false
			}
			merged = true
		}
	}
	return merged
}

// meaning is what an expression stands for where it is a column, or itself.
func (r *reader) meaning(s *selection, e *expr) hit {
	if e.kind == columnExpr {
		h := r.resolve(s, e.path)
		// A column of a query around this one is no row of its own tables
		h.plain = h.plain && !h.above
		if h.state == absent {
			h.state = unknown
		}
		return h
	}
	return hit{state: found, e: e, of: s, plain: true}
}

// called reports whether a name before a column means this relation.
func (rel *relation) called(path []string) bool {
	if rel.alias != "" {
		return len(path) == 1 && strings.EqualFold(path[0], rel.alias)
	}
	if len(path) > len(rel.path) || len(path) == 0 {
		return false
	}
	for i, p := range path {
		if !strings.EqualFold(p, rel.path[len(rel.path)-len(path)+i]) {
			return false
		}
	}
	return true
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
	name := strings.ToLower(path[0])
	for above := false; s != nil; s, above = s.outer, true {
		var hits []hit
		unsure := false
		for _, rel := range s.relations {
			h := r.find(rel, name)
			unsure = unsure || h.state == unknown
			if h.state == found {
				hits = append(hits, h)
			}
		}
		if len(hits) > 1 && s.merges(name) {
			hits = hits[:1]
		}
		if unsure || len(hits) > 1 {
			return hit{state: unknown}
		}
		if len(hits) == 1 {
			hits[0].above = above
			return hits[0]
		}
	}
	return hit{state: absent}
}
