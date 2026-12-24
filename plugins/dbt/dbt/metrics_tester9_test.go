package dbt

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// These tests are by someone who did not build the metrics. A line with " = " says the metric is told whole.
func TestAMetricThatIsNotToldWholeSaysSo(t *testing.T) {
	filter := object{"where_filters": []any{object{"where_sql_template": "{{ Dimension('order__country', entity_path=['customer']) }} = 'GB'"}}}
	for name, m := range map[string]struct {
		params object
		filter any
	}{
		"nulls as 0 in a measure":    {object{"measure": object{"name": "n", "fill_nulls_with": 0, "join_to_timespine": true}}, nil},
		"nulls as 0 in dbt 1.12":     {object{"metric_aggregation_params": object{"semantic_model": "orders", "agg": "sum", "expr": "amount"}, "fill_nulls_with": 0, "join_to_timespine": true}, nil},
		"a country of another table": {object{"measure": object{"name": "n"}}, filter},
	} {
		w := newWitness()
		w.orders(object{"name": "n", "agg": "sum", "expr": "amount"}, object{"name": "country", "type": "categorical"})
		w.metric("m", "simple", m.params, m.filter)
		assert.False(t, strings.HasPrefix(w.line(t, "m"), "m = "), "%s: %s", name, w.line(t, "m"))
	}
}
