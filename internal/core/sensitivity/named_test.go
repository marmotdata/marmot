package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

var named = []string{"mrn://asset/table/postgresql/shop.public.open", "mrn://asset/table/postgresql/shop.public.orders"}

func TestNamesAll(t *testing.T) {
	for _, q := range []string{
		"SELECT v FROM open",
		"select o.v, count(*) n from open o group by o.v having count(*) > 2 order by n desc limit 5;",
		"SELECT DISTINCT v FROM public.open WHERE v IN ('a', 'b') AND v NOT LIKE 'x%' AND NOT v IS NULL",
		"SELECT * FROM open o LEFT OUTER JOIN orders r ON o.id = r.id AND lower(r.kind) = 'a', orders r2 WHERE r.total BETWEEN 1 AND 2",
		"SELECT * FROM open JOIN orders USING (id, kind) CROSS JOIN orders b",
		"SELECT * FROM (open JOIN orders ON open.id = orders.id)",
		"SELECT v FROM open UNION ALL SELECT v FROM orders ORDER BY v",
		"(SELECT v FROM open) EXCEPT (SELECT v FROM orders)",
		"WITH a AS (SELECT id FROM open), b (id) AS (SELECT id FROM a) SELECT count(*) FROM b JOIN a ON a.id = b.id",
		"SELECT v FROM open WHERE EXISTS (SELECT 1 FROM orders WHERE orders.id = open.id)",
		"SELECT (SELECT max(total) FROM orders) AS top, v FROM open",
		"SELECT sum(total) FILTER (WHERE kind = 'a'), row_number() OVER (PARTITION BY kind ORDER BY total DESC) FROM orders",
		"SELECT CASE WHEN total > 10 THEN 'big' ELSE 'small' END size FROM orders",
		"SELECT extract(year FROM placed), CAST(total AS numeric(10, 2)), placed::date FROM orders WHERE placed > now() - interval '7' day",
		"SELECT v FROM open WHERE v IS NOT DISTINCT FROM 'a'",
		"SELECT toStartOfMonth(placed) AS m, countIf(kind = 'a') FROM orders WHERE placed >= today() - 7 GROUP BY m",
		"SELECT DATE_TRUNC(placed, MONTH) AS month, COUNT(*) FROM orders WHERE CONTAINS(LOWER(kind), 'a') GROUP BY month ORDER BY month",
		"SELECT v -- what it's worth\nFROM open",
		"SELECT v FROM `shop.public.open`",
		`SELECT "Some Column" FROM "public"."orders"`,
	} {
		assert.True(t, namesAll(q, named), q)
	}
}

// Each of these reads, or could read, a table called shut that the plan did not name.
func TestNamesAllIsNotCertain(t *testing.T) {
	for _, q := range []string{
		"SELECT v FROM shut",
		"SELECT v FROM open UNION ALL SELECT v FROM shut WHERE 1 = 0",
		"SELECT v FROM open, shut",
		"SELECT v FROM open o JOIN orders r ON o.id = r.id, shut",
		"SELECT v FROM open o JOIN shut s ON o.id = s.id",
		"SELECT v FROM open STRAIGHT_JOIN shut",
		"SELECT v FROM open CROSS APPLY shut",
		"SELECT v FROM (open JOIN shut ON true)",
		"SELECT v FROM ((SELECT v FROM open) UNION (SELECT v FROM shut)) x",
		"SELECT v FROM open WHERE id IN (SELECT id FROM shut)",
		"SELECT v FROM open WHERE id IN shut",
		"SELECT v FROM open WHERE id = ANY (TABLE shut)",
		"SELECT v FROM open UNION ALL TABLE shut",
		"SELECT v, (SELECT max(v) FROM shut) FROM open",
		"SELECT v AS shut FROM open UNION ALL SELECT v FROM shut",
		"SELECT v FROM open shut UNION ALL SELECT v FROM shut",
		"WITH shut AS (SELECT v FROM shut) SELECT v FROM shut",
		"SELECT v FROM (WITH shut AS (SELECT 1 AS v) SELECT v FROM shut) x UNION ALL SELECT v FROM shut",
		"WITH RECURSIVE shut AS (SELECT v FROM open) SELECT v FROM shut",
		"SELECT v FROM other.open",
		"SELECT v FROM public.open UNION ALL SELECT v FROM open",
		`SELECT v FROM open UNION ALL SELECT v FROM "Open"`,
		"SELECT v FROM open UNION ALL SELECT v FROM OPEN",
		"SELECT v FROM open; SELECT v FROM shut",
		"SELECT query_to_xml('select * from shut', true, false, '') FROM open",
		"SELECT v FROM open WHERE leak(1) = 1",
		"SELECT v FROM open, read_csv('shut')",
		"SELECT v FROM open -- ' \n UNION ALL SELECT v FROM shut -- '",
		"SELECT v FROM open --1 UNION\n UNION ALL SELECT v FROM shut",
		"SELECT v FROM open /* /* */ UNION ALL SELECT v FROM shut -- */",
		"SELECT v FROM open WHERE v = '\\' UNION ALL SELECT v FROM shut -- '",
		"SELECT v FROM open WHERE v = $$'$$ UNION ALL SELECT v FROM shut WHERE v = $$'$$",
		"SELECT exists(FROM shut) FROM open",
		"SELECT v FROM open # x\n UNION ALL SELECT v FROM shut",
		"SELECT v FROM [open] UNION ALL SELECT v FROM [shut]",
		"FROM shut", "TABLE shut", "SHOW TABLES", "EXPLAIN SELECT v FROM open", "SELECT 1; DROP TABLE open", "", "SELECT v FROM",
	} {
		assert.False(t, namesAll(q, named), q)
	}
	assert.False(t, namesAll("SELECT v FROM open", nil))
	assert.False(t, namesAll("SELECT v FROM open", []string{"mrn://asset/table/postgresql/a.open", "mrn://asset/table/postgresql/b.open"}), "it may be either")
	for _, view := range []string{"mrn://asset/view/mysql/shop.v", "mrn://view/mysql/shop.v"} {
		assert.False(t, namesAll("SELECT v FROM v", append([]string{view}, named...)), "the plan may have left out a table under it")
		assert.True(t, namesAll("SELECT v FROM open", append([]string{view}, named...)))
	}
}
