package dbt

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestANumberStaysOneOnlyWhenItIsTheSame(t *testing.T) {
	for said, want := range map[string]any{
		"1": 1.0, "0.1": 0.1, "1.0": 1.0, "-7": -7.0, "9007199254740992": 9007199254740992.0,
		"9007199254740993": "9007199254740993", "0.12345678901234567890123": "0.12345678901234567890123", "1e3": 1000.0, "1e999": "1e999",
	} {
		assert.Equal(t, want, exactly(json.Number(said)), said)
	}
}

func TestOnlyTheNULCharacterIsTakenOut(t *testing.T) {
	assert.Equal(t, `{"a":"xy","b":"\\u0000","c":"\"\\","d":"é\n"}`, string(withoutNUL([]byte(`{"a":"x\u0000y","b":"\\u0000","c":"\"\\\u0000","d":"é\n"}`))))
}

// A test that failed on a set of columns, or one that found the column empty, tells of the rows whichever other test passed.
func TestACombinationIsNoKeyWhenOneOfItsTestsFails(t *testing.T) {
	w := newWitness()
	orders := w.model("orders")
	w.key(orders, "id")
	again := object{}
	for k, v := range w.nodes["test.shop.not_null_orders_id"].(object) {
		again[k] = v
	}
	again["unique_id"] = "test.shop.not_null_orders_id_again"
	w.nodes["test.shop.not_null_orders_id_again"] = again
	w.results = append(w.results, object{"unique_id": "test.shop.not_null_orders_id_again", "status": "warn", "failures": 1})
	assert.NotContains(t, w.table(t, "wh.marts.orders"), "unique_keys")
}
