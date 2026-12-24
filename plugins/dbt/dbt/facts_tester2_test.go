package dbt

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The second round, by the same tester, around what changed after the first.

// customersAndOrders joins orders to customers both ways: each order has a customer, and each customer has an order.
func customersAndOrders() (w *witness, customers, orders string) {
	w = newWitness()
	customers, orders = w.model("customers"), w.model("orders")
	w.test("relationships", orders, "customer_id", object{"to": "customers", "field": "id"}, nil)
	w.test("relationships", customers, "id", object{"to": "orders", "field": "customer_id"}, nil)
	return w, customers, orders
}

// One active subscription for each customer makes customer_id no key of the table, so it stays the side that points.
func TestTester2AColumnUniqueInSomeRowsIsNoKey(t *testing.T) {
	active := object{"where": "status = 'active'"}
	w, customers, orders := customersAndOrders()
	w.key(customers, "id")
	w.test("unique", orders, "customer_id", nil, active)
	assert.NotContains(t, w.table(t, "wh.marts.customers"), "foreign_keys")
	assert.Contains(t, w.table(t, "wh.marts.orders"), "foreign_keys")

	w = newWitness()
	w.model("customers")
	orders = w.model("orders")
	w.test("unique", orders, "customer_id", nil, active)
	w.test("relationships", orders, "customer_id", object{"to": "customers", "field": "id"}, nil)
	assert.Contains(t, w.table(t, "wh.marts.orders"), "foreign_keys", "the join is right, though nothing is said of the customers' key")
}

// A test that is no witness for a key still tells which table is the parent, and so does a key in the model's contract.
func TestTester2OtherSignsOfTheParentsKey(t *testing.T) {
	for name, sign := range map[string]func(*witness, string){
		"the project's own unique test": func(w *witness, on string) {
			w.test("unique", on, "id", nil, object{"macro": "macro.shop.test_unique"})
		},
		"a test of dbt_expectations": func(w *witness, on string) {
			w.test("expect_column_values_to_be_unique", on, "id", nil, nil)
			w.nodes["test.shop.expect_column_values_to_be_unique_customers_id"].(object)["test_metadata"].(object)["namespace"] = "dbt_expectations"
		},
		"a primary key in the contract": func(w *witness, on string) {
			node := w.nodes[on].(object)
			node["primary_key"] = []any{"id"}
			node["constraints"] = []any{object{"type": "primary_key", "columns": []any{"id"}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			w, customers, _ := customersAndOrders()
			sign(w, customers)
			assert.NotContains(t, w.table(t, "wh.marts.customers"), "foreign_keys")
			assert.Contains(t, w.table(t, "wh.marts.orders"), "foreign_keys")
		})
	}
}

// dbt's tests call adapter.dispatch, which takes default__test_unique or postgres__test_unique from the project before its own. The test then names macro.dbt.test_unique as ever, and only the manifest's macros tell.
func TestTester2AProjectsOwnTestByDispatch(t *testing.T) {
	macros := object{}
	for _, name := range []string{"default__test_unique", "postgres__test_accepted_values", "default__test_unique_combination_of_columns"} {
		macros["macro.shop."+name] = object{"unique_id": "macro.shop." + name, "name": name, "package_name": "shop"}
	}
	w := newWitness()
	w.manifestMore = object{"metadata": object{"adapter_type": "postgres", "project_name": "shop"}, "macros": macros}
	orders := w.model("orders")
	w.key(orders, "id")
	w.test("accepted_values", orders, "status", object{"values": []any{"new"}}, nil)
	w.test("unique_combination_of_columns", orders, "", object{"combination_of_columns": []any{"a", "b"}}, nil)
	got := w.table(t, "wh.marts.orders")
	assert.NotContains(t, got, "unique_keys")
	assert.NotContains(t, got, "accepted_values")
}

// Snowflake reads a bare id as ID, which is another column than "id".
func TestTester2QuotedAndBareAreTwoColumnsInSnowflake(t *testing.T) {
	w := newWitness()
	w.adapter = "snowflake"
	orders := w.model("orders")
	w.test("unique", orders, `"id"`, nil, nil)
	w.test("not_null", orders, "id", nil, nil)
	assert.NotContains(t, w.table(t, "wh.marts.orders"), "unique_keys")
}

func TestTester2WhatOneLineCannotSay(t *testing.T) {
	w := newWitness()
	w.adapter = "snowflake"
	w.orders(object{"name": "net_m", "agg": "sum", "expr": "amount // before refunds\n - refund"}, object{"name": "status"})
	w.metric("net", "simple", object{"measure": object{"name": "net_m"}}, nil)
	assert.NotContains(t, w.table(t, "wh.marts.orders")["dbt_metrics"], "//", "Snowflake has this form of comment")

	w = newWitness()
	w.orders(object{"name": "revenue_m", "agg": "sum", "expr": "amount"}, object{"name": "status"})
	w.metric("m", "simple", object{"measure": object{"name": "revenue_m"}}, object{"where_filters": []any{object{"where_sql_template": "{% if true %}{{ Dimension('order__status') }} = 'paid'{% endif %}"}}})
	assert.NotContains(t, w.table(t, "wh.marts.orders")["dbt_metrics"], "{%")
}

// The results are there and say that the test fails, but the file may not be opened.
func TestTester2ResultsThatMayNotBeOpened(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"metadata":{"adapter_type":"postgres"},"nodes":{
		"model.shop.orders":{"unique_id":"model.shop.orders","name":"orders","resource_type":"model","package_name":"shop","database":"wh","schema":"marts","config":{"materialized":"table"}},
		"test.shop.a":{"unique_id":"test.shop.a","name":"a","resource_type":"test","package_name":"shop","attached_node":"model.shop.orders","column_name":"status","config":{},"test_metadata":{"name":"accepted_values","kwargs":{"values":["new"]}},"depends_on":{"macros":["macro.dbt.test_accepted_values"],"nodes":["model.shop.orders"]}}}}`), 0o600))
	// A folder of that name can't be read as a file, whoever runs the test.
	require.NoError(t, os.Mkdir(filepath.Join(dir, "run_results.json"), 0o700))
	result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"target_path": dir, "project_name": "shop"})
	require.NoError(t, err)
	for _, a := range result.Assets {
		assert.NotContains(t, a.Metadata, "accepted_values", *a.MRN)
	}
}
