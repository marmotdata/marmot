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
	run, hole, k := "false", "false", keys[last]
	around := "SELECT 0, 0, 0, 0"
	typ := typeOf(j.To, j.ToColumns[last])
	if how == AsText || typ == text || typ == id {
		if typ == id && how == AsIs {
			// Ones written by hand count up too
			k += "::text"
		}
		// The number of a code is its last or its first: B-0001, 12A. Where it ends in a letter that one counts up too: A, B, C. Written without regular expressions, which take most of the time of a long column
		const digits = "'0123456789'"
		head := "rtrim(" + k + ", " + digits + ")"
		first := "strpos(translate(" + k + ", '123456789', '000000000'), '0')"
		tail := "substr(" + k + ", " + first + ")"
		after := "ltrim(" + tail + ", " + digits + ")"
		ends := "right(" + k + `, 1) COLLATE "C" BETWEEN '0' AND '9'`
		run = regular("CASE WHEN "+ends+" THEN right(substr("+k+", length("+head+") + 1), 18) ELSE ascii(right("+k+", 1))::text END", append(slices.Clone(keys[:last]), "(CASE WHEN "+ends+" THEN "+head+" ELSE left("+k+`, -1) || '#' END) COLLATE "C"`)) +
			" OR " + regular("nullif(left("+tail+", least(18, length("+tail+") - length("+after+"))), '')", append(slices.Clone(keys[:last]), "(left("+k+", greatest("+first+" - 1, 0)) || '#' || "+after+`) COLLATE "C"`))
	} else if typ == number {
		run = regular(k, keys[:last])
		if last == 0 {
			hole = "lead(k0::numeric) OVER (ORDER BY k0::numeric) - k0 > 1"
			around = "SELECT count(*), count(*) FILTER (WHERE k0 > hi), count(*) FILTER (WHERE k0 BETWEEN lo AND hi), count(*) FILTER (WHERE hole AND k0 >= lo AND k0 < hi) FROM p, (SELECT min(k0) AS lo, max(k0) AS hi FROM c) e"
		}
	}
	return fmt.Sprintf(`WITH c AS (SELECT %[1]s, count(*) AS n FROM (SELECT %[2]s FROM %[3]s) x WHERE %[4]s GROUP BY %[1]s),
p AS (SELECT %[1]s, %[7]s AS run, %[9]s AS hole FROM (SELECT DISTINCT %[5]s FROM %[6]s) x WHERE %[4]s)
SELECT * FROM (SELECT coalesce(sum(c.n), 0)::bigint, coalesce(sum(c.n) FILTER (WHERE p.k0 IS NOT NULL), 0)::bigint, count(*), count(p.k0), count(*) FILTER (WHERE p.run)
FROM c LEFT JOIN p ON %[8]s) counts, (%[10]s) around`, key, strings.Join(from, ", "), p.From(j.From), where, strings.Join(to, ", "), p.From(j.To), run, strings.Join(on, " AND "), hole, around)
}

// regular tells whether a number stands in a run: of the gaps to the two next lower and the two next higher numbers, among the rows that agree in parts, two that touch are equal. So the ends of 101 to 104 and 201 to 204 count too. Where too few numbers are around it to tell, one neighbour is enough. A numeric holds the gap between any two of bigint.
func regular(n string, parts []string) string {
	n += "::numeric"
	over := " OVER (ORDER BY " + n + ")"
	if len(parts) > 0 {
		over = " OVER (PARTITION BY " + strings.Join(parts, ", ") + " ORDER BY " + n + ")"
	}
	below, above := "lag("+n+")"+over, "lead("+n+")"+over
	return fmt.Sprintf("(%[1]s IS NOT NULL AND coalesce(%[1]s - %[2]s = %[3]s - %[1]s OR %[1]s - %[2]s = %[2]s - lag(%[1]s, 2)%[4]s OR %[3]s - %[1]s = lead(%[1]s, 2)%[4]s - %[3]s, coalesce(%[2]s, %[3]s) IS NOT NULL))", n, below, above, over)
}

// plain is a value as text without blanks around it, capitals and zeros in front.
func plain(v string) string {
	return "nullif(ltrim(upper(trim(" + v + "::text)), '0'), '')"
}
