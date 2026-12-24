package sqlwitness

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// What the second independent tester found. Each case failed when it was written.

// TestTester2False lists statements with lines that are not true of them and so must not be said.
func TestTester2False(t *testing.T) {
	for _, c := range []struct{ why, dialect, text, never string }{
		// Another table of the same name
		{"the worksheet works in another schema of the same database", "snowflake", "use schema analytics.staging; select count(*) as n from orders", "figure n = COUNT(*) over orders"},
		{"the worksheet works in another database", "snowflake", "use database analytics_dev; use schema sales; select count(*) as n from orders", "figure n = COUNT(*) over orders"},
		{"SET LOCAL sets the schema as well", "postgresql", "SET LOCAL search_path TO archive; SELECT count(*) AS n FROM orders", "figure n = COUNT(*) over orders"},
		{"USE without a semicolon: orders is taken for a schema", "sqlserver", "USE Archive\nSELECT id FROM dbo.orders;\nSELECT COUNT(*) AS n FROM dbo.orders", "figure n = COUNT(*) over orders"},
		{"the script made a table of that name", "snowflake", "create or replace temporary table orders (id int); insert into orders select id from old_orders; select count(*) as n from orders", "figure n = COUNT(*) over orders"},
		{"the script made a table of that name", "postgresql", "CREATE LOCAL TEMPORARY TABLE payments (amount numeric); SELECT sum(amount) AS s FROM payments", "figure s = SUM(payments.amount) over payments"},
		{"the script made a table of that name", "postgresql", "SELECT * INTO TEMP TABLE payments FROM archive.payments; SELECT sum(amount) AS s FROM payments", "figure s = SUM(payments.amount) over payments"},
		// Conditions on what is left after a choice of rows, which the other rows read did not meet
		{"only the last order is asked for its status", "sqlserver", "SELECT c.id FROM dbo.customers c CROSS APPLY (SELECT TOP (1) o.status FROM dbo.orders o WHERE o.customer_id = c.id ORDER BY o.placed_at DESC) x WHERE x.status = 'cancelled'", "cond orders.status = 'cancelled'"},
		{"only the last subscription is asked", "postgresql", "SELECT customer_id FROM (SELECT DISTINCT ON (customer_id) customer_id, status FROM subscriptions ORDER BY customer_id, started_on DESC) x WHERE x.status = 'cancelled'", "cond subscriptions.status = 'cancelled'"},
		{"only the last subscription is asked", "snowflake", "select customer_id from (select customer_id, status, row_number() over (partition by customer_id order by started_on desc) rn from subscriptions) where rn = 1 and status = 'cancelled'", "cond subscriptions.status = 'cancelled'"},
		{"the newest hundred were taken first", "postgresql", "SELECT * FROM (SELECT * FROM orders ORDER BY placed_at DESC LIMIT 100) x WHERE status = 'paid'", "cond orders.status = 'paid'"},
		// Rows that are not wanted, as in LEFT JOIN orders o ON … AND o.status = 'paid' WHERE o.id IS NULL, of which nothing is said
		{"customers without a paid order", "postgresql", "SELECT c.id FROM customers c LEFT JOIN (SELECT customer_id FROM orders WHERE status = 'paid') p ON p.customer_id = c.id WHERE p.customer_id IS NULL", "cond orders.status = 'paid'"},
		{"customers without a paid order", "postgresql", "WITH paid AS (SELECT customer_id FROM orders WHERE status = 'paid') SELECT c.id FROM customers c LEFT JOIN paid p ON p.customer_id = c.id WHERE p.customer_id IS NULL", "cond orders.status = 'paid'"},
		{"customers without a paid order", "postgresql", "WITH paid AS (SELECT customer_id FROM orders WHERE status = 'paid') SELECT c.id FROM customers c WHERE NOT EXISTS (SELECT 1 FROM paid p WHERE p.customer_id = c.id)", "cond orders.status = 'paid'"},
		{"customers without a paid order", "bigquery", "SELECT id FROM sales.customers c WHERE EXISTS (SELECT 1 FROM sales.orders o WHERE o.customer_id = c.id AND o.status = 'paid') = FALSE", "cond orders.status = 'paid'"},
		// Figures of fewer or more rows than told
		{"Sundays alone are no period but a condition", "postgresql", "SELECT count(*) AS n FROM orders WHERE extract(dow FROM placed_at) = 0", "figure n = COUNT(*) over orders in a period of orders.placed_at"},
		{"evenings alone are no period but a condition", "mysql", "SELECT COUNT(*) AS n FROM orders WHERE HOUR(placed_at) >= 18", "figure n = COUNT(*) over orders in a period of orders.placed_at"},
		{"evenings alone are no period but a condition", "postgresql", "SELECT count(*) AS n FROM orders WHERE placed_at::time >= '18:00'", "figure n = COUNT(*) over orders in a period of orders.placed_at"},
		{"unnest gives each refund as often as it has reasons", "postgresql", "SELECT sum(amount) AS s FROM (SELECT amount, unnest(string_to_array(reason, ',')) AS r FROM refunds) x", "figure s = SUM(refunds.amount) over refunds"},
		{"the rows are those of an hour ago", "snowflake", "select count(*) as n from orders at(offset => -3600)", "figure n = COUNT(*) over orders"},
		{"the rows are those before a statement", "snowflake", "select count(*) as n from orders before(statement => '8e5d0ca9-005e-44e6-b858-a8f5b37c5726')", "figure n = COUNT(*) over orders"},
		// Figures worked out in another way
		{"the style is lost, without which seven letters are no month", "sqlserver", "SELECT COUNT(DISTINCT CONVERT(char(7), placed_at, 126)) AS months FROM dbo.orders", "figure months = COUNT(DISTINCT CAST(orders.placed_at AS char(7))) over orders"},
		{"the format is lost, so moments are counted and no months", "bigquery", "SELECT COUNT(DISTINCT CAST(placed_at AS STRING FORMAT 'YYYY-MM')) AS months FROM sales.orders", "figure months = COUNT(DISTINCT CAST(orders.placed_at AS string)) over orders"},
		{"the collation is lost, which tells capitals apart", "mysql", "SELECT COUNT(DISTINCT p.name COLLATE utf8mb4_bin) AS names FROM products p", "figure names = COUNT(DISTINCT products.name) over products"},
		{"-- starts a comment", "postgresql", "SELECT sum(- -amount) AS s FROM payments", "figure s = SUM(--payments.amount) over payments"},
	} {
		assert.NotContains(t, told2lines(read(t, c.dialect, c.text)), c.never, "%s\n%s", c.why, c.text)
	}
}

// TestTester2Values holds a customer's number, which may not be shown.
func TestTester2Values(t *testing.T) {
	for _, filter := range []string{"customer_id = 48812 * 1", "customer_id = round(48812)", "customer_id = trunc(48812)", "customer_id % 48812 = 0"} {
		text := "SELECT count(*) FILTER (WHERE " + filter + ") AS n FROM orders"
		assert.NotContains(t, strings.Join(told2lines(read(t, "postgresql", text)), "\n"), "48812", text)
	}
}

// TestTester2Lost has statements met every day of which nothing, or not the main thing, is said.
func TestTester2Lost(t *testing.T) {
	for _, c := range []struct{ why, dialect, text, want string }{
		{"dbt's own style guide names the last step final", "postgresql", "with final as (select id from {{ ref('orders') }} where status = 'paid') select * from final", "cond orders.status = 'paid'"},
		{"dbt puts brackets around a model on Snowflake", "snowflake", "create or replace transient table marts.x as (with a as (select id from orders where status = 'paid') select * from a);", "cond orders.status = 'paid'"},
		{"PostgreSQL writes every view with IN so", "postgresql", "SELECT id FROM orders WHERE ((status)::text = ANY (ARRAY['paid'::text, 'shipped'::text]))", "cond orders.status IN ('paid', 'shipped')"},
		{"WITH SCHEMABINDING is no query", "sqlserver", "CREATE VIEW dbo.v WITH SCHEMABINDING AS SELECT o.id FROM dbo.orders o WHERE o.status = 'paid'", "cond orders.status = 'paid'"},
		{"(nolock) without WITH", "sqlserver", "SELECT o.id FROM orders o (nolock) WHERE o.status = 'paid'", "cond orders.status = 'paid'"},
		{"T-SQL without semicolons", "sqlserver", "DECLARE @d date = '2026-11-01'\nSELECT COUNT(*) AS n FROM dbo.tickets WHERE closed_at >= @d", "figure n = COUNT(*) over tickets in a period of tickets.closed_at"},
	} {
		assert.Contains(t, told2lines(read(t, c.dialect, c.text)), c.want, "%s\n%s", c.why, c.text)
	}
}

func TestTester2Cost(t *testing.T) {
	// 33 KB. 60 KB kept 434 MB, since each figure holds all the conditions again, and a text may have ten of them
	b := strings.Builder{}
	b.WriteString("SELECT ")
	for i := range 800 {
		fmt.Fprintf(&b, "count(*) a%d,", i)
	}
	b.WriteString("count(id) z FROM orders WHERE status<>'x'")
	for i := range 1200 {
		fmt.Fprintf(&b, " AND status<>'%d'", i)
	}
	c := shop(t, "postgresql")
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	r := c.Read(b.String(), PostgreSQL, Place{})
	runtime.GC()
	runtime.ReadMemStats(&after)
	assert.Less(t, (int64(after.HeapAlloc)-int64(before.HeapAlloc))>>20, int64(32), "MB kept of one statement of %d KB", b.Len()>>10)
	runtime.KeepAlive(r)

	// 540 KB. Every table is looked for in all the names behind USE
	text := "USE a " + strings.Repeat("x ", 90_000) + ";" + strings.Repeat("SELECT 1 FROM orders a"+strings.Repeat(",orders", 99)+";", 500)
	start := time.Now()
	c.Read(text, PostgreSQL, Place{})
	assert.Less(t, time.Since(start), 2*time.Second, "USE with many names")
}

func TestTester2Tally(t *testing.T) {
	c := shop(t, "postgresql")
	add := func(tally *Tally, writer, text string) {
		tally.Add(c.Read(text, PostgreSQL, Place{Name: writer, Writer: writer}))
	}
	const odd = "SELECT o.id FROM orders o JOIN tickets t ON t.id = o.store_id"

	// A source that does not know who wrote a statement is no second person
	tally := NewTally()
	add(tally, "ann", odd)
	add(tally, "ann", odd+" LIMIT 10")
	add(tally, "", odd+" ORDER BY 1")
	assert.Empty(t, tally.Agreed(DefaultBar).Joins, "ann's odd query, once from a file that names nobody")

	// One job that names its table anew each night is one statement
	tally = NewTally()
	for i := range 200 {
		add(tally, "etl", fmt.Sprintf("CREATE TEMP TABLE tmp_%d AS SELECT id FROM orders WHERE currency = 'XXX'", i))
	}
	add(tally, "bob", "SELECT id FROM orders WHERE currency = 'XXX'")
	for i := range 100 {
		add(tally, fmt.Sprint("p", i%10), fmt.Sprintf("SELECT id AS a%d FROM orders", i))
	}
	assert.Empty(t, tally.Agreed(DefaultBar).Conditions, "two statements of a hundred and two")

	// Two conditions on one column are no drop-down
	tally = NewTally()
	for i, writer := range []string{"ann", "bob", "eve"} {
		add(tally, writer, fmt.Sprintf("SELECT id AS x%d FROM orders WHERE status <> 'cancelled' AND status <> 'draft'", i))
	}
	assert.Len(t, tally.Agreed(DefaultBar).Conditions, 2, "all three say both")

	// Ann wrote two and Bob one, and that Bob ran hers too takes nothing from her
	tally = NewTally()
	const good = " FROM orders o JOIN customers c ON c.id = o.customer_id"
	add(tally, "ann", "SELECT o.id"+good)
	add(tally, "ann", "SELECT c.id"+good)
	add(tally, "bob", "SELECT o.id"+good)
	add(tally, "bob", "SELECT c.id"+good)
	add(tally, "bob", "SELECT c.country"+good)
	assert.Len(t, tally.Agreed(DefaultBar).Joins, 1, "two people wrote three statements")
}
