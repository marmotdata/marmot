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
		{"shipping_cost", "Shipping cost cents (EUR)", ""},
		{"amount_usd", "Amount cents", ""},
		{"total", "Cents (EUR)", ""},
		{"amount_sek", "Belopp i öre", ""},
		{"revenue_usd", "Revenue USDm", ""},
		{"revenue_eur", "Revenue kEUR", ""},
		{"revenue_sek", "Net sales MSEK", ""},
		{"revenue_jpy", "売上高（百万円）", ""},
		{"revenue", "Revenue in EUR, including lakh", ""},
		// Not an amount of it, or not of it alone
		{"total_orders_usd", "", ""},
		{"paid_invoices_eur", "Invoices paid", ""},
		{"sales_usd", "Units sold", ""},
		{"tax_code_usd", "", ""},
		{"credit_score_usd", "", ""},
		{"energy_price_mwh", "Day-ahead price", ""},
		{"response_received_ms", "", ""},
		{"sales_volume_gb", "Sales volume", ""},
		{"payment_eur", "Payment date", ""},
		{"fee_usd", "Platform fee", "USD"},
		// Said again, or in more words
		{"total_eur", "EUR total of the order, including tax", "EUR"},
		{"execution_time_ms", "", "ms"},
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
		{"WITH d(fee_usd) AS (SELECT count(*) FROM orders) SELECT fee_usd FROM d", []string{"fee_usd"}, []string{""}},
		{"SELECT fee_usd FROM (SELECT count(*) FROM orders) AS t(fee_usd)", []string{"fee_usd"}, []string{""}},
		{"SELECT cast(fee_usd AS boolean) FROM orders", []string{"fee_usd"}, []string{""}},
		{"SELECT fee_usd::boolean FROM orders", []string{"fee_usd"}, []string{""}},
		{"SELECT sum(total) AS t FROM orders WHERE (id = 1) AND (qty > 1)", []string{"t"}, []string{"EUR"}},
		{"SELECT total FROM orders UNION ALL SELECT qty FROM orders", []string{"total"}, []string{""}},
	} {
		assert.Equal(t, c.want, ColumnUnits(c.statement, c.columns, [][]StatedColumn{orders}), c.statement)
	}
	assert.Equal(t, []string{""}, ColumnUnits("SELECT sum(total) AS t FROM orders JOIN refunds ON order_id = id", []string{"t"}, [][]StatedColumn{orders, refunds}), "the tables disagree")
}

// A figure without a unit is less than it could be. One with a wrong unit is a lie, so every one of these has none.
func TestNoUnitWhereTheValueMayBeInAnother(t *testing.T) {
	for _, c := range []StatedColumn{
		{"cost_micros", "Cost in USD"}, {"cost_micros", ""}, {"amount_micros_eur", ""}, {"amount_eur_micros", ""}, {"mio_eur", ""}, {"revenue_mio_eur", ""}, {"revenue_teur", ""}, {"amount_gbp_p", ""}, {"amount_eur_k", ""},
		{"revenue_eur", "Revenue in kEUR"}, {"revenue_eur", "Revenue (k)"}, {"revenue", "in k€"}, {"revenue", "Revenue, €k"}, {"revenue", "Turnover in EUR (mn)"}, {"revenue", "Revenue in EUR m"}, {"revenue", "in EUR (000)"}, {"revenue", "in EUR, divided by 100"},
		{"amount_eur", "stored as an integer, two implied decimals"}, {"amount_eur", "in hundreds"}, {"amount_eur", "amount * 100"}, {"amount_eur", "scaled by 1e6"}, {"amount_eur", "in øre"}, {"tax_eur", "in ct"}, {"price_cents", "in USD"}, {"weight_kg", "in grams"},
		{"start_ms", ""}, {"end_ms", ""}, {"placed_ms", ""}, {"paid_ms", ""}, {"published_ms", ""}, {"shipped_seconds", ""}, {"last_login_seconds", ""}, {"arrival_minutes", "minutes after midnight"}, {"birth_days", "days since 1900"},
		{"sales_gb", "Sales in Great Britain"}, {"country_gb", ""}, {"region_mb", ""},
		{"tests_nok", "Tests that were not OK"}, {"files_cad", "CAD files"}, {"dauer_sek", ""}, {"smart_meters", ""}, {"co2_km", ""}, {"price_kwh", ""}, {"is_eur", ""}, {"users_eur", ""}, {"qty_eur", ""}, {"files_bytes", "Number of files"},
		{"orders_eur", "Number of orders paid in EUR"}, {"customers", "Customers who pay in EUR"}, {"discount_eur", "Discount in %"}, {"margin_eur", "Margin in percent"}, {"tax_eur", "Tax rate"},
		{"revenue_eur", "Umsatz in T€"}, {"revenue_eur", "Revenue in tsd."}, {"revenue_eur", "montant en milliers"}, {"revenue_inr", "Revenue, lakh"}, {"cost_usd", "Cost in USDk"}, {"cost_usd", "Cost, USDm"}, {"price_eur", "price in eurocents"}, {"amount_inr", "amount in paise"}, {"amount100_usd", ""},
		{"price_cents", "originally in cents, now EUR"}, {"price_cents", "Price in millicents"}, {"duration_ms", "Duration in µs"}, {"weight_kg", "Weight in lb"}, {"size_bytes", "Size in kilobytes"}, {"traffic_gb", "Traffic in Great Britain"},
		{"processing_start_ms", ""}, {"photo_taken_ms", ""}, {"order_taken_ms", ""},
	} {
		assert.Empty(t, statedUnit(c, false), "%s: %s", c.Name, c.Description)
	}
	for c, want := range map[StatedColumn]string{{"duration_ms", ""}: "ms", {"wait", "Waiting time in seconds"}: "s", {"cost", "Cost (EUR)"}: "EUR", {"fare_usd", "Fare in dollars"}: "USD", {"response_ms", ""}: "ms", {"download_mb", ""}: "MB", {"total_eur", "Cost including VAT"}: "EUR", {"distance_km", "Distance driven"}: "km", {"file_size_mb", ""}: "MB", {"price", "Unit price in EUR"}: "EUR", {"price_cents", "Price in cents"}: "cents"} {
		assert.Equal(t, want, statedUnit(c, false), "%s: %s", c.Name, c.Description)
	}
}

func TestAUnitGivenByHandWins(t *testing.T) {
	card := func(format, unit string) *QueryCard {
		return &QueryCard{Columns: []string{"total"}, Rows: [][]string{{"12.5"}}, Format: format, Unit: unit}
	}
	for _, c := range []struct{ format, unit, own, wantFormat string }{
		{"currency", "USD", "EUR", "currency"},
		{"currency", "USD", "kg", ""},
		{"currency", "USD", "", ""},
		{"percent", "", "EUR", ""},
		{"percent", "", "", "percent"},
		{"", "GBP", "", ""},
		{"number", "", "%", ""},
	} {
		got, units := WithOwnUnit(card(c.format, c.unit), []string{"SEK"}, c.own)
		assert.Equal(t, c.own, got.Unit)
		assert.Equal(t, c.wantFormat, got.Format)
		assert.Equal(t, []string{c.own}, units)
	}
	share, _ := WithOwnUnit(card("percent", ""), nil, "%")
	assert.Equal(t, "percent", share.Format, "a share is shown in percent already")
	assert.Empty(t, share.Unit)
}
