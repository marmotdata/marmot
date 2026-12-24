package dbt

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// By someone who did not build it, a fifth time. Customers' id is always the key and orders' customer_id points to it.
const customers5, orders5 = "model.shop.customers", "model.shop.orders"

type project5 struct{ *witness }

func newProject5() project5 {
	w := newWitness()
	w.model("customers")
	w.model("orders")
	return project5{w}
}

// forward is the right join and back the test that every customer has an order.
func (p project5) forward() {
	p.test("relationships", orders5, "customer_id", object{"to": "customers", "field": "id"}, nil)
}

func (p project5) back() {
	p.test("relationships", customers5, "id", object{"to": "orders", "field": "customer_id"}, nil)
}

// primaryKey is what dbt works out for a model from its contract or its unique tests, also from those that fail, look at some rows or are disabled.
func (p project5) primaryKey(on, column string) { p.nodes[on].(object)["primary_key"] = []any{column} }

func (p project5) foreignKey(on, column, to, field string) {
	p.nodes[on].(object)["columns"] = object{column: object{"name": column, "constraints": []any{object{"type": "foreign_key", "to": to, "to_columns": []any{field}}}}}
}

func (p project5) columns(of map[string][]string) {
	nodes := object{}
	for name, names := range of {
		columns := object{}
		for i, c := range names {
			columns[c] = object{"name": c, "index": i + 1, "type": "TEXT"}
		}
		nodes["model.shop."+name] = object{"unique_id": "model.shop." + name, "metadata": object{"type": "BASE TABLE", "database": "wh", "schema": "marts", "name": name}, "columns": columns}
	}
	p.catalog = object{"nodes": nodes, "sources": object{}}
}

// disable moves a test to where dbt keeps the disabled ones, whose refs it never resolves.
func (p project5) disable(id string) {
	node := p.nodes[id].(object)
	node["config"].(object)["enabled"], node["depends_on"].(object)["nodes"] = false, []any{}
	delete(p.nodes, id)
	p.manifestMore = object{"disabled": object{id: []any{node}}}
}

func TestTester5CustomersNeverPointToOrders(t *testing.T) {
	for name, build := range map[string]func(p project5){
		"dbt's primary_key of orders comes from a unique test of open orders alone": func(p project5) {
			p.key(customers5, "id")
			p.primaryKey(customers5, "id")
			p.test("unique", orders5, "customer_id", nil, object{"where": "status = 'open'"})
			p.primaryKey(orders5, "customer_id")
		},
		"dbt's primary_key of orders comes from a unique test that fails": func(p project5) {
			p.key(customers5, "id")
			p.primaryKey(customers5, "id")
			p.test("unique", orders5, "customer_id", nil, object{"status": "fail", "failures": 3})
			p.primaryKey(orders5, "customer_id")
		},
		"dbt's primary_key of orders comes from a disabled unique test": func(p project5) {
			p.key(customers5, "id")
			p.primaryKey(customers5, "id")
			p.test("unique", orders5, "customer_id", nil, object{"status": ""})
			p.disable("test.shop.unique_orders_customer_id")
			p.primaryKey(orders5, "customer_id")
		},
		"the unique test of orders passes with five failures let through": func(p project5) {
			p.key(customers5, "id")
			p.test("unique", orders5, "customer_id", nil, object{"warn_if": "> 10", "error_if": "> 10", "failures": 5})
		},
		"the unique test of orders only warns and has no result": func(p project5) {
			p.key(customers5, "id")
			p.test("unique", orders5, "customer_id", nil, object{"severity": "warn", "status": ""})
		},
		"orders have another column CUSTOMER_ID that is unique": func(p project5) {
			p.columns(map[string][]string{"customers": {"id"}, "orders": {"customer_id", "CUSTOMER_ID"}})
			p.test("unique", orders5, `"CUSTOMER_ID"`, nil, nil)
			p.test("relationships", orders5, `"customer_id"`, object{"to": "customers", "field": "id"}, nil)
			p.test("relationships", customers5, "id", object{"to": "orders", "field": `"customer_id"`}, nil)
		},
		"the foreign key names the database, and another database has a marts.customers too": func(p project5) {
			raw := p.nodes[p.model("raw_customers")].(object)
			raw["alias"], raw["database"] = "customers", "raw"
			p.foreignKey(orders5, "customer_id", `"wh"."marts"."customers"`, "id")
		},
		"the foreign key points to a table that is both a model and a source": func(p project5) {
			p.sources["source.shop.crm.customers"] = object{"unique_id": "source.shop.crm.customers", "name": "customers", "identifier": "customers", "source_name": "crm", "resource_type": "source", "package_name": "shop", "database": "wh", "schema": "marts"}
			p.foreignKey(orders5, "customer_id", `"wh"."marts"."customers"`, "id")
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProject5()
			build(p)
			if _, both := p.nodes["test.shop.relationships_customers_id"]; !both {
				p.back()
			}
			got, err := p.run()
			require.NoError(t, err)
			require.Contains(t, got, "wh.marts.customers")
			assert.Empty(t, got["wh.marts.customers"]["foreign_keys"])
		})
	}
}

// Valid joins with no word against them that are left out.
func TestTester5OrdersStillPointToCustomers(t *testing.T) {
	for name, build := range map[string]func(p project5){
		"a customer has one open order, from which dbt takes customer_id for the primary_key": func(p project5) {
			p.forward()
			p.test("unique", orders5, "customer_id", nil, object{"where": "status = 'open'"})
			p.primaryKey(orders5, "customer_id")
		},
		"the contract has the foreign key too, and a test runs back": func(p project5) {
			p.foreignKey(orders5, "customer_id", "ref('customers')", "id")
			p.forward()
			p.back()
		},
		"orders have another column CUSTOMER_ID that is unique": func(p project5) {
			p.columns(map[string][]string{"customers": {"id"}, "orders": {"customer_id", "CUSTOMER_ID"}})
			p.test("unique", orders5, `"CUSTOMER_ID"`, nil, nil)
			p.test("relationships", orders5, `"customer_id"`, object{"to": "customers", "field": "id"}, nil)
		},
		"the contract of customers points to the orders of another database": func(p project5) {
			p.foreignKey(customers5, "id", `"old"."marts"."orders"`, "customer_id")
			p.forward()
		},
		"a package's disabled orders were unique by customer_id, and the project has orders of its own": func(p project5) {
			p.test("unique", orders5, "customer_id", nil, object{"status": ""})
			node := p.nodes["test.shop.unique_orders_customer_id"].(object)
			node["attached_node"], node["package_name"] = "model.pack.orders", "pack"
			p.disable("test.shop.unique_orders_customer_id")
			p.forward()
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProject5()
			build(p)
			got, err := p.run()
			require.NoError(t, err)
			require.Contains(t, got, "wh.marts.orders")
			assert.NotEmpty(t, got["wh.marts.orders"]["foreign_keys"])
		})
	}
}
