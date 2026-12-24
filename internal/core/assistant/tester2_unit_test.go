package assistant

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Tests by someone who did not write the units: a wrong unit is worse than none.

func TestTesterAUnitIsNeverWrong(t *testing.T) {
	for _, c := range []struct{ name, description, want string }{
		// The description says the value is not in plain units, whatever the name says
		{"total_eur", "Order total in thousands of EUR", ""},
		{"amount_usd", "Amount in the smallest currency unit, as Stripe gives it", ""},
		{"amount_usd", "Amount in minor units", ""},
		{"total_eur", "Order total in euro cents", ""},
		{"total_eur", "Total in the order's local currency", ""},
		{"revenue_usd", "Revenue in millions", ""},
		// Points in time, not lengths
		{"created_at_ms", "", ""},
		{"created_ms", "When the row was made, in epoch milliseconds", ""},
		{"timestamp_ms", "", ""},
		{"updated_seconds", "Unix time of the last change", ""},
		// Right
		{"cost", "What the carrier charged, in GBP", "GBP"},
		{"cost", "In GBP, excluding VAT", "GBP"},
		{"delay_days", "", "d"},
	} {
		assert.Equal(t, c.want, statedUnit(StatedColumn{Name: c.name, Description: c.description}, false), "%s: %s", c.name, c.description)
	}
}

func TestTesterAUnitFollowsItsColumnThroughTheStatement(t *testing.T) {
	orders := []StatedColumn{{Name: "id"}, {Name: "total", Description: "In EUR"}, {Name: "qty"}, {Name: "city"}, {Name: "fee_usd"}}
	for _, c := range []struct{ statement, column, want string }{
		{"SELECT max(qty) AS total FROM orders", "total", ""},
		{"SELECT * FROM (SELECT total * 100 AS total FROM orders) x", "total", ""},
		{"SELECT sum(CASE WHEN qty > 1 THEN total ELSE 0 END) AS total FROM orders", "total", ""},
		{"SELECT 100.0 * sum(total) / sum(sum(total)) OVER () AS total FROM orders", "total", ""},
		{"SELECT count(DISTINCT total) AS total FROM orders", "total", ""},
		{"SELECT stddev(total) AS total FROM orders", "total", ""},
		{"SELECT round(avg(total)) AS a FROM orders WHERE city = 'Hull'", "a", "EUR"},
		{"WITH a AS (SELECT count(*) AS total FROM orders), b AS (SELECT sum(total) AS s FROM a) SELECT s FROM b", "s", ""},
		{"WITH a AS (SELECT total / qty AS fee_usd FROM orders) SELECT avg(fee_usd) AS f FROM a", "f", ""},
		{"SELECT max(total) - min(total) AS total FROM orders", "total", ""},
	} {
		assert.Equal(t, []string{c.want}, ColumnUnits(c.statement, []string{c.column}, [][]StatedColumn{orders}), c.statement)
	}
}
