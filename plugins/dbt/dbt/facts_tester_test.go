package dbt

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests are by someone who did not build the facts. Each held a fault when it was written.

type object = map[string]any

// witness is a dbt project in the making. Every node in it has the form dbt 1.12 writes.
type witness struct {
	adapter                                       string
	nodes, sources, metrics, semantics, exposures object
	results                                       []any
	args                                          object
	catalog                                       object
	rawResults                                    string
	manifestMore                                  object
}

func newWitness() *witness {
	return &witness{adapter: "postgres", nodes: object{}, sources: object{}, metrics: object{}, semantics: object{}, exposures: object{}}
}

func (w *witness) model(name string) string {
	id := "model.shop." + name
	w.nodes[id] = object{"unique_id": id, "name": name, "alias": name, "resource_type": "model", "package_name": "shop", "database": "wh", "schema": "marts", "config": object{"enabled": true, "materialized": "table"}}
	return id
}

// test puts a generic test on a column of a model. more overrides its config, and "macro", "status" and "failures" in it say which macro it runs and how it ended.
func (w *witness) test(kind, on, column string, args, more object) {
	config := object{"enabled": true, "severity": "ERROR", "where": nil, "fail_calc": "count(*)", "warn_if": "!= 0", "error_if": "!= 0"}
	maps.Copy(config, more)
	macro, status, failures := "macro.dbt.test_"+kind, "pass", any(0)
	if m, ok := config["macro"].(string); ok {
		macro = m
	}
	if s, ok := config["status"].(string); ok {
		status = s
	}
	if f, ok := config["failures"]; ok {
		failures = f
	}
	for _, k := range []string{"macro", "status", "failures"} {
		delete(config, k)
	}
	var namespace any
	if kind == "unique_combination_of_columns" {
		namespace, macro = "dbt_utils", "macro.dbt_utils.test_"+kind
	}
	name := on[strings.LastIndex(on, ".")+1:]
	kwargs := object{"model": "{{ get_where_subquery(ref('" + name + "')) }}"}
	if column != "" {
		kwargs["column_name"] = column
	}
	maps.Copy(kwargs, args)
	deps := []any{on}
	if to, ok := kwargs["to"].(string); ok {
		deps = []any{"model.shop." + to, on}
		kwargs["to"] = "ref('" + to + "')"
	}
	id := "test.shop." + kind + "_" + name + "_" + column
	w.nodes[id] = object{"unique_id": id, "name": kind + "_" + name + "_" + column, "resource_type": "test", "package_name": "shop", "column_name": column, "attached_node": on, "config": config,
		"test_metadata": object{"name": kind, "namespace": namespace, "kwargs": kwargs}, "depends_on": object{"macros": []any{macro, "macro.dbt.get_where_subquery"}, "nodes": deps}}
	if status != "" {
		w.results = append(w.results, object{"unique_id": id, "status": status, "failures": failures, "timing": []any{object{"name": "execute", "completed_at": "2026-12-20T01:00:00.000001Z"}}})
	}
}

// key puts unique and not_null on a column.
func (w *witness) key(on, column string) {
	w.test("unique", on, column, nil, nil)
	w.test("not_null", on, column, nil, nil)
}

// orders is a model with a semantic model of one measure over it.
func (w *witness) orders(measure object, dimensions ...any) {
	w.model("orders")
	w.semantics["semantic_model.shop.orders"] = object{"name": "orders", "entities": []any{object{"name": "order", "type": "primary", "expr": "order_id"}}, "measures": []any{measure}, "dimensions": dimensions, "depends_on": object{"nodes": []any{"model.shop.orders"}}}
}

func (w *witness) metric(name, kind string, params object, filter any, nodes ...any) {
	if len(nodes) == 0 {
		nodes = []any{"semantic_model.shop.orders"}
	}
	w.metrics["metric.shop."+name] = object{"name": name, "type": kind, "type_params": params, "filter": filter, "config": object{"enabled": true}, "depends_on": object{"nodes": nodes}}
}

func (w *witness) run() (map[string]object, error) {
	dir, err := os.MkdirTemp("", "witness")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	write := func(name string, content any) {
		raw, ok := content.(string)
		if !ok {
			b, _ := json.Marshal(content)
			raw = string(b)
		}
		if e := os.WriteFile(filepath.Join(dir, name), []byte(raw), 0o600); e != nil {
			err = e
		}
	}
	manifest := object{"metadata": object{"adapter_type": w.adapter, "dbt_version": "1.12.8"}, "nodes": w.nodes, "sources": w.sources, "metrics": w.metrics, "semantic_models": w.semantics, "exposures": w.exposures, "groups": object{}}
	maps.Copy(manifest, w.manifestMore)
	write("manifest.json", manifest)
	if w.rawResults != "" {
		write("run_results.json", w.rawResults)
	} else {
		write("run_results.json", object{"metadata": object{"generated_at": "2026-12-20T02:00:00Z"}, "args": w.args, "results": w.results})
	}
	if w.catalog != nil {
		write("catalog.json", w.catalog)
	}
	if err != nil {
		return nil, err
	}
	result, err := (&Source{}).Discover(context.Background(), pluginsdk.RawConfig{"target_path": dir, "project_name": "shop"})
	if err != nil {
		return nil, err
	}
	out := map[string]object{}
	for _, a := range result.Assets {
		wire, err := json.Marshal(a.Metadata)
		if err != nil {
			return nil, err
		}
		var metadata object
		if err := json.Unmarshal(wire, &metadata); err != nil {
			return nil, err
		}
		if _, path, ok := strings.Cut(*a.MRN, "/"+strings.ToLower(GetAdapter(w.adapter).Name())+"/"); ok {
			out[path] = metadata
		}
	}
	return out, nil
}

// table is what the plugin says of one table.
func (w *witness) table(t *testing.T, path string) object {
	t.Helper()
	got, err := w.run()
	require.NoError(t, err)
	require.Contains(t, got, path)
	return got[path]
}

// dbt 1.6 (manifest v10) writes a filter as {"where_sql_template": ...}, and only 1.7 and later as {"where_filters": [...]}. Without it the figure is of all rows.
func TestTesterMetricFilterInTheFormOfDbt16(t *testing.T) {
	paid := object{"where_sql_template": "{{ Dimension('order__status') }} = 'paid'"}
	w := newWitness()
	w.orders(object{"name": "revenue_m", "agg": "sum", "expr": "amount"}, object{"name": "status", "type": "categorical"})
	w.metric("a_paid", "simple", object{"measure": object{"name": "revenue_m"}}, paid)
	w.metric("b_paid", "simple", object{"measure": object{"name": "revenue_m", "filter": paid}}, nil)
	w.metric("c_share", "ratio", object{"numerator": object{"name": "revenue", "filter": paid}, "denominator": object{"name": "revenue"}}, nil)
	lines := strings.Split(w.table(t, "wh.marts.orders")["dbt_metrics"].(string), "\n")
	require.Len(t, lines, 3)
	assert.Contains(t, []string{"a_paid", "a_paid = sum(amount) where status = 'paid'"}, lines[0])
	assert.Contains(t, []string{"b_paid", "b_paid = sum(amount) where status = 'paid'"}, lines[1])
	assert.NotEqual(t, "c_share = revenue / revenue", lines[2])
}

// The parent's unique test shows it to be the parent also on the day it fails, when it only warns, when it has a where, and when it is written as a combination of one column.
func TestTesterWrongWayRoundWhenTheParentsKeyIsNotProven(t *testing.T) {
	for name, unique := range map[string]func(*witness, string){
		"fails today":         func(w *witness, on string) { w.test("unique", on, "id", nil, object{"status": "fail", "failures": 1}) },
		"only warns, not run": func(w *witness, on string) { w.test("unique", on, "id", nil, object{"severity": "warn", "status": ""}) },
		"looks at some rows":  func(w *witness, on string) { w.test("unique", on, "id", nil, object{"where": "not deleted"}) },
		"a combination of one": func(w *witness, on string) {
			w.test("unique_combination_of_columns", on, "", object{"combination_of_columns": []any{"id"}}, nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWitness()
			customers, orders := w.model("customers"), w.model("orders")
			unique(w, customers)
			w.test("not_null", customers, "id", nil, nil)
			w.test("relationships", orders, "customer_id", object{"to": "customers", "field": "id"}, nil)
			w.test("relationships", customers, "id", object{"to": "orders", "field": "customer_id"}, nil)
			assert.NotContains(t, w.table(t, "wh.marts.customers"), "foreign_keys", "every customer has an order, which does not make a customer point to one")
			if name == "looks at some rows" {
				// A child with one open order each is written down in just this way, so neither side can be told to be the parent and nothing is said.
				return
			}
			assert.Contains(t, w.table(t, "wh.marts.orders"), "foreign_keys")
		})
	}
}

// A project may write its own test of a built-in name, which then runs in its place. Its namespace is null too, and only depends_on.macros tells it from dbt's.
func TestTesterAProjectsOwnTestOfABuiltInName(t *testing.T) {
	own := func(kind string) object { return object{"macro": "macro.shop.test_" + kind} }
	w := newWitness()
	customers, orders := w.model("customers"), w.model("orders")
	w.key(customers, "id")
	w.test("unique", orders, "id", nil, own("unique"))
	w.test("not_null", orders, "id", nil, nil)
	w.test("relationships", orders, "customer_id", object{"to": "customers", "field": "id"}, own("relationships"))
	w.test("accepted_values", orders, "status", object{"values": []any{"new"}}, own("accepted_values"))
	got := w.table(t, "wh.marts.orders")
	assert.NotContains(t, got, "unique_keys")
	assert.NotContains(t, got, "foreign_keys")
	assert.NotContains(t, got, "accepted_values")
}

// A measure with a non-additive dimension, such as a balance, is taken at the last day and not added up over days.
func TestTesterANonAdditiveMeasureIsNoPlainSum(t *testing.T) {
	last := object{"name": "day", "window_choice": "max", "window_groupings": []any{"account"}}
	w := newWitness()
	w.orders(object{"name": "balance_m", "agg": "sum", "expr": "balance", "non_additive_dimension": last})
	w.metric("a_balance", "simple", object{"measure": object{"name": "balance_m"}}, nil)
	w.metric("b_balance", "simple", object{"metric_aggregation_params": object{"semantic_model": "orders", "agg": "sum", "expr": "balance", "non_additive_dimension": last}}, nil)
	metrics := w.table(t, "wh.marts.orders")["dbt_metrics"].(string)
	assert.NotRegexp(t, `a_balance = sum\(balance\)(\n|$)`, metrics)
	assert.NotRegexp(t, `b_balance = sum\(balance\)(\n|$)`, metrics, "the form of dbt 1.12")
}

func TestTesterARollingMetricOfDbt15IsNoPlainSum(t *testing.T) {
	w := newWitness()
	w.model("orders")
	w.metrics["metric.shop.rolling"] = object{"name": "rolling", "label": "Rolling", "calculation_method": "sum", "expression": "amount", "timestamp": "ordered_at", "window": object{"count": 14, "period": "day"}, "filters": []any{}, "depends_on": object{"nodes": []any{"model.shop.orders"}}}
	assert.NotEqual(t, "rolling = sum(amount): Rolling", w.table(t, "wh.marts.orders")["dbt_metrics"], "it adds up the last 14 days")
}

// Each filter stands in brackets of its own in the SQL dbt writes, a dimension is a whole expression, and a time dimension is cut to its grain.
func TestTesterAFilterKeepsItsMeaning(t *testing.T) {
	filter := func(templates ...string) any {
		var all []any
		for _, one := range templates {
			all = append(all, object{"where_sql_template": one})
		}
		return object{"where_filters": all}
	}
	const status = "{{ Dimension('order__status') }}"
	for name, c := range map[string]struct {
		filter any
		wrong  string
	}{
		"two filters, one with or":          {filter(status+" = 'paid' or "+status+" = 'sent'", "{{ Dimension('order__region') }} = 'EU'"), "m = sum(amount) where status = 'paid' or status = 'sent' and region = 'EU'"},
		"a dimension that is an expression": {filter("not {{ Dimension('order__is_ok') }}"), "m = sum(amount) where not status = 'paid' or status = 'sent'"},
		"a time dimension by month":         {filter("{{ TimeDimension('order__ordered', 'month') }} = '2026-01-01'"), "m = sum(amount) where ordered_at = '2026-01-01'"},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWitness()
			w.orders(object{"name": "revenue_m", "agg": "sum", "expr": "amount"}, object{"name": "status"}, object{"name": "region"}, object{"name": "is_ok", "expr": "status = 'paid' or status = 'sent'"},
				object{"name": "ordered", "type": "time", "expr": "ordered_at", "type_params": object{"time_granularity": "day"}})
			w.metric("m", "simple", object{"measure": object{"name": "revenue_m"}}, c.filter)
			assert.NotEqual(t, c.wrong, w.table(t, "wh.marts.orders")["dbt_metrics"])
		})
	}
}

// not_null where the column is not null can never fail, so it does not show the column to be filled.
func TestTesterNotNullOfFilledRowsAlone(t *testing.T) {
	w := newWitness()
	orders := w.model("orders")
	w.test("unique", orders, "id", nil, nil)
	w.test("not_null", orders, "id", nil, object{"where": "id is not null"})
	assert.NotContains(t, w.table(t, "wh.marts.orders"), "unique_keys")
}

// dbt build --empty builds and tests tables of no rows, and --sample a slice of days, so every test passes and none was held against the data.
func TestTesterARunOverNoOrSomeRowsIsNoPass(t *testing.T) {
	for name, args := range map[string]object{
		"--empty":  {"which": "build", "empty": true},
		"--sample": {"which": "build", "empty": false, "sample": object{"start": "2026-12-17T00:00:00Z", "end": "2026-12-20T00:00:00Z"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWitness()
			w.args = args
			w.key(w.model("orders"), "id")
			keys, _ := w.table(t, "wh.marts.orders")["unique_keys"].([]any)
			for _, k := range keys {
				assert.NotContains(t, k, "tested")
			}
		})
	}
}

// A fail_calc of one's own can let failures by with a count of 0.
func TestTesterAnOwnFailCalcAllowsFailures(t *testing.T) {
	w := newWitness()
	orders := w.model("orders")
	w.test("unique", orders, "id", nil, object{"fail_calc": "case when count(*) > 5 then count(*) else 0 end"})
	w.test("not_null", orders, "id", nil, nil)
	assert.NotContains(t, w.table(t, "wh.marts.orders"), "unique_keys")
}

// Snowflake and PostgreSQL can hold "id" and "ID" side by side. Which of them a test is said to be about changes from run to run.
func TestTesterColumnsThatDifferOnlyInCase(t *testing.T) {
	w := newWitness()
	w.adapter = "snowflake"
	orders := w.model("orders")
	w.key(orders, `"id"`)
	w.catalog = object{"sources": object{}, "nodes": object{orders: object{"unique_id": orders, "metadata": object{"type": "BASE TABLE", "database": "WH", "schema": "MARTS", "name": "ORDERS"},
		"columns": object{"id": object{"name": "id", "index": 1, "type": "TEXT"}, "ID": object{"name": "ID", "index": 2, "type": "TEXT"}}}}}
	for range 40 {
		keys, _ := w.table(t, "wh.marts.orders")["unique_keys"].([]any)
		for _, k := range keys {
			require.Equal(t, []any{"id"}, k.(object)["columns"])
		}
	}
}

// The file is there and says that a test fails, but it is cut short. Nothing in it can be told, and that is not the same as no test having run.
func TestTesterResultsThatCannotBeReadAreNoLeave(t *testing.T) {
	w := newWitness()
	w.test("accepted_values", w.model("orders"), "status", object{"values": []any{"new"}}, nil)
	w.rawResults = `{"metadata":{"generated_at":"2026-12-20T02:00:00Z"},"results":[{"unique_id":"test.shop.accepted_values_orders_status","status":"fail","failures":7},{"unique_id":"test.sh`
	assert.NotContains(t, w.table(t, "wh.marts.orders"), "accepted_values")
}

// On one line, what follows an SQL comment is part of the comment.
func TestTesterACommentInAMeasure(t *testing.T) {
	w := newWitness()
	w.orders(object{"name": "net_m", "agg": "sum", "expr": "amount -- before refunds\n - refund"})
	w.metric("net", "simple", object{"measure": object{"name": "net_m"}}, nil)
	assert.NotContains(t, w.table(t, "wh.marts.orders")["dbt_metrics"], "--")
}

// Half an expression gives a wrong figure, so one too long for a line is left out and the name kept.
func TestTesterALongExpressionIsNotCut(t *testing.T) {
	w := newWitness()
	w.orders(object{"name": "long_m", "agg": "sum", "expr": "case " + strings.Repeat("when code = 1 then amount * 2 ", 20) + "else 0 end"})
	w.metric("long", "simple", object{"measure": object{"name": "long_m"}}, nil)
	assert.NotContains(t, w.table(t, "wh.marts.orders")["dbt_metrics"], "…")
}

// With quote: false the values are SQL and not text, so 'A' in quotes is the value A.
func TestTesterAcceptedValuesWrittenAsSQL(t *testing.T) {
	w := newWitness()
	w.test("accepted_values", w.model("orders"), "grade", object{"values": []any{"'A'", "'B'"}, "quote": false}, nil)
	if values, ok := w.table(t, "wh.marts.orders")["accepted_values"].([]any); ok {
		assert.Equal(t, []any{"A", "B"}, values[0].(object)["values"])
	}
}

// dbt merges a source's meta into each of its tables, so the source's owner stands beside the table's owners.
func TestTesterATablesOwnersBeforeItsSources(t *testing.T) {
	w := newWitness()
	w.sources["source.shop.app.events"] = object{"unique_id": "source.shop.app.events", "name": "events", "identifier": "events", "source_name": "app", "resource_type": "source", "package_name": "shop", "database": "wh", "schema": "raw",
		"meta": object{"owner": "@platform", "owners": []any{"@events"}}, "source_meta": object{"owner": "@platform"}}
	assert.Equal(t, []any{"@events"}, w.table(t, "wh.raw.events")["owners"])
}

// used_by has a line for each exposure, so a newline in one makes another out of nothing.
func TestTesterANewlineInTheTypeOfAnExposure(t *testing.T) {
	w := newWitness()
	w.exposures["exposure.shop.a"] = object{"name": "a", "type": "x\nBoard pack (dashboard, owner Boss", "depends_on": object{"nodes": []any{w.model("orders")}}}
	usedBy, _ := w.table(t, "wh.marts.orders")["used_by"].(string)
	assert.NotContains(t, usedBy, "\n")
}

// Main reads none of these fields, so a form it does not know cost it nothing. Now one of them fails the whole run.
func TestTesterAnUnknownFormFailsNoRun(t *testing.T) {
	for name, change := range map[string]func(*witness, object){
		"groups":          func(w *witness, _ object) { w.manifestMore = object{"groups": []any{}} },
		"semantic_models": func(w *witness, _ object) { w.manifestMore = object{"semantic_models": []any{}} },
		"test_metadata":   func(_ *witness, test object) { test["test_metadata"] = "unique" },
		"kwargs":          func(_ *witness, test object) { test["test_metadata"].(object)["kwargs"] = []any{} },
		"column_name":     func(_ *witness, test object) { test["column_name"] = 2026 },
		"group":           func(_ *witness, test object) { test["group"] = object{"name": "finance"} },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWitness()
			w.key(w.model("orders"), "id")
			change(w, w.nodes["test.shop.unique_orders_id"].(object))
			_, err := w.run()
			assert.NoError(t, err)
		})
	}
}
