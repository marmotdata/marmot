package assistant

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// A join to a table that has several rows for each row of another gives the other's rows back several times, and a sum over them counts each as often: asked what bookings that also bought something at the kiosk paid, models joined the sales to the bookings and added up each booking once for every item sold. The keys in the catalogue tell which side of a join may have the many rows, and one count tells whether it does, since a condition can leave one row for each. It says nothing of a join it did not read whole, of tables without keys, where the query starts from the many side, as one that adds up the seats of every showing does, or where a group is on that side or is one row of the table added up.

// sameValue is a condition of a join: a column of one table is a column of another. Tables are by their alias in lower case.
type sameValue struct{ table, column, other, otherColumn string }

// joinRepeats begins what is told of a join that repeats rows.
const joinRepeats = "The join gives "

// readAsClause matches a word that begins a clause in some dialects and may be a column in others, and an operator that is not written out again as it was, so that a count of the same rows could have other conditions.
var readAsClause = regexp.MustCompile(`(?i)\b(?:offset|window|settings|format|fetch|for|qualify)\b|~`)

// repeated gives a doubt for the first sum or average of a column whose rows a join repeats. A count is left alone, since what a join repeats is often what was to be counted.
func (r *reading) repeated() []doubt {
	if r.turn.look == nil || quotedOrNamed.MatchString(r.statement) || readAsClause.MatchString(r.statement) {
		return nil
	}
	for _, s := range r.selects {
		if len(s.tables) < 2 || s.nested || s.having {
			continue
		}
		joins, ok := r.joinedBy(s)
		if !ok {
			continue
		}
		grouped := s.group
		if s.grouped {
			// GROUP BY 1 names what the list has
			for _, item := range splitAt(s.items, ",") {
				if !slices.ContainsFunc(item, func(t sqlToken) bool { return t.is("sum", "avg", "count", "min", "max") }) {
					grouped = slices.Concat(grouped, []sqlToken{{tokSymbol, ","}}, item)
				}
			}
		}
		for i, t := range s.items {
			if !t.is("sum", "avg") || i+1 >= len(s.items) || !s.items[i+1].is("(") {
				continue
			}
			end := closing(s.items, i+1)
			of := s.items[i+2 : end]
			// A condition in the sum leaves rows out that the count would take in
			if len(of) == 0 || of[0].is("distinct") || holdsCondition(of, nil) || slices.ContainsFunc(of, func(t sqlToken) bool { return t.is("case") }) || end+1 < len(s.items) && s.items[end+1].is("over", "filter") {
				continue
			}
			var by, repeating []string
			summed := r.tablesNamed(s, of)
			for _, one := range summed {
				if repeating = r.repeatedBy(s, joins, r.tablesNamed(s, grouped), one); len(repeating) == 0 {
					break
				}
				if by == nil {
					by = repeating
				}
			}
			if len(repeating) == 0 || slices.Contains(by, strings.ToLower(s.tables[0].alias)) {
				continue
			}
			if note := r.repeats(s, tableOf(s, summed[0]), by, grouped, sqlText(s.items[i:end+1])); note != "" {
				return []doubt{{"repeats " + summed[0] + " " + strings.Join(by, " "), note}}
			}
			break
		}
	}
	return nil
}

// repeats is what to say of a figure over the rows of one, which the joins to many may repeat, or empty when they repeat none or that cannot be counted.
func (r *reading) repeats(s *sqlSelect, one tableRef, many []string, grouped []sqlToken, figure string) string {
	a := r.asset(one)
	if a == nil || r.turn.looks >= maxLooks {
		return ""
	}
	own := asset.PrimaryKey(a.Schema)
	if len(own) != 1 || slices.ContainsFunc(grouped, func(t sqlToken) bool { return t.named() && strings.EqualFold(t.text, own[0]) }) {
		return ""
	}
	key := one.alias + "." + own[0]
	statement := "SELECT count(" + key + ") AS joined, count(DISTINCT " + key + ") AS own FROM " + sqlText(s.from)
	if len(s.filter) > 0 {
		statement += " WHERE " + sqlText(s.filter)
	}
	r.turn.looks++
	q := r.turn.look(r.source, statement, own[0])
	if q == nil || len(q.rows) != 1 || len(q.rows[0]) != 2 || q.rows[0][0] == q.rows[0][1] {
		return ""
	}
	var names []string
	for _, m := range many {
		names = append(names, tableOf(s, m).short())
	}
	instead := "look in %s with EXISTS or total it in a subquery instead of joining it"
	if slices.ContainsFunc(s.from, func(t sqlToken) bool { return t.is("left", "right", "full") }) {
		// The rows without a match are wanted too, which EXISTS would leave out
		instead = "total %s in a subquery with one row for each value it is joined on, and join that"
	}
	if len(names) > 1 {
		instead = strings.NewReplacer("total it", "total each", "joining it", "joining them", "total %s in", "total each of %s in").Replace(instead)
	}
	all := strings.Join(names, " and ")
	return fmt.Sprintf(joinRepeats+"%s rows for %s rows of %s, since %s can have several for one, so %s takes some of them in more than once. To take each in once, "+instead+".", q.rows[0][0], q.rows[0][1], one.short(), all, figure, all)
}

// repeatedBy is the tables whose joins may repeat the rows of one. It goes from table to table by what joins them, and no table from the one with the many rows on may be grouped by.
func (r *reading) repeatedBy(s *sqlSelect, joins []sameValue, grouped []string, one string) []string {
	by := map[string]string{one: ""}
	var many []string
	for way := []string{one}; len(way) > 0; way = way[1:] {
		at := way[0]
		for _, t := range s.tables {
			next := strings.ToLower(t.alias)
			if _, been := by[next]; been {
				continue
			}
			var pairs []sameValue
			for _, j := range joins {
				if j.table == next && j.other == at {
					j = sameValue{at, j.otherColumn, next, j.column}
				}
				if j.table == at && j.other == next {
					pairs = append(pairs, j)
				}
			}
			if len(pairs) == 0 {
				continue
			}
			past := by[at]
			if past == "" && r.hasMany(tableOf(s, at), t, pairs) {
				past = next
				many = append(many, next)
			}
			if past != "" && slices.Contains(grouped, next) {
				return nil
			}
			by[next], way = past, append(way, next)
		}
	}
	return many
}

// tableOf is the table of a select with that alias, in lower case.
func tableOf(s *sqlSelect, alias string) tableRef {
	return s.tables[slices.IndexFunc(s.tables, func(t tableRef) bool { return strings.ToLower(t.alias) == alias })]
}

// hasMany reports whether the keys say that many may have several rows for a row of one, joined by those columns: a key of many is to one, and what is joined is not the whole of many's own primary key.
func (r *reading) hasMany(one, many tableRef, pairs []sameValue) bool {
	a, to := r.asset(many), r.asset(one)
	if a == nil || to == nil {
		return false
	}
	own := asset.PrimaryKey(a.Schema)
	if len(own) == 0 || !slices.ContainsFunc(own, func(c string) bool {
		return !slices.ContainsFunc(pairs, func(p sameValue) bool { return strings.EqualFold(p.otherColumn, c) })
	}) {
		return false
	}
	keys, _ := asset.ForeignKeys(a.Metadata)
	for _, k := range keys {
		columns := k.ReferencedColumns
		if len(columns) == 0 {
			columns = asset.PrimaryKey(to.Schema)
		}
		if len(columns) != len(k.Columns) || !sameTable(k.ReferencedTable, one.name) {
			continue
		}
		joined := true
		for i := range columns {
			joined = joined && slices.ContainsFunc(pairs, func(p sameValue) bool {
				return strings.EqualFold(p.otherColumn, k.Columns[i]) && strings.EqualFold(p.column, columns[i])
			})
		}
		if joined {
			return true
		}
	}
	return false
}

// sameTable reports whether two names may be one table's, each with as much of its schema and database as was written.
func sameTable(a, b string) bool {
	x, y := strings.Split(strings.ToLower(a), "."), strings.Split(strings.ToLower(b), ".")
	n := min(len(x), len(y))
	return slices.Equal(x[len(x)-n:], y[len(y)-n:])
}

// joinedBy is what a select's tables are joined by, or false when its FROM holds anything but tables and columns that equal each other.
func (r *reading) joinedBy(s *sqlSelect) ([]sameValue, bool) {
	var out []sameValue
	table := 0
	for i := 0; i < len(s.from); i++ {
		t := s.from[i]
		switch {
		case t.is("join", ","):
			table++
		case t.is("using") && i+1 < len(s.from) && s.from[i+1].is("(") && table < len(s.tables):
			end := closing(s.from, i+1)
			for _, c := range splitAt(s.from[i+2:end], ",") {
				for _, earlier := range s.tables[:table] {
					if _, ok := r.asset(earlier).column(c[0].text); ok {
						out = append(out, sameValue{strings.ToLower(earlier.alias), c[0].text, strings.ToLower(s.tables[table].alias), c[0].text})
					}
				}
			}
			i = end
		case t.is("="):
			j, ok := equalColumns(s.from, i)
			if !ok {
				return nil, false
			}
			out = append(out, j)
		case t.is("or", "not", "cross", "natural", "semi", "anti", "any", "all", "asof", "array", "global", "final"), !t.named() && !t.is(".", "(", ")"):
			return nil, false
		}
	}
	if table != len(s.tables)-1 || slices.ContainsFunc(s.tables, func(t tableRef) bool { return givenByWith(r.statement, t.name) }) {
		return nil, false
	}
	// FROM a, b WHERE a.id = b.a_id
	var where func(c *condition)
	where = func(c *condition) {
		if c == nil {
			return
		}
		if c.op == "and" {
			for _, k := range c.kids {
				where(k)
			}
		}
		if i := slices.IndexFunc(c.words, func(t sqlToken) bool { return t.is("=") }); c.op == "unknown" && i >= 0 {
			if j, ok := equalColumns(c.words, i); ok && len(c.words) == 7 {
				out = append(out, j)
			}
		}
	}
	where(s.where)
	return out, true
}

// equalColumns reads a.x = b.y around the = at i.
func equalColumns(tokens []sqlToken, i int) (sameValue, bool) {
	if i < 3 || i+3 >= len(tokens) || !tokens[i-3].named() || !tokens[i-2].is(".") || !tokens[i-1].named() || !tokens[i+1].named() || !tokens[i+2].is(".") || !tokens[i+3].named() || i+4 < len(tokens) && tokens[i+4].is(".") {
		return sameValue{}, false
	}
	return sameValue{strings.ToLower(tokens[i-3].text), tokens[i-1].text, strings.ToLower(tokens[i+1].text), tokens[i+3].text}, true
}

// tablesNamed are the tables, by alias, whose columns tokens name, without what a select in brackets names and the columns that only join two tables.
func (r *reading) tablesNamed(s *sqlSelect, tokens []sqlToken) []string {
	var out []string
	for i := 0; i < len(tokens); i++ {
		if tokens[i].is("(") && i+1 < len(tokens) && tokens[i+1].is("select", "with") {
			i = closing(tokens, i)
			continue
		}
		if !tokens[i].named() {
			continue
		}
		if i+3 < len(tokens) && tokens[i+3].is("=") {
			if _, ok := equalColumns(tokens, i+3); ok {
				i += 6
				continue
			}
		}
		c, rest, ok := readColumn(tokens[i:])
		if !ok {
			continue
		}
		i = len(tokens) - len(rest) - 1
		if t, _, ok := r.column(s, c); ok && !slices.Contains(out, strings.ToLower(t.alias)) {
			out = append(out, strings.ToLower(t.alias))
		}
	}
	return out
}

// sqlText is tokens written out again.
func sqlText(tokens []sqlToken) string {
	var b strings.Builder
	for i, t := range tokens {
		if i > 0 && !t.is("(", ")", ".", ",", "::") && !tokens[i-1].is("(", ".", "::") {
			b.WriteByte(' ')
		}
		if t.kind == tokString {
			b.WriteString("'" + strings.ReplaceAll(t.text, "'", "''") + "'")
		} else {
			b.WriteString(t.text)
		}
	}
	return b.String()
}
