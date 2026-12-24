package sqlwitness

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What the independent tester found. Each case failed when it was written.

// TestTesterFalse lists statements with lines that are not true of them and so must not be said.
func TestTesterFalse(t *testing.T) {
	for _, c := range []struct{ why, dialect, text, never string }{
		// Joins
		{"an equality of two tables on the kept side of an outer join holds for no row for sure", "postgresql", "SELECT o.id FROM orders o JOIN customers c ON c.id = o.customer_id LEFT JOIN addresses a ON a.id = o.billing_address_id AND o.tenant_id = c.tenant_id", "join customers(id, tenant_id) = orders(customer_id, tenant_id)"},
		{"the correlated half of the key ties the two as well", "postgresql", "SELECT 1 FROM orders WHERE customer_id IN (SELECT id FROM customers WHERE tenant_id = orders.tenant_id)", "join customers(id) = orders(customer_id)"},
		{"a range in the correlated query ties the two as well", "postgresql", "SELECT 1 FROM orders o WHERE o.customer_id IN (SELECT c.id FROM customers c WHERE c.created_at < o.placed_at)", "join customers(id) = orders(customer_id)"},
		{"the column was renamed, so it is orders.customer_id that is joined", "snowflake", "SELECT 1 FROM (SELECT * RENAME (customer_id AS id, id AS order_id) FROM orders) o JOIN customers c ON c.id = o.id", "join customers(id) = orders(id)"},
		// Conditions
		{"0.4 passes as well", "postgresql", "SELECT id FROM payments WHERE amount::int = 0", "cond payments.amount = 0"},
		{"0.4 does not pass", "postgresql", "SELECT count(*) AS n FROM payments WHERE CAST(amount AS integer) <> 0", "cond payments.amount <> 0"},
		{"any quantity but nought passes, and true is 1", "mysql", "SELECT COUNT(*) AS n FROM order_items WHERE quantity", "cond order_items.quantity = true"},
		{"text is not true", "mysql", "SELECT id FROM orders WHERE status", "cond orders.status = true"},
		{"a cast cut the value short", "postgresql", "SELECT id FROM customers WHERE segment::char(3) = 'ent'", "cond customers.segment = 'ent'"},
		{"a cast cut the value short", "sqlserver", "SELECT id FROM dbo.orders WHERE CAST(status AS varchar(1)) = 'p'", "cond orders.status = 'p'"},
		{"the value was replaced", "bigquery", "SELECT id FROM (SELECT * REPLACE (UPPER(status) AS status) FROM sales.orders) WHERE status = 'PAID'", "cond orders.status = 'PAID'"},
		{"the script made a table of that name", "postgresql", "CREATE TEMP TABLE payments AS SELECT order_id AS id, 'x' AS state FROM refunds; SELECT count(*) AS n FROM payments WHERE state = 'x'", "cond payments.state = 'x'"},
		// Figures of fewer or more rows than told
		{"a sample", "bigquery", "SELECT COUNT(*) AS n FROM sales.users TABLESAMPLE SYSTEM (10 PERCENT) WHERE role = 'admin'", "figure n = COUNT(*) over users where users.role = 'admin'"},
		{"a sample", "snowflake", "SELECT SUM(amount) AS total FROM payments SAMPLE (10)", "figure total = SUM(payments.amount) over payments"},
		{"one partition", "mysql", "SELECT COUNT(*) AS n FROM orders PARTITION (p2026)", "figure n = COUNT(*) over orders"},
		{"every order counts, wherever its customer lives", "postgresql", "SELECT count(*) AS n FROM orders o LEFT JOIN (customers c JOIN addresses a ON a.customer_id = c.id AND a.country = 'DE') ON c.id = o.customer_id", "figure n = COUNT(*) over addresses, customers, orders where addresses.country = 'DE'"},
		{"every customer counts, wherever they bought", "postgresql", "SELECT count(*) AS n FROM orders o JOIN stores s ON s.id = o.store_id AND s.region = 'north' RIGHT JOIN customers c ON c.id = o.customer_id", "figure n = COUNT(*) over customers, orders, stores where stores.region = 'north'"},
		{"every store counts, whatever the day", "postgresql", "SELECT count(*) AS n FROM orders o JOIN calendar k ON k.day = o.placed_at::date AND k.day >= '2026-01-01' RIGHT JOIN stores s ON s.id = o.store_id", "figure n = COUNT(*) over calendar, orders, stores in a period of calendar.day"},
		{"every customer counts, whenever they came", "postgresql", "SELECT count(*) AS n FROM customers c LEFT JOIN orders o ON o.customer_id = c.id AND c.created_at >= '2026-01-01'", "figure n = COUNT(*) over customers, orders in a period of customers.created_at"},
		{"every customer counts, whenever they bought", "postgresql", "SELECT count(DISTINCT c.id) AS people FROM customers c LEFT JOIN orders o ON o.customer_id = c.id AND o.placed_at >= '2026-01-01'", "figure people = COUNT(DISTINCT customers.id) over customers, orders in a period of orders.placed_at"},
		{"every payment is added up, whenever it came", "postgresql", "SELECT sum(p.amount) AS n FROM payments p FULL JOIN refunds r ON r.payment_id = p.id AND p.paid_at >= '2026-01-01'", "figure n = SUM(payments.amount) over payments, refunds in a period of payments.paid_at"},
		{"no row at all", "postgresql", "SELECT count(*) AS n FROM orders WHERE 1 = 0", "figure n = COUNT(*) over orders"},
		// Figures worked out in another way
		{"count(o.*) leaves out customers without an order", "postgresql", "SELECT c.id, count(o.*) AS orders FROM customers c LEFT JOIN orders o ON o.customer_id = c.id GROUP BY c.id", "figure orders = COUNT(*) over customers, orders"},
		{"DESC turns the ninth tenth into the first", "postgresql", "SELECT percentile_cont(0.9) WITHIN GROUP (ORDER BY amount DESC) AS p90 FROM payments", "figure p90 = PERCENTILE_CONT(0.9) WITHIN GROUP (ORDER BY payments.amount) over payments"},
		{"REPLACE made euros of cents", "bigquery", "SELECT SUM(amount_cents) AS s FROM (SELECT * REPLACE (amount_cents / 100 AS amount_cents) FROM sales.orders)", "figure s = SUM(orders.amount_cents) over orders"},
		{"the zone is lost and time zone is no type", "postgresql", "SELECT count(DISTINCT (placed_at AT TIME ZONE 'Europe/Berlin')::date) AS days FROM orders", "figure days = COUNT(DISTINCT CAST(CAST(orders.placed_at AS time zone) AS date)) over orders"},
		{"without became with", "postgresql", "SELECT max(placed_at::timestamp without time zone) AS last_one FROM orders", "figure last_one = MAX(CAST(orders.placed_at AS timestamp with time zone)) over orders"},
		{"two rows of one table read as one, so the gap is nought", "postgresql", "SELECT o1.customer_id, MIN(o2.placed_at - o1.placed_at) AS gap FROM orders o1 JOIN orders o2 ON o2.customer_id = o1.customer_id AND o2.placed_at > o1.placed_at GROUP BY o1.customer_id", "figure gap = MIN(orders.placed_at - orders.placed_at) over orders and more"},
		{"two rows of one table read as one", "postgresql", "SELECT avg(b.mrr - a.mrr) AS change FROM subscriptions a JOIN subscriptions b ON b.customer_id = a.customer_id AND b.started_on = a.ended_on", "figure change = AVG(subscriptions.mrr - subscriptions.mrr) over subscriptions"},
		{"two rows of one table read as one", "postgresql", "SELECT count(*) FILTER (WHERE a.country = b.country) AS same FROM addresses a JOIN addresses b ON a.customer_id = b.customer_id", "figure same = COUNT(*) FILTER (WHERE addresses.country = addresses.country) over addresses"},
		{"no row is both", "sqlserver", "SELECT COUNT(*) AS outsiders FROM dbo.employees e, dbo.employees m WHERE e.manager_id = m.id AND m.department = 'sales' AND e.department <> 'sales'", "figure outsiders = COUNT(*) over employees where employees.department <> 'sales' and employees.department = 'sales'"},
		{"no row is both", "postgresql", "SELECT sum(a.amount_cents) - sum(b.amount_cents) AS growth FROM orders a JOIN orders b ON b.store_id = a.store_id AND a.currency = 'EUR' AND b.currency = 'USD'", "figure growth = SUM(orders.amount_cents) - SUM(orders.amount_cents) over orders where orders.currency = 'EUR' and orders.currency = 'USD'"},
	} {
		assert.NotContains(t, told2lines(read(t, c.dialect, c.text)), c.never, "%s\n%s", c.why, c.text)
	}
}

// TestTesterValues holds values of columns that may not show any, here a customer's number and a birthday.
func TestTesterValues(t *testing.T) {
	for _, c := range []struct{ dialect, expression, value string }{
		{"postgresql", "count(NULLIF(customer_id, 48812))", "48812"},
		{"postgresql", "count(DISTINCT coalesce(customer_id, 48812))", "48812"},
		{"postgresql", "sum(CASE WHEN customer_id = +48812 THEN 1 ELSE 0 END)", "48812"},
		{"postgresql", "sum(CASE WHEN customer_id = abs(48812) THEN 1 ELSE 0 END)", "48812"},
		{"postgresql", "sum(CASE WHEN customer_id = 48812 + 0 THEN 1 ELSE 0 END)", "48812"},
		{"postgresql", "count(*) FILTER (WHERE customer_id - 48812 = 0)", "48812"},
		{"snowflake", "SUM(DECODE(customer_id, 48812, amount_cents, 0))", "48812"},
		{"mysql", "SUM(FIELD(customer_id, 48812, 9921))", "48812"},
		{"postgresql", "count(NULLIF(customer_id, 4.4771e9))", "4.4771e9"},
		{"postgresql", "count(*) FILTER (WHERE make_date(1984, 3, 12) = placed_at)", "1984"},
		{"postgresql", `count(id::"Anna Petrova")`, "petrova"},
	} {
		text := "SELECT " + c.expression + " AS n FROM orders"
		assert.NotContains(t, strings.ToLower(strings.Join(told2lines(read(t, c.dialect, text)), "\n")), c.value, text)
	}
}

// TestTesterCost has texts well inside the bounds whose statements each cost all the steps one may.
func TestTesterCost(t *testing.T) {
	many := strings.Builder{}
	many.WriteString("WITH a0 AS (SELECT * FROM orders)")
	for i := 1; i <= 17; i++ {
		fmt.Fprintf(&many, ",a%d AS (SELECT x.* FROM a%d x,a%d y WHERE x.id>y.id)", i, i-1, i-1)
	}
	many.WriteString(" SELECT count(id) AS s FROM a17;")
	for name, c := range map[string]struct {
		dialect Dialect
		text    string
	}{
		// 7.8 KB took 6.8 s, and a text may hold 50 times as many of them
		"a name worked out from itself": {SQLServer, strings.Repeat("WITH t AS (SELECT date(n) AS n FROM t) SELECT 1 FROM t WHERE n > '2026-01-01';", 100)},
		// 94 KB. A whole megabyte of them took 58 s
		"each WITH reads the last twice": {PostgreSQL, strings.Repeat(many.String(), 100)},
	} {
		start := time.Now()
		shop(t, "postgresql").Read(c.text, c.dialect, Place{})
		assert.Less(t, time.Since(start), 2*time.Second, name)
	}
}

func TestTesterTally(t *testing.T) {
	c := shop(t, "postgresql")
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	add := func(tally *Tally, writer, text string, at time.Time) {
		tally.Add(c.Read(text, PostgreSQL, Place{Name: writer, Writer: writer, At: at}))
	}
	const odd = "SELECT o.id FROM orders o JOIN tickets t ON t.id = o.store_id"
	shapes := []string{odd, odd + " LIMIT 10", "SELECT o.id, t.id FROM orders o JOIN tickets t ON t.id = o.store_id"}
	for name, second := range map[string]string{"nobody known": "", "somebody who opens it once": "bob"} {
		tally := NewTally()
		for _, s := range shapes {
			add(tally, "ann", s, day)
		}
		add(tally, second, odd, day)
		assert.Empty(t, tally.Agreed(DefaultBar).Joins, "one person's odd query in three shapes, run again by %s", name)
	}

	// The share is of at most 1,000 statements, so 250 of 20,000 count as a quarter
	tally := NewTally()
	for i := range 20_000 {
		where := ""
		if i < 250 {
			where = " WHERE currency = 'XXX'"
		}
		add(tally, []string{"ann", "bob"}[i%2], fmt.Sprintf("SELECT id AS a%d FROM orders%s", i, where), day)
	}
	assert.Empty(t, tally.Agreed(DefaultBar).Conditions, "one statement in eighty is no fifth")

	// Statements that differ in a value alone are one
	want := c.Read("SELECT id FROM orders WHERE store_id = 5", PostgreSQL, Place{}).Said[0].Print
	for _, value := range []string{"-5", "+5", "NULL", "DATE '2026-01-01'"} {
		assert.Equal(t, want, c.Read("SELECT id FROM orders WHERE store_id = "+value, PostgreSQL, Place{}).Said[0].Print, value)
	}

	// A statement without a day does not make the oldest one of the year 1
	tally = NewTally()
	add(tally, "ann", odd, day)
	add(tally, "bob", odd, time.Time{})
	got := tally.Agreed(Bar{}).Joins
	require.Len(t, got, 1)
	assert.Equal(t, day, got[0].First)
}
