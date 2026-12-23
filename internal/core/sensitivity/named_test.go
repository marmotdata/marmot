package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

var named = []string{"mrn://asset/table/postgresql/shop.public.open", "mrn://asset/table/postgresql/shop.public.orders"}

func unset(string) (string, bool) { return "", false }

// namesOnly is namesAll for tables whose own names are not known.
func namesOnly(statement string, mrns []string, setting func(string) (string, bool)) bool {
	var tables []Asset
	for _, id := range mrns {
		tables = append(tables, Asset{MRN: id})
	}
	return namesAll(statement, tables, setting)
}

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
		assert.True(t, namesOnly(q, named, unset), q)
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
		assert.False(t, namesOnly(q, named, unset), q)
	}
	assert.False(t, namesOnly("SELECT v FROM open", nil, unset))
	assert.False(t, namesOnly("SELECT v FROM open", []string{"mrn://asset/table/postgresql/a.open", "mrn://asset/table/postgresql/b.open"}, unset), "it may be either")
	for _, view := range []string{"mrn://asset/view/mysql/shop.v", "mrn://view/mysql/shop.v"} {
		assert.False(t, namesOnly("SELECT v FROM v", append([]string{view}, named...), unset), "the plan may have left out a table under it")
		assert.True(t, namesOnly("SELECT v FROM open", append([]string{view}, named...), unset))
	}
}

// A view can carry the name of a table in another schema, and a plan names only what is under it. So a name without its schema counts only when the source fills in that very one.
func TestNamesAllKnowsWhatASourceFillsIn(t *testing.T) {
	const at = "mrn://asset/table/"
	for _, c := range []struct {
		table, from string
		set         map[string]string
		want        bool
	}{
		{"duckdb/x.main.open", "open", nil, true},
		{"duckdb/x.raw.open", "open", nil, false},
		{"duckdb/x.raw.open", "raw.open", nil, true},
		{"postgresql@eu/shop.public.open", "open", nil, true},
		{"postgresql/shop.raw.open", "open", nil, false},
		{"sqlite/shop.open", "open", nil, true},
		{"mysql/shop.open", "open", map[string]string{"database": "Shop"}, true},
		{"mysql/raw.open", "open", map[string]string{"database": "shop"}, false},
		{"mysql/raw.open", "raw.open", map[string]string{"database": "shop"}, true},
		{"mysql/shop.open", "open", nil, false},
		{"mariadb/shop.open", "open", map[string]string{"database": "shop"}, true},
		{"mariadb/reporting.open", "open", map[string]string{"database": "shop", "query_database": "reporting"}, true},
		{"mariadb/shop.open", "open", map[string]string{"database": "shop", "query_database": "reporting"}, false},
		{"mysql/shop.open", "Shop.open", map[string]string{"database": "Shop"}, true},
		{"clickhouse/default.open", "open", map[string]string{}, true},
		{"clickhouse/default.open", "open", nil, false},
		{"clickhouse/default.open", "open", map[string]string{"database": "shop"}, false},
		{"sql-server/shop.dbo.open", "open", map[string]string{"query_database": "shop"}, true},
		{"sql-server/raw.dbo.open", "dbo.open", map[string]string{"query_database": "shop"}, false},
		{"sql-server/shop.dbo.open", "shop.dbo.open", nil, true},
		{"bigquery/acme.sales.open", "sales.open", map[string]string{"project_id": "acme"}, true},
		{"bigquery/other.sales.open", "sales.open", map[string]string{"project_id": "acme"}, false},
		{"snowflake/shop.public.open", "public.open", nil, false},
		{"snowflake/shop.public.open", "shop.public.open", nil, true},
		{"trino/lake.sales.open", "open", nil, false},
	} {
		setting := func(key string) (string, bool) { v := c.set[key]; return v, c.set != nil }
		assert.Equal(t, c.want, namesOnly("SELECT v FROM "+c.from, []string{at + c.table}, setting), "%s from %s with %v", c.from, c.table, c.set)
	}
}

// Beside the table Bills, bills can be a view over it and over more.
func TestNamesAllKnowsATableByItsOwnName(t *testing.T) {
	setting := func(string) (string, bool) { return "shop", true }
	for provider, want := range map[string]bool{"mysql": false, "clickhouse": false, "postgresql": true} {
		bills := []Asset{{MRN: "mrn://asset/table/" + provider + "/shop.bills", Name: "Bills"}}
		assert.True(t, namesAll("SELECT v FROM Bills", bills, setting), provider)
		assert.True(t, namesAll("SELECT v FROM `shop`.`Bills`", bills, setting), provider)
		assert.Equal(t, want, namesAll("SELECT v FROM bills", bills, setting), provider)
	}
}

// A name without quotes means the one its source folds it to.
func TestNamesAllFoldsANameWithoutQuotes(t *testing.T) {

	for _, c := range []struct {
		provider, name, from string
		want                 bool
	}{
		{"snowflake", "ORDERS", "shop.public.orders", true},
		{"snowflake", "ORDERS", `SHOP.PUBLIC."ORDERS"`, true},
		{"snowflake", "ORDERS", `shop.public."orders"`, false},
		{"snowflake", "orders", "shop.public.orders", false},
		{"cockroachdb", "orders", "Orders", true},
		{"cockroachdb", "Orders", "Orders", false},
		{"cockroachdb", "Orders", `public."Orders"`, true},
	} {
		tables := []Asset{{MRN: "mrn://asset/table/" + c.provider + "/shop.public.orders", Name: c.name}}
		assert.Equal(t, c.want, namesAll("SELECT v FROM "+c.from, tables, unset), "%s: %s for %s", c.provider, c.from, c.name)
	}
}

// Each of several statements is read as strictly as one alone, and what WITH names in one means nothing in the next.
func TestNamesAllReadsSeveralStatements(t *testing.T) {
	for statement, want := range map[string]bool{
		"SELECT count(*) FROM open WHERE v = 'x'\n;\nSELECT v, count(*) FROM open GROUP BY v": true,
		"SELECT v FROM open -- all\n;\nSELECT v FROM orders":                                  true,
		"SELECT v FROM open;\n;\nSELECT v FROM open;":                                         true,
		"WITH a AS (SELECT v FROM open) SELECT v FROM a; SELECT v FROM open":                  true,
		"SELECT v FROM open; SELECT v FROM shut":                                              false,
		"WITH shut AS (SELECT v FROM open) SELECT v FROM shut; SELECT v FROM shut":            false,
		"SELECT v FROM open; SELECT v FROM OPEN":                                              false,
		"SELECT v FROM open; TABLE open":                                                      false,
		"SELECT v FROM open SELECT v FROM open":                                               false,
		";":                                                                                   false,
	} {
		assert.Equal(t, want, namesOnly(statement, named, unset), statement)
	}
}
