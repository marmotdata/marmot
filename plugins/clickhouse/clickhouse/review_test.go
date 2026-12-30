package clickhouse

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// ClickHouse takes a function by its name alone in APPLY and in arrayMap and its like.
func TestReviewModelFunctionsGivenByName(t *testing.T) {
	for _, s := range []string{"SELECT * APPLY(aiGenerate) FROM orders", "SELECT * APPLY aiGenerate FROM orders", "SELECT note APPLY(AIEmbed) FROM orders", "SELECT arrayMap(aiGenerate, [note]) FROM orders", "SELECT arrayMap((aiGenerate), [note]) FROM orders", "SELECT arrayFilter(aiFilter, [note], ['x']) FROM orders"} {
		assert.True(t, callsExternalTableFunction(s), s)
	}
	for _, s := range []string{"SELECT aiGenerate, aiFilter FROM orders", "SELECT * APPLY(toString) FROM orders", "SELECT arrayMap(lower, [note]) FROM orders", "SELECT array(aiFilter) FROM orders", "SELECT arrayMax(aiFilter) FROM orders", "SELECT 'aiGenerate(1)' FROM orders", "SELECT o.aiFilter FROM orders o"} {
		assert.False(t, callsExternalTableFunction(s), s)
	}
}
