package dbt

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// These tests are by someone who did not build the facts. Each held a fault at de4f6c2b9.

// Numbers past 2^53 lose their last digits when read as floating point, and the list then names values the column doesn't hold.
func TestAcceptedNumbersAreSaidAsWritten(t *testing.T) {
	w := newWitness()
	orders := w.model("orders")
	w.test("accepted_values", orders, "account", object{"values": []any{int64(9007199254740993), int64(1)}}, nil)
	if said, ok := w.table(t, "wh.marts.orders")["accepted_values"]; ok {
		assert.Contains(t, jsonText(said), "9007199254740993")
	}
}

// A column can carry one test twice, such as once from the model and once from a macro. When either finds rows twice, the column has not one row for each value.
func TestAColumnIsNoKeyWhenOneOfItsUniqueTestsFails(t *testing.T) {
	w := newWitness()
	orders := w.model("orders")
	w.key(orders, "id")
	const again = "test.shop.unique_orders_id_again"
	second := object{}
	for k, v := range w.nodes["test.shop.unique_orders_id"].(object) {
		second[k] = v
	}
	second["unique_id"] = again
	w.nodes[again] = second
	w.results = append(w.results, object{"unique_id": again, "status": "fail", "failures": 3})
	assert.NotContains(t, w.table(t, "wh.marts.orders"), "unique_keys")
}
