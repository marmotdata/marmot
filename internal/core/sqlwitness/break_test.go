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
	} {
		assert.NotContains(t, told2lines(read(t, c.dialect, c.text)), c.never, "%s\n%s", c.why, c.text)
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
