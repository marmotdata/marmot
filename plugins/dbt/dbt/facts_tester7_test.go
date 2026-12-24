package dbt

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// By someone who did not build it, a seventh time. The contract of orders names customers, and the only test asks that every customer has an order.
func TestTester7AContractStillNamesItsTable(t *testing.T) {
	for name, c := range map[string]struct {
		alias, path string
		key         object
	}{
		"an expression with a space in the table's name": {"All Customers", "wh.marts.all-customers", object{"expression": `"marts"."All Customers" ("id")`}},
		"a to without columns and no expression":         {"customers", "wh.marts.customers", object{"to": `"wh"."marts"."customers"`, "to_columns": []any{}}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProject5()
			p.nodes[customers5].(object)["alias"] = c.alias
			c.key["type"], c.key["columns"] = "foreign_key", []any{"customer_id"}
			p.nodes[orders5].(object)["constraints"] = []any{c.key}
			p.back()
			assert.NotContains(t, p.table(t, c.path), "foreign_keys")
		})
	}
}

// Every advisor is an employee, by a foreign key that leaves out the column and so means the employees' key. An employee's advisor_id is no key, and its join to the advisors is another one that stands.
func TestTester7AForeignKeyWithoutAColumnMeansTheKeyAlone(t *testing.T) {
	w := newWitness()
	employees, advisors := w.model("employees"), w.model("advisors")
	w.key(employees, "id")
	w.key(advisors, "id")
	w.nodes[advisors].(object)["constraints"] = []any{object{"type": "foreign_key", "columns": []any{"id"}, "expression": "marts.employees"}}
	w.test("relationships", employees, "advisor_id", object{"to": "advisors", "field": "id"}, nil)
	got, err := w.run()
	require.NoError(t, err)
	assert.NotEmpty(t, got["wh.marts.employees"]["foreign_keys"])
}
