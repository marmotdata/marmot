package cube

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTableForCube(t *testing.T) {
	tests := []struct {
		name, sql, cube, want string
	}{
		{"postgres", "SELECT \"orders\".id \"orders__id\" \nFROM  shop.orders  AS \"orders\"\nGROUP BY 1", "orders", "shop.orders"},
		{"joined cube", "SELECT 1 FROM shop.orders AS \"orders\"\nLEFT JOIN  shop.customers  AS \"customers\" ON \"orders\".customer_id = \"customers\".id", "customers", "shop.customers"},
		{"bigquery", "SELECT `orders`.id FROM `kelp-prod.sales.orders` AS `orders`", "orders", "`kelp-prod.sales.orders`"},
		{"quoted levels", `SELECT 1 FROM "RAW"."Order Lines" AS "order_lines"`, "order_lines", `"RAW"."Order Lines"`},
		{"no AS", `SELECT 1 FROM sales.orders "orders"`, "orders", "sales.orders"},
		{"snake case alias", `SELECT 1 FROM shop.line_items AS "line_items"`, "LineItems", "shop.line_items"},
		{"plain subquery", `SELECT 1 FROM (SELECT * FROM shop.orders) AS "orders"`, "orders", "shop.orders"},
		{"lower-case keywords", `select 1 from shop.orders as "orders"`, "orders", "shop.orders"},
		{"literal skipped", `SELECT 'FROM fake.t AS "orders"' FROM shop.orders AS "orders"`, "orders", "shop.orders"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := tableForCube(tt.sql, tt.cube)
			assert.True(t, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestTableForCubeRefuses(t *testing.T) {
	for name, c := range map[string]struct{ sql, cube string }{
		"filtered subquery": {`SELECT 1 FROM (SELECT * FROM shop.orders WHERE amount > 5) AS "orders"`, "orders"},
		"joined subquery":   {`SELECT 1 FROM (SELECT o.* FROM shop.orders o JOIN shop.x x ON true) AS "orders"`, "orders"},
		"pre-aggregation":   {`SELECT 1 FROM dev_pre_aggregations.orders_daily AS "orders__daily"`, "orders"},
		"other cube":        {`SELECT 1 FROM shop.customers AS "customers"`, "orders"},
		"empty":             {"", "orders"},
	} {
		_, ok := tableForCube(c.sql, c.cube)
		assert.False(t, ok, name)
	}
}
