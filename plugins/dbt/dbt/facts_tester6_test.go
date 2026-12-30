package dbt

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// By someone who did not build it, a sixth time. A contract says that orders point to customers, or that customers' id is a key, and the only test asks that every customer has an order.
func TestTester6AContractTellsWhichWayAJoinRuns(t *testing.T) {
	key := func(columns, more object) object {
		more["type"] = "foreign_key"
		for k, v := range columns {
			more[k] = v
		}
		return more
	}
	one, two := object{"columns": []any{"customer_id"}}, object{"columns": []any{"customer_id", "region"}}
	const table = `"wh"."marts"."customers"`
	for name, build := range map[string]func(p project5){
		"an expression without a column, which in SQL means the key": func(p project5) {
			p.nodes[orders5].(object)["constraints"] = []any{key(one, object{"expression": "marts.customers"})}
		},
		"an expression beside a to without columns, where dbt writes the expression": func(p project5) {
			p.nodes[orders5].(object)["constraints"] = []any{key(one, object{"to": table, "to_columns": []any{}, "expression": "marts.customers (id)"})}
		},
		"a foreign key of two columns": func(p project5) {
			p.nodes[orders5].(object)["constraints"] = []any{key(two, object{"to": table, "to_columns": []any{"id", "region"}})}
		},
		"a foreign key of two columns as an expression": func(p project5) {
			p.nodes[orders5].(object)["constraints"] = []any{key(two, object{"expression": "marts.customers (id, region)"})}
		},
		"a foreign key of a third table, which only a key can be the target of": func(p project5) {
			p.nodes[p.model("payments")].(object)["constraints"] = []any{key(one, object{"to": table, "to_columns": []any{"id"}})}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProject5()
			build(p)
			p.back()
			got, err := p.run()
			require.NoError(t, err)
			require.Contains(t, got, "wh.marts.customers")
			assert.Empty(t, got["wh.marts.customers"]["foreign_keys"])
		})
	}
}

// Snowflake: customers are a model and also a source, the catalogue has the model alone and spells its column ID, so the source's id is taken for another column.
func TestTester6OneTableOfTwoNodesHasOneSetOfColumns(t *testing.T) {
	p := newProject5()
	p.adapter = "snowflake"
	p.columns(map[string][]string{"customers": {"ID"}, "orders": {"CUSTOMER_ID"}})
	p.key(customers5, "id")
	const source = "source.shop.crm.customers"
	p.sources[source] = object{"unique_id": source, "name": "customers", "identifier": "customers", "source_name": "crm", "resource_type": "source", "package_name": "shop", "database": "wh", "schema": "marts"}
	p.back()
	back := p.nodes["test.shop.relationships_customers_id"].(object)
	back["attached_node"], back["depends_on"].(object)["nodes"] = nil, []any{orders5, source}
	back["test_metadata"].(object)["kwargs"].(object)["model"] = "{{ get_where_subquery(source('crm', 'customers')) }}"
	customers := p.table(t, "wh.marts.customers")
	require.Contains(t, customers, "unique_keys")
	assert.NotContains(t, customers, "foreign_keys")
}
