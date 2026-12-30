package dbt

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// By someone who did not build it, a fourth time. In each the customers' id is the key, the project says so or says that orders point to it, and one passing test asks that every customer has an order.
func TestTester4CustomersNeverPointToOrders(t *testing.T) {
	const customers, orders = "model.shop.customers", "model.shop.orders"
	of := func(w *witness, id, namespace string) {
		w.nodes[id].(object)["test_metadata"].(object)["namespace"] = namespace
	}
	columns := func(w *witness, on, name string, constraint object) {
		w.nodes[on].(object)["columns"] = object{name: object{"name": name, "constraints": []any{constraint}}}
	}
	// dbt keeps a disabled test apart and never resolves its refs.
	disable := func(w *witness, id string) {
		node := w.nodes[id].(object)
		node["config"].(object)["enabled"], node["depends_on"].(object)["nodes"] = false, []any{}
		delete(w.nodes, id)
		w.manifestMore = object{"disabled": object{id: []any{node}}}
	}
	for name, build := range map[string]func(w *witness){
		"the key is tested as ID, which PostgreSQL reads as id": func(w *witness) {
			w.test("unique", customers, "ID", nil, nil)
		},
		"the contract writes ID, which PostgreSQL reads as id": func(w *witness) {
			columns(w, customers, "ID", object{"type": "primary_key"})
		},
		"orders are tested to point to ID, which PostgreSQL reads as id": func(w *witness) {
			w.test("relationships", orders, "customer_id", object{"to": "customers", "field": "ID"}, nil)
		},
		"dbt_expectations tests the key in all filled rows": func(w *witness) {
			w.test("expect_column_values_to_be_unique", customers, "id", object{"row_condition": "id is not null"}, nil)
			of(w, "test.shop.expect_column_values_to_be_unique_customers_id", "dbt_expectations")
		},
		"dbt_constraints makes it the primary key": func(w *witness) {
			w.test("primary_key", customers, "id", nil, nil)
			of(w, "test.shop.primary_key_customers_id", "dbt_constraints")
		},
		"orders are tested to point to customers by relationships_where of dbt_utils": func(w *witness) {
			w.test("relationships_where", orders, "customer_id", object{"to": "customers", "field": "id", "from_condition": "customer_id <> -1"}, nil)
			of(w, "test.shop.relationships_where_orders_customer_id", "dbt_utils")
		},
		"the contract of orders has the foreign key": func(w *witness) {
			columns(w, orders, "customer_id", object{"type": "foreign_key", "to": "ref('customers')", "to_columns": []any{"id"}})
		},
		"the key's test is disabled": func(w *witness) {
			w.test("unique", customers, "id", nil, object{"status": ""})
			disable(w, "test.shop.unique_customers_id")
		},
		"the test that orders point to customers is disabled": func(w *witness) {
			w.test("relationships", orders, "customer_id", object{"to": "customers", "field": "id"}, object{"status": ""})
			disable(w, "test.shop.relationships_orders_customer_id")
		},
		"the key's test passes and one that a customer has one order fails": func(w *witness) {
			w.key(customers, "id")
			w.test("relationships", orders, "customer_id", object{"to": "customers", "field": "id"}, nil)
			w.test("unique", orders, "customer_id", nil, object{"status": "fail", "failures": 3})
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWitness()
			w.model("customers")
			w.model("orders")
			build(w)
			w.test("relationships", customers, "id", object{"to": "orders", "field": "customer_id"}, nil)
			got, err := w.run()
			require.NoError(t, err)
			require.Contains(t, got, "wh.marts.customers")
			assert.Empty(t, got["wh.marts.customers"]["foreign_keys"])
		})
	}
}
