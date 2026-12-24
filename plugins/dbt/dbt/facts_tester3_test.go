package dbt

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// By someone who did not build it, a third time. In each the customers' id is the key and the orders' customer_id points to it, so customers must not be said to point to orders.
func TestTester3CustomersNeverPointToOrders(t *testing.T) {
	const customers, orders = "model.shop.customers", "model.shop.orders"
	back := func(w *witness, column string) {
		w.test("relationships", customers, column, object{"to": "orders", "field": "customer_id"}, nil)
	}
	forward := func(w *witness, more object) {
		w.test("relationships", orders, "customer_id", object{"to": "customers", "field": "id"}, more)
	}
	for name, build := range map[string]func(w *witness){
		"one open order for each customer, and nothing said of the customers' id": func(w *witness) {
			forward(w, nil)
			back(w, "id")
			w.test("unique", orders, "customer_id", nil, object{"where": "status = 'open'"})
		},
		"one open order for each customer by the row_condition of dbt_expectations": func(w *witness) {
			forward(w, nil)
			back(w, "id")
			w.key(customers, "id")
			w.test("expect_column_values_to_be_unique", orders, "customer_id", object{"row_condition": "status = 'open'"}, nil)
			w.nodes["test.shop.expect_column_values_to_be_unique_orders_customer_id"].(object)["test_metadata"].(object)["namespace"] = "dbt_expectations"
		},
		"tests both ways of which the right one fails today": func(w *witness) {
			forward(w, object{"status": "fail", "failures": 2})
			back(w, "id")
		},
		"a contract's key on a column Snowflake is told to quote": func(w *witness) {
			w.adapter = "snowflake"
			w.nodes[customers].(object)["columns"] = object{"id": object{"name": "id", "quote": true, "constraints": []any{object{"type": "primary_key"}}}}
			back(w, `"id"`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWitness()
			w.model("customers")
			w.model("orders")
			build(w)
			got, err := w.run()
			require.NoError(t, err)
			assert.Empty(t, got["wh.marts.customers"]["foreign_keys"])
		})
	}
}

// A project may be called dbt_shop, and its own default__test_unique runs in place of dbt's as in any other project.
func TestTester3AProjectNamedLikeDbtReplacesTestsToo(t *testing.T) {
	w := newWitness()
	w.key(w.model("customers"), "id")
	w.manifestMore = object{
		"metadata": object{"adapter_type": w.adapter, "project_name": "dbt_shop"},
		"macros":   object{"macro.dbt_shop.default__test_unique": object{"unique_id": "macro.dbt_shop.default__test_unique"}},
	}
	got, err := w.run()
	require.NoError(t, err)
	assert.Empty(t, got["wh.marts.customers"]["unique_keys"])
}
