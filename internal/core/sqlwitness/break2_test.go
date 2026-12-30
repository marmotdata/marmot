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
	} {
		assert.NotContains(t, told2lines(read(t, c.dialect, c.text)), c.never, "%s\n%s", c.why, c.text)
	}
}

// TestTester2Lost has statements met every day of which nothing, or not the main thing, is said.
func TestTester2Lost(t *testing.T) {
	for _, c := range []struct{ why, dialect, text, want string }{
		{"dbt's own style guide names the last step final", "postgresql", "with final as (select id from {{ ref('orders') }} where status = 'paid') select * from final", "cond orders.status = 'paid'"},
		{"dbt puts brackets around a model on Snowflake", "snowflake", "create or replace transient table marts.x as (with a as (select id from orders where status = 'paid') select * from a);", "cond orders.status = 'paid'"},
		{"PostgreSQL writes every view with IN so", "postgresql", "SELECT id FROM orders WHERE ((status)::text = ANY (ARRAY['paid'::text, 'shipped'::text]))", "cond orders.status IN ('paid', 'shipped')"},
		{"WITH SCHEMABINDING is no query", "sqlserver", "CREATE VIEW dbo.v WITH SCHEMABINDING AS SELECT o.id FROM dbo.orders o WHERE o.status = 'paid'", "cond orders.status = 'paid'"},
		{"T-SQL without semicolons", "sqlserver", "DECLARE @d date = '2026-11-01'\nDECLARE @n int = (SELECT 1)\nSELECT t.id FROM dbo.tickets t WHERE t.closed_at >= @d AND t.status = 'closed'", "cond tickets.status = 'closed'"},
		{"programs write IS NOT NULL so", "postgresql", "SELECT id FROM tickets WHERE NOT closed_at IS NULL", "cond tickets.closed_at IS NOT NULL"},
		{"(nolock) without WITH", "sqlserver", "SELECT o.id FROM orders o (nolock) WHERE o.status = 'paid'", "cond orders.status = 'paid'"},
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
	assert.Less(t, after.HeapAlloc, before.HeapAlloc+32<<20, "bytes in use after one statement of %d KB, of which it may keep 32 MB", b.Len()>>10)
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
