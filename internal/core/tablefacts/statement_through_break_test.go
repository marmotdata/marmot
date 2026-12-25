package tablefacts

import (
	"strings"
	"testing"
	"time"
)

// Where a statement makes the join itself, it isn't told; where it doesn't, it is.
func TestAJoinIsToldOnlyWhereTheStatementLacksIt(t *testing.T) {
	t.Parallel()
	table := Table{MRN: "mrn://asset/table/postgresql/app.shop.orders", Joins: []KnownJoin{{Table: "app.shop.customers", Columns: []string{"customer_id"}, ToColumns: []string{"id"}}}}
	for _, c := range []struct {
		sql  string
		told bool
	}{
		{"SELECT * FROM shop.orders o JOIN shop.customers c ON o.customer_id = c.id", false},
		{"SELECT * FROM orders o JOIN customers c ON c.id = o.customer_id", false},
		{`SELECT * FROM "shop"."orders" o JOIN "shop"."customers" c ON o."customer_id" = c."id"`, false},
		{"SELECT * FROM app.shop.orders JOIN app.shop.customers ON orders.customer_id = customers.id", false},
		{"SELECT * FROM shop.orders, shop.customers WHERE shop.orders.customer_id = shop.customers.id", false},
		{"SELECT * FROM orders o JOIN customers c ON o.customer_id = c.id WHERE o.note = 'it''s' AND o.id = $1", false},
		{"SELECT * FROM orders o /* a ' b */ JOIN customers c ON o.customer_id = c.id", false},
		{"SELECT 'it''s', $$ a ' b $$ FROM orders o JOIN customers c ON o.customer_id = c.id", false},
		{"SELECT E'it\\'s' FROM orders o JOIN customers c ON o.customer_id = c.id", false},
		{"SELECT 'été €' AS état FROM orders o JOIN customers c ON o.customer_id = c.id", false},
		{"SELECT o.tags::jsonb->>'a', o.x @> '{}' , o.y ? 'k' FROM orders o JOIN customers c ON o.customer_id = c.id WHERE o.id = :id", false},
		{"SELECT * FROM orders o JOIN customers c ON (o.customer_id = c.id)", false},
		{"SELECT * FROM ONLY orders o JOIN customers c ON o.customer_id = c.id", false},
		{"WITH r AS (SELECT * FROM orders WHERE amount > 5) SELECT * FROM r JOIN customers c ON r.customer_id = c.id", false},
		{"SELECT * FROM (SELECT * FROM orders) x JOIN customers c ON x.customer_id = c.id", false},
		{"WITH r AS MATERIALIZED (SELECT * FROM orders), s (customer_id) AS (SELECT customer_id FROM r) SELECT * FROM s JOIN customers c ON s.customer_id = c.id", false},
		{"WITH r AS (SELECT * FROM refunds) SELECT * FROM orders o JOIN r ON r.order_id = o.id JOIN customers c ON r.customer_id = c.id", true},
		{"SELECT * FROM orders o JOIN (SELECT * FROM refunds) x ON x.order_id = o.id JOIN customers c ON x.customer_id = c.id", true},
		{"SELECT * FROM orders o JOIN crm.customers c ON o.customer_id = c.id", true},
		{"SELECT * FROM crm.orders o JOIN shop.customers c ON o.customer_id = c.id", true},
		{"SELECT * FROM orders o JOIN refunds r ON r.order_id = o.id JOIN customers c ON r.customer_id = c.id", true},
		{"SELECT * FROM orders o -- JOIN customers c ON o.customer_id = c.id\nWHERE customer_id > 3", true},
		{"SELECT /* /* nested */ JOIN customers c ON orders.customer_id = c.id */ customer_id FROM orders", true},
		{"SELECT $q$ JOIN customers c ON orders.customer_id = c.id $q$, customer_id FROM orders", true},
		{"SELECT 1 FROM orders o JOIN customers c ON o.customer_id = c.customer_id", true},
	} {
		got := strings.Contains(strings.Join(table.Lines(c.sql, 4000), "\n"), "customers.id")
		if got != c.told {
			t.Errorf("told %v, want %v: %s", got, c.told, c.sql)
		}
	}
	long := "SELECT * FROM orders o JOIN customers c ON o.customer_id = c.id WHERE o.id IN (" + strings.Repeat("'x''y', ", 200000) + "1)"
	s := time.Now()
	table.Lines(long, 4000)
	t.Logf("%d bytes read in %s", len(long), time.Since(s))
}

func TestReadingManyParenthesesTakesTimeThatGrowsWithTheirNumber(t *testing.T) {
	table := Table{MRN: "mrn://asset/table/postgresql/app.shop.orders", Joins: []KnownJoin{{Table: "app.shop.customers", Columns: []string{"customer_id"}, ToColumns: []string{"id"}}}}
	const n = 15_000
	for name, sql := range map[string]string{
		"open":         strings.Repeat("(", 4*n),
		"nested":       "SELECT * FROM " + strings.Repeat("(SELECT * FROM ", n) + "orders" + strings.Repeat(") x", n) + " JOIN customers c ON x.customer_id = c.id",
		"brackets":     "SELECT * FROM orders JOIN customers c ON " + strings.Repeat("(SELECT 1)[", n),
		"balanced":     "SELECT * FROM orders JOIN customers c ON " + strings.Repeat("(", 4*n) + "SELECT 1" + strings.Repeat(")", 4*n),
		"names":        "WITH " + strings.Repeat("r AS (SELECT * FROM orders), ", n) + "z AS (SELECT 1) SELECT * FROM r JOIN customers c ON r.customer_id = c.id",
		"after spaces": "SELECT * FROM orders JOIN customers c ON 1 = 1 " + strings.Repeat("(1)"+strings.Repeat(" ", 20), n),
	} {
		start := time.Now()
		table.Lines(sql, 4000)
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("%s: %d bytes took %s", name, len(sql), took)
		} else {
			t.Log(name, len(sql), took)
		}
	}
}
