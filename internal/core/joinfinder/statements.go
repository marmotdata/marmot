package joinfinder

import (
	"fmt"
	"slices"
	"strings"
)

// Postgres writes the statements that answer counts, for Postgres and what speaks its SQL. Every statement gives one row of whole numbers and none of the values. Quote writes a name and From a table.
type Postgres struct {
	Quote func(string) string
	From  func(*Table) string
}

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
	if typeOf(t, column) == text {
		return "nullif(" + p.Quote(column) + "::text, '')"
	}
	return p.Quote(column)
}

// Match gives the numbers of a Match in the order of its fields.
func (p Postgres) Match(j Join, how Compare) string {
	last := len(j.FromColumns) - 1
	var from, to, keys, some, on []string
	for i := range j.FromColumns {
		a, b, k := p.value(j.From, j.FromColumns[i]), p.value(j.To, j.ToColumns[i]), fmt.Sprintf("k%d", i)
		if how == AsText {
			a, b = plain(a), plain(b)
		}
		from, to = append(from, a+" AS "+k), append(to, b+" AS "+k)
		keys, some, on = append(keys, k), append(some, k+" IS NOT NULL"), append(on, "p."+k+" = c."+k)
	}
	key, where := strings.Join(keys, ", "), strings.Join(some, " AND ")
	// A number is told from its neighbours among the values that agree in all that is before it, as a numeric since the gap between two of bigint may not fit one
	run, parts := "false", keys[:last]
	n := keys[last] + "::numeric"
	if how == AsText || typeOf(j.To, j.ToColumns[last]) == text {
		n = "substring(" + keys[last] + " from '[0-9]{1,18}$')::numeric"
		parts = append(slices.Clone(parts), "regexp_replace("+keys[last]+", '[0-9]{1,18}$', '')")
	}
	if how == AsText || typeOf(j.To, j.ToColumns[last]) != id {
		over := "(ORDER BY " + n + ")"
		if len(parts) > 0 {
			over = "(PARTITION BY " + strings.Join(parts, ", ") + " ORDER BY " + n + ")"
		}
		// The first and the last of a run have one neighbour, and a value alone has none
		run = fmt.Sprintf("coalesce(%[1]s - lag(%[1]s) OVER %[2]s = lead(%[1]s) OVER %[2]s - %[1]s, coalesce(lag(%[1]s) OVER %[2]s, lead(%[1]s) OVER %[2]s) IS NOT NULL)", n, over)
	}
	return fmt.Sprintf(`WITH c AS (SELECT %[1]s, count(*) AS n FROM (SELECT %[2]s FROM %[3]s) x WHERE %[4]s GROUP BY %[1]s),
p AS (SELECT %[1]s, %[7]s AS run FROM (SELECT DISTINCT %[5]s FROM %[6]s) x WHERE %[4]s)
SELECT coalesce(sum(c.n), 0)::bigint, coalesce(sum(c.n) FILTER (WHERE p.k0 IS NOT NULL), 0)::bigint, count(*), count(p.k0), count(*) FILTER (WHERE p.run)
FROM c LEFT JOIN p ON %[8]s`, key, strings.Join(from, ", "), p.From(j.From), where, strings.Join(to, ", "), p.From(j.To), run, strings.Join(on, " AND "))
}

// plain is a value as text without blanks around it, capitals and zeros in front.
func plain(v string) string {
	return "nullif(ltrim(upper(trim(" + v + "::text)), '0'), '')"
}
