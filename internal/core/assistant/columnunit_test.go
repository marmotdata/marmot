package assistant

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStatedUnit(t *testing.T) {
	for _, c := range []struct{ name, description, want string }{
		{"total_eur", "", "EUR"},
		{"totalUsd", "", "USD"},
		{"total", "Order total in EUR, including VAT.", "EUR"},
		{"total", "Order total (GBP)", "GBP"},
		{"total", "What was paid, in euros", "EUR"},
		{"total", "Paid in dollars", "dollars"},
		{"weight", "Weight in kg", "kg"},
		{"took_ms", "", "ms"},
		{"amount_cents", "", "cents"},
		{"amount_eur_cents", "", "cents"},
		{"total_eur", "Total in EUR", "EUR"},
		// Nothing certain
		{"total", "", ""},
		{"eur", "", ""},
		{"total_eur", "In cents", ""},
		{"total", "Total in the order's currency, such as EUR", ""},
		{"total", "Total in thousands of EUR", ""},
		{"total", "In EUR or USD", ""},
		{"total", "Converted from USD, in EUR (USD before 2020), (USD)", ""},
		{"total", "Number of invoices in EUR", ""},
		{"price", "Price in EUR per kg", ""},
		{"amount_all", "", ""},
		{"gbp_to_eur", "", ""},
		{"fx_rate_eur", "", ""},
		{"total_k_eur", "", ""},
		{"discount_pct", "Discount in percent", ""},
		{"updated", "Updated in seconds after the scan", ""},
		// The description says the value is not in plain units, whatever the name says
		{"total_eur", "Order total in thousands of EUR", ""},
		{"amount_usd", "Amount in the smallest currency unit", ""},
		{"amount_usd", "Amount in minor units", ""},
		{"total_eur", "Order total in euro cents", ""},
		{"total_eur", "Total in the order's local currency", ""},
		{"revenue_usd", "Revenue in millions", ""},
		{"amount_usd", "USD x 100", ""},
		// Points in time, not lengths
		{"created_at_ms", "", ""},
		{"timestamp_ms", "", ""},
		{"time_ms", "", ""},
		{"updated_seconds", "", ""},
		{"scanned_ms", "When it was scanned, in epoch milliseconds", ""},
		{"response_time_ms", "", "ms"},
		{"delay_days", "Days after the date promised", "d"},
	} {
		assert.Equal(t, c.want, statedUnit(StatedColumn{Name: c.name, Description: c.description}, false), "%s: %s", c.name, c.description)
	}
	assert.Empty(t, statedUnit(StatedColumn{Name: "total", Description: "Total in EUR"}, true), "each row has its own currency")
	assert.Equal(t, "EUR", statedUnit(StatedColumn{Name: "total_eur"}, true))
}

func TestColumnUnits(t *testing.T) {
	orders := []StatedColumn{{Name: "id"}, {Name: "total", Description: "In EUR"}, {Name: "qty"}, {Name: "city"}, {Name: "fee_usd"}}
	refunds := []StatedColumn{{Name: "total", Description: "In GBP"}, {Name: "order_id"}}
	for _, c := range []struct {
		statement string
		columns   []string
		want      []string
	}{
		{"SELECT sum(total) AS revenue FROM orders", []string{"revenue"}, []string{"EUR"}},
		{"SELECT round(sum(o.total)::numeric(12,2), 2) revenue FROM orders o", []string{"revenue"}, []string{"EUR"}},
		{"SELECT COALESCE(SUM(total), 0) FROM orders", []string{"coalesce"}, []string{"EUR"}},
		{"SELECT CAST(avg(total) AS numeric) AS a FROM orders", []string{"a"}, []string{"EUR"}},
		{"SELECT city, sum(total) AS revenue, sum(fee_usd) FROM orders GROUP BY city", []string{"city", "revenue", "sum"}, []string{"", "EUR", "USD"}},
		{"SELECT * FROM orders", []string{"id", "total"}, []string{"", "EUR"}},
		{"WITH d AS (SELECT city, sum(total) AS total FROM orders GROUP BY city) SELECT max(total) AS best FROM d", []string{"best"}, []string{"EUR"}},
		// Not an amount of the column's unit, or not certainly
		{"SELECT count(total) AS n FROM orders", []string{"n"}, []string{""}},
		{"SELECT sum(total * qty) AS n FROM orders", []string{"n"}, []string{""}},
		{"SELECT sum(total) / 100 AS n FROM orders", []string{"n"}, []string{""}},
		{"SELECT sum(total)::numeric / 1000 AS n FROM orders", []string{"n"}, []string{""}},
		{"SELECT count(*) AS revenue_eur FROM orders", []string{"revenue_eur"}, []string{""}},
		{"WITH d AS (SELECT count(*) AS total FROM orders) SELECT total FROM d", []string{"total"}, []string{""}},
		{"SELECT total FROM orders UNION ALL SELECT qty FROM orders", []string{"total"}, []string{""}},
	} {
		assert.Equal(t, c.want, ColumnUnits(c.statement, c.columns, [][]StatedColumn{orders}), c.statement)
	}
	assert.Equal(t, []string{""}, ColumnUnits("SELECT sum(total) AS t FROM orders JOIN refunds ON order_id = id", []string{"t"}, [][]StatedColumn{orders, refunds}), "the tables disagree")
}
