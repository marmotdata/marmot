package joinfinder

import (
	"fmt"
	"strings"
)

// Postgres writes the statements that answer counts, for Postgres and what speaks its SQL. Every statement gives one row of whole numbers and none of the values. Quote writes a name and From a table.
type Postgres struct {
	Quote func(string) string
	From  func(*Table) string
}

// digits matches whole numbers kept as text that fit a bigint.
const digits = `'^[0-9]{1,18}$'`

// Hold gives the rows of a table, then for each column its rows with a value and its different values. An empty text is no value.
func (p Postgres) Hold(t *Table, columns []string) string {
	var b strings.Builder
	b.WriteString("SELECT count(*)")
	for _, c := range columns {
		v := p.value(t, c)
		fmt.Fprintf(&b, ", count(%s), count(DISTINCT %s)", v, v)
	}
	return b.String() + " FROM " + p.From(t)
}

func (p Postgres) value(t *Table, column string) string {
	if kindOf(typeOf(t, column)) == text {
		return "nullif(" + p.Quote(column) + "::text, '')"
	}
	return p.Quote(column)
}

// Match gives the numbers of a Match in the order of its fields.
func (p Postgres) Match(j Join, how Compare) string {
	last := len(j.FromColumns) - 1
	var from, to, some, on, groups []string
	for i := range j.FromColumns {
		a, b := p.value(j.From, j.FromColumns[i]), p.value(j.To, j.ToColumns[i])
		if how == AsText {
			a, b = plain(a), plain(b)
		}
		from = append(from, fmt.Sprintf("%s AS k%d", a, i))
		to = append(to, fmt.Sprintf("%s AS k%d", b, i))
		some = append(some, fmt.Sprintf("k%d IS NOT NULL", i))
		on = append(on, fmt.Sprintf("p.k%d = c.k%d", i, i))
		if i < last {
			groups = append(groups, fmt.Sprintf("k%d", i))
		}
	}
	key := strings.Join(append(groups, fmt.Sprintf("k%d", last)), ", ")
	where := strings.Join(some, " AND ")
	n := fmt.Sprintf("k%d", last)
	if how == AsText || kindOf(typeOf(j.From, j.FromColumns[last])) == text {
		n = fmt.Sprintf("CASE WHEN %s ~ %s THEN %s::bigint END", n, digits, n)
	} else if kindOf(typeOf(j.From, j.FromColumns[last])) == id {
		n = "NULL::bigint"
	}
	inGroups, times := "", ""
	if len(groups) > 0 {
		g := strings.Join(groups, ", ")
		inGroups = fmt.Sprintf(" AND (%s) IN (SELECT %s FROM c)", g, g)
		times = fmt.Sprintf(" * (SELECT count(*) FROM (SELECT DISTINCT %s FROM c) g)", g)
	}
	return fmt.Sprintf(`WITH c AS (SELECT %[1]s, count(*) AS n FROM (SELECT %[2]s FROM %[3]s) x WHERE %[4]s GROUP BY %[1]s),
p AS (SELECT DISTINCT %[1]s FROM (SELECT %[5]s FROM %[6]s) x WHERE %[4]s),
r AS (SELECT min(%[7]s) AS lo, max(%[7]s) AS hi FROM c)
SELECT coalesce(sum(c.n), 0)::bigint, coalesce(sum(c.n) FILTER (WHERE p.k0 IS NOT NULL), 0)::bigint, count(*), count(p.k0),
coalesce((SELECT hi - lo + 1 FROM r)%[8]s, 0)::bigint, (SELECT count(*) FROM p, r WHERE %[7]s BETWEEN lo AND hi%[9]s)
FROM c LEFT JOIN p ON %[10]s`, key, strings.Join(from, ", "), p.From(j.From), where, strings.Join(to, ", "), p.From(j.To), n, times, inGroups, strings.Join(on, " AND "))
}

// plain is a value as text without blanks around it, capitals and zeros in front.
func plain(v string) string {
	return "nullif(ltrim(upper(trim(" + v + "::text)), '0'), '')"
}
