package dbt

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// line is what the table wh.marts.orders says of a metric.
func (w *witness) line(t *testing.T, name string) string {
	t.Helper()
	said, _ := w.table(t, "wh.marts.orders")["dbt_metrics"].(string)
	for _, l := range strings.Split(said, "\n") {
		if l == name || strings.HasPrefix(l, name+" ") {
			return l
		}
	}
	return ""
}

func (w *witness) old(name, method, expression string, more object, nodes ...any) {
	m := object{"name": name, "calculation_method": method, "expression": expression, "filters": []any{}, "depends_on": object{"nodes": nodes}}
	for k, v := range more {
		m[k] = v
	}
	w.metrics["metric.shop."+name] = m
}

const left = " (how it is worked out is left out here: "

func TestAMetricOnASourceIsToldOnItsTable(t *testing.T) {
	w := newWitness()
	w.sources["source.shop.raw.orders"] = object{"unique_id": "source.shop.raw.orders", "name": "orders", "identifier": "orders", "source_name": "raw", "resource_type": "source", "package_name": "shop", "database": "wh", "schema": "marts"}
	w.old("signups", "count", "*", object{"timestamp": "created_at", "filters": []any{object{"field": "event", "operator": "=", "value": "'signup'"}}}, "source.shop.raw.orders")
	assert.Equal(t, "signups = count(*) where event = 'signup', dated by created_at", w.line(t, "signups"))
}

func TestAMetricMadeOfOthersIsToldWhenTheyAre(t *testing.T) {
	w := newWitness()
	w.model("orders")
	w.old("paid", "sum", "amount", nil, "model.shop.orders")
	w.old("orders_n", "count", "id", nil, "model.shop.orders")
	w.old("middle", "percentile", "amount", nil, "model.shop.orders")
	w.old("each", "derived", "{{ metric('paid') }} / {{metric('orders_n')}}", nil, "metric.shop.paid", "metric.shop.orders_n")
	w.old("odd", "derived", "{{ metric('paid') }} / {{ metric('middle') }}", nil, "metric.shop.paid", "metric.shop.middle")
	assert.Equal(t, "each = paid / orders_n", w.line(t, "each"))
	assert.Equal(t, "odd"+left+"it is made of middle, which is left out)", w.line(t, "odd"))

	n := newWitness()
	n.orders(object{"name": "paid", "agg": "sum", "expr": "amount"})
	n.metric("paid", "simple", object{"measure": object{"name": "paid"}}, nil)
	n.metric("total", "simple", object{"measure": object{"name": "paid"}}, nil)
	of := []any{"metric.shop.paid", "metric.shop.total"}
	n.metric("share", "ratio", object{"numerator": object{"name": "paid"}, "denominator": object{"name": "total"}}, nil, of...)
	n.metric("rest", "derived", object{"expr": "total - paid", "metrics": []any{object{"name": "total"}, object{"name": "paid"}}}, nil, of...)
	n.metric("abroad", "ratio", object{"numerator": object{"name": "paid", "filter": object{"where_filters": []any{object{"where_sql_template": "country <> 'GB'"}}}}, "denominator": object{"name": "total"}}, nil, of...)
	n.metric("growth", "derived", object{"expr": "paid - before", "metrics": []any{object{"name": "paid"}, object{"name": "paid", "alias": "before", "offset_window": "1 month"}}}, nil, of...)
	assert.Equal(t, "share = paid / total", n.line(t, "share"))
	assert.Equal(t, "rest = total - paid", n.line(t, "rest"))
	for _, name := range []string{"abroad", "growth"} {
		assert.Equal(t, name+left+"a metric in it has a filter, another name or a shift in time)", n.line(t, name))
	}
}

func TestATimeColumnAndAFilterAreNotDropped(t *testing.T) {
	w := newWitness()
	w.orders(object{"name": "signups", "agg": "count", "expr": "id"}, object{"name": "created", "type": "time", "expr": "created_at"}, object{"name": "event", "type": "categorical"})
	w.semantics["semantic_model.shop.orders"].(object)["defaults"] = object{"agg_time_dimension": "created"}
	measure := object{"measure": object{"name": "signups"}}
	filter := func(template string) object {
		return object{"where_filters": []any{object{"where_sql_template": template}}}
	}
	w.metric("all", "simple", measure, nil)
	w.metric("some", "simple", measure, filter("{{ Dimension('order__event') }} = 'signup'"))
	w.metric("late", "simple", measure, filter("{{ TimeDimension('order__created', 'day') }} > '2026-01-01'"))
	w.metric("elsewhere", "simple", measure, filter("{{ Dimension('customer__country') }} = 'GB'"))
	w.metric("strange", "simple", measure, object{"where_filters": []any{object{"sql": "event = 'signup'"}}})
	w.metric("text", "simple", measure, "event = 'signup'")
	assert.Equal(t, "all = count(id), dated by created_at", w.line(t, "all"))
	assert.Equal(t, "some = count(id) where event = 'signup', dated by created_at", w.line(t, "some"))
	for _, name := range []string{"late", "elsewhere", "strange"} {
		assert.Equal(t, name+left+"its filter is on time, on another table or in a form of its own)", w.line(t, name))
	}
	assert.Equal(t, "text"+left+"it could not be read)", w.line(t, "text"))
}

func TestAMetricOnAModelThatIsNoTableIsSeenOnWhatTheModelIsMadeOf(t *testing.T) {
	for _, how := range []string{"ephemeral", "disabled"} {
		w := newWitness()
		w.model("orders")
		clean := w.model("clean")
		node := w.nodes[clean].(object)
		node["depends_on"] = object{"nodes": []any{"model.shop.orders"}}
		if how == "ephemeral" {
			node["config"].(object)["materialized"] = "ephemeral"
		} else {
			delete(w.nodes, clean)
			w.manifestMore = object{"disabled": object{clean: []any{node}}}
		}
		w.old("customers", "count_distinct", "customer_id", nil, clean)
		w.old("orders_n", "count", "id", nil, "model.shop.orders")
		w.old("each", "derived", "{{ metric('customers') }} / {{ metric('orders_n') }}", nil, "metric.shop.customers", "metric.shop.orders_n")
		assert.Equal(t, "customers"+left+"it is made of a model that is no table)", w.line(t, "customers"), how)
		assert.NotContains(t, w.line(t, "each"), " = ", how)
	}
}

func TestMetricsBeyondTheListAreCounted(t *testing.T) {
	w := newWitness()
	w.model("orders")
	for i := range maxListed + 3 {
		w.old(fmt.Sprintf("m%02d", i), "sum", "amount", nil, "model.shop.orders")
	}
	assert.True(t, strings.HasSuffix(w.table(t, "wh.marts.orders")["dbt_metrics"].(string), "\n3 more metrics are left out here"))
}
