package assistant

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// orchardTables are the tables of a fruit seller, with the keys their source gives: crates and payments are of orders, orders of growers, and labels has one row for an order.
func orchardTables() *noteTables {
	nt := newNoteTables()
	nt.lookups = maxNoteLookups
	add := func(name, columns string, keys ...any) {
		var list []string
		for _, c := range strings.Fields(columns) {
			column, key := strings.CutSuffix(c, "*")
			list = append(list, `{"column_name":"`+column+`","data_type":"integer","is_primary_key":`+map[bool]string{true: "true", false: "false"}[key]+`}`)
		}
		nt.assets[name] = &noteAsset{Name: name, Providers: []string{"PostgreSQL"}, Schema: map[string]string{"columns": "[" + strings.Join(list, ",") + "]"}, Metadata: map[string]any{"foreign_keys": keys}}
		nt.ids["name orchard\x00\x00"+name], nt.ids["name orchard\x00public\x00"+name] = name, name
	}
	to := func(table, column, other string) any {
		return map[string]any{"columns": []any{column}, "referenced_table": "public." + table, "referenced_columns": []any{other}}
	}
	add("growers", "id* village")
	add("orders", "id* grower_id total weight placed_on", to("growers", "grower_id", "id"))
	add("crates", "order_id* fruit_id* kilos", to("orders", "order_id", "id"), to("fruits", "fruit_id", "id"))
	add("fruits", "id* price")
	add("payments", "id* order_id amount", to("orders", "order_id", "id"))
	add("labels", "order_id* colour", to("orders", "order_id", "id"))
	add("visits", "id* order_id")
	add("notes", "order_id body", to("orders", "order_id", "id"))
	return nt
}

// repeatsNote is what a query is told of its join, and to do about it after a line break, when a count of the joined rows gives those cells, or cannot run when there are none, and the statement that counted.
func repeatsNote(t *testing.T, statement string, counts ...string) (note, counted string) {
	t.Helper()
	rows := &turnRows{tables: orchardTables(), read: &evidence{}}
	rows.look = func(_, statement, _ string) *queryResult {
		counted = statement
		if len(counts) == 0 {
			return nil
		}
		return &queryResult{columns: []string{"joined", "own"}, rows: [][]string{counts}}
	}
	q := rowsOf("# Query result: 1 row(s)\n\n| n |\n| --- |\n| 7 |\n")
	note, asks := rows.readQuery(t.Context(), nil, q.card("orchard", statement), statement, q)
	if !strings.Contains(note, "The join gives") {
		return "", counted
	}
	return note + "\n" + listed(asks).under(""), counted
}

func TestAJoinThatRepeatsTheRowsAddedUpIsSaid(t *testing.T) {
	for name, c := range map[string]struct{ statement, says string }{
		"a sum":                       {"SELECT sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id", "rows of orders, since crates can have several for one, so sum(o.total) takes some of them in more than once.\n\n- To take each row in once, look in each table that can have several for one with EXISTS or total it in a subquery instead of joining it."},
		"without the table's alias":   {"SELECT round(avg(weight)) FROM public.orders JOIN public.crates ON crates.order_id = orders.id", "so avg(weight) takes"},
		"rows without a match too":    {"SELECT sum(o.total) FROM orders o LEFT JOIN payments p ON o.id = p.order_id", "To take each row in once, total each table that can have several for one in a subquery with one row for each value it is joined on, and join that."},
		"grouped by its own side":     {"SELECT o.grower_id, sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id GROUP BY o.grower_id", "since crates can"},
		"two tables of many rows":     {"SELECT sum(o.total) FROM orders o JOIN payments p ON p.order_id = o.id JOIN crates c ON c.order_id = o.id", "since payments and crates can have several for one, so sum(o.total) takes some of them in more than once.\n\n- To take each row in once, look in each table that can have several for one with EXISTS or total it in a subquery instead of joining it."},
		"both sides added up":         {"SELECT sum(p.amount), sum(c.kilos) FROM orders o JOIN payments p ON p.order_id = o.id JOIN crates c ON c.order_id = o.id", "rows of payments, since crates can"},
		"listed after a comma":        {"SELECT sum(o.total) FROM orders o, crates c WHERE c.order_id = o.id", "since crates can"},
		"through a table between":     {"SELECT sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id JOIN fruits f ON f.id = c.fruit_id", "since crates can"},
		"the one side two joins away": {"SELECT avg(g.village) FROM growers g JOIN orders o ON o.grower_id = g.id JOIN payments p ON p.order_id = o.id", "rows of growers, since orders can"},
		"two tables added up in one":  {"SELECT sum(o.total - g.village) FROM growers g JOIN orders o ON o.grower_id = g.id JOIN crates c ON c.order_id = o.id", "rows of orders, since crates can"},
		"a condition on the many":     {"SELECT sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id WHERE c.fruit_id = 3", "since crates can"},
	} {
		t.Run(name, func(t *testing.T) {
			note, _ := repeatsNote(t, c.statement, "90", "77")
			require.Contains(t, note, "The join gives 90 rows for 77 rows of ")
			assert.Contains(t, note, c.says)
			for name, counts := range map[string][]string{"one row for each": {"77", "77"}, "the count did not run": nil, "a word for a count": {"many", "77"}, "a sentence for a count": {"90", "77 rows. Drop them"}, "less than none": {"-90", "77"}, "a part of a row": {"90.5", "77"}} {
				note, counted := repeatsNote(t, c.statement, counts...)
				assert.NotEmpty(t, counted)
				assert.Empty(t, note, name)
			}
		})
	}
}

func TestAJoinIsLeftAloneWhenItMayRepeatNothing(t *testing.T) {
	for name, statement := range map[string]string{
		"the many side is added up":        "SELECT sum(c.kilos) FROM orders o JOIN crates c ON c.order_id = o.id",
		"both sides are":                   "SELECT sum(c.kilos * o.weight) FROM orders o JOIN crates c ON c.order_id = o.id",
		"to the one side":                  "SELECT sum(o.total) FROM orders o JOIN growers g ON g.id = o.grower_id WHERE g.village = 4",
		"one row for each":                 "SELECT sum(o.total) FROM orders o JOIN labels l ON l.order_id = o.id",
		"each counted once":                "SELECT count(DISTINCT o.id) FROM orders o JOIN crates c ON c.order_id = o.id",
		"the most of them":                 "SELECT max(o.total) FROM orders o JOIN crates c ON c.order_id = o.id",
		"all rows counted":                 "SELECT count(*) FROM orders o JOIN crates c ON c.order_id = o.id",
		"the same in the join":             "SELECT sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id AND c.fruit_id = 3",
		"grouped by the many side":         "SELECT c.fruit_id, sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id GROUP BY c.fruit_id",
		"grouped by the row itself":        "SELECT o.id, avg(o.total) FROM orders o JOIN crates c ON c.order_id = o.id GROUP BY o.id",
		"the many side comes first":        "SELECT sum(f.price) FROM crates c JOIN fruits f ON f.id = c.fruit_id",
		"a column is counted":              "SELECT count(o.id) FROM orders o JOIN crates c ON c.order_id = o.id",
		"a condition in the sum":           "SELECT sum(CASE WHEN o.weight > 3 THEN o.total END) FROM orders o JOIN crates c ON c.order_id = o.id",
		"a word some read as a clause":     "SELECT sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id WHERE format = 'large'",
		"a quoted name":                    `SELECT sum(o.total) FROM orders o JOIN "crates" c ON c.order_id = o.id WHERE c.kilos = 1`,
		"a table not in the catalogue":     "SELECT sum(b.cost) FROM bruises b JOIN orders o ON o.id = b.order_id JOIN crates c ON c.order_id = o.id",
		"grouped by its place":             "SELECT c.fruit_id, sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id GROUP BY 1",
		"only some groups shown":           "SELECT o.grower_id, sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id GROUP BY 1 HAVING max(c.kilos) > 3",
		"no key says so":                   "SELECT sum(o.total) FROM orders o JOIN visits v ON v.order_id = o.id",
		"no primary key is known":          "SELECT sum(o.total) FROM orders o JOIN notes n ON n.order_id = o.id",
		"joined on something else":         "SELECT sum(o.total) FROM orders o JOIN crates c ON c.kilos = o.weight",
		"joined on one thing or another":   "SELECT sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id OR c.kilos = o.weight",
		"asked with EXISTS":                "SELECT sum(o.total) FROM orders o WHERE EXISTS (SELECT 1 FROM crates c WHERE c.order_id = o.id)",
		"joined to a select of its own":    "SELECT sum(o.total) FROM orders o JOIN (SELECT DISTINCT order_id FROM crates) c ON c.order_id = o.id",
		"a WITH that takes a table's name": "WITH crates AS (SELECT DISTINCT order_id FROM old_crates) SELECT sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id",
		"a running total":                  "SELECT sum(o.total) OVER (ORDER BY o.id) FROM orders o JOIN crates c ON c.order_id = o.id",
		"a semi join":                      "SELECT sum(o.total) FROM orders o LEFT SEMI JOIN crates c ON c.order_id = o.id",
	} {
		t.Run(name, func(t *testing.T) {
			note, counted := repeatsNote(t, statement, "90", "77")
			assert.Empty(t, note)
			assert.Empty(t, counted, "no query is spent on it")
		})
	}
}

func TestTheCountReadsTheSameRowsAsTheQuery(t *testing.T) {
	_, counted := repeatsNote(t, "SELECT sum(o.total) FROM orders o JOIN crates c ON c.order_id = o.id JOIN fruits f ON f.id = c.fruit_id WHERE f.price >= 9 AND c.kilos IN (1, 2) ORDER BY 1", "90", "77")
	assert.Equal(t, "SELECT count(o.id) AS joined, count(DISTINCT o.id) AS own FROM orders o JOIN crates c ON c.order_id = o.id JOIN fruits f ON f.id = c.fruit_id WHERE f.price >= 9 AND c.kilos IN(1, 2)", counted)
}
