package dbt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func key(tested string, columns ...any) map[string]any {
	return withDay(map[string]any{"columns": columns, "source": "dbt"}, tested)
}

func withDay(fact map[string]any, tested string) map[string]any {
	if tested != "" {
		fact["tested"] = tested
	}
	return fact
}

func TestFactsOfAProject(t *testing.T) {
	for path, version := range map[string]string{"testdata/facts": "1.12", "testdata/facts_dbt15": "1.5"} {
		t.Run(version, func(t *testing.T) {
			got := discover(t, path, nil)
			const day = "2026-12-24"

			orders := got[pgTable+"marts.orders"]
			assert.Equal(t, []any{key(day, "order_id")}, orders["unique_keys"], "unique on amount fails")
			assert.NotContains(t, orders, "accepted_values", "one test fails and the other is switched off")
			var joins []string
			for _, k := range orders["foreign_keys"].([]any) {
				ref := k.(map[string]any)
				assert.Equal(t, "dbt", ref["source"])
				assert.Equal(t, day, ref["tested"])
				joins = append(joins, ref["columns"].([]any)[0].(string)+" -> "+ref["referenced_table"].(string)+"."+ref["referenced_columns"].([]any)[0].(string))
			}
			assert.ElementsMatch(t, []string{"customer_id -> marts.customers.customer_id", "country -> marts.country_codes.code"}, joins)
			assert.Equal(t, "Weekly sales (dashboard, owner Ana Pop)", orders["used_by"])
			assert.Equal(t, []any{"Finance data"}, orders["owners"])
			assert.Equal(t, "dbt group finance", orders["owners_from"])
			dated := ", dated by current_date"
			if version == "1.5" {
				dated = "" // Its metric names no time column.
			}
			assert.Contains(t, orders["dbt_metrics"], "revenue = sum(amount) where status = 'paid'"+dated+": Money from")

			assert.Equal(t, []any{key(day, "order_id", "line_no")}, got[pgTable+"marts.order_lines"]["unique_keys"])
			assert.Equal(t, []any{"crm-team"}, got[pgTable+"marts.customers"]["owners"])
			assert.Equal(t, []any{"crm-team"}, got["mrn://asset/model/dbt/dbt_witness.marts.customers"]["owners"])

			assert.Equal(t, []any{key(day, "id")}, got[pgTable+"raw.app_customers"]["unique_keys"], "a source goes by its identifier")
			source := got[pgTable+"raw.orders"]
			assert.Equal(t, []any{map[string]any{"column": "status", "values": []any{"new", "paid", "sent"}, "source": "dbt", "tested": day}}, source["accepted_values"])
			assert.Equal(t, []any{"@platform"}, source["owners"])
			for mrn, metadata := range got {
				assert.NotContains(t, metadata, "primary_key", mrn)
			}
		})
	}
}

// dbt docs generate writes run_results.json anew with success for every test and runs none, so the failures of the build before it are gone.
func TestResultsOfDocsGenerateGiveNoDay(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.CopyFS(dir, os.DirFS("testdata/facts")))
	require.NoError(t, os.Rename(filepath.Join(dir, "docs_generate_run_results.json"), filepath.Join(dir, "run_results.json")))
	got := discover(t, dir, nil)
	assert.Equal(t, []any{key("", "customer_id")}, got[pgTable+"marts.customers"]["unique_keys"])
	assert.NotContains(t, got[pgTable+"marts.orders"]["foreign_keys"].([]any)[0], "tested")
}

func TestMetricsMadeOfOthers(t *testing.T) {
	assert.Equal(t, "aov = revenue / order_count: Average order value\norder_count = count(order_id), dated by current_date: Orders\nrevenue = sum(amount) where status = 'paid', dated by current_date: Money from paid orders",
		discover(t, "testdata/facts", nil)[pgTable+"marts.orders"]["dbt_metrics"])
}

func TestFactsCanBeSwitchedOff(t *testing.T) {
	for mrn, metadata := range discover(t, "testdata/facts", pluginsdk.RawConfig{"include_facts": false}) {
		for _, name := range []string{"unique_keys", "foreign_keys", "accepted_values", "dbt_metrics", "used_by", "owners"} {
			assert.NotContains(t, metadata, name, mrn)
		}
	}
}

// columnTest is a generic test on a column of a model, with more arguments and config.
func columnTest(id, kind, on, column, args, config string, others ...string) string {
	deps := `"model.shop.` + on + `"`
	for _, o := range others {
		deps = `"` + o + `",` + deps
	}
	return `"test.shop.` + id + `":{"unique_id":"test.shop.` + id + `","name":"` + id + `","resource_type":"test","package_name":"shop","column_name":"` + column + `","attached_node":"model.shop.` + on +
		`","test_metadata":{"name":"` + kind + `","namespace":null,"kwargs":{"column_name":"` + column + `","model":"{{ get_where_subquery(ref('` + on + `')) }}"` + args + `}},"config":{` + config + `},"depends_on":{"nodes":[` + deps + `]}}`
}

func result(id, status string, failures string) string {
	return `{"unique_id":"test.shop.` + id + `","status":"` + status + `","failures":` + failures + `,"timing":[{"name":"compile","completed_at":"2026-11-30T23:59:00Z"},{"name":"execute","completed_at":"2026-11-30T23:59:59Z"}]}`
}

func TestWhatATestsResultSaysOfIt(t *testing.T) {
	const orders = "mrn://asset/table/postgresql/wh.marts.orders"
	for name, c := range map[string]struct {
		config, results string
		believed        bool
		day             string
	}{
		"no results at all": {"", "", true, ""},
		"passed":            {"", result("a", "pass", "0"), true, "2026-11-30"},
		"failed":            {"", result("a", "fail", "3"), false, ""},
		"warned":            {`"severity":"warn"`, result("a", "warn", "3"), false, ""},
		"passed for a threshold above its faults": {`"error_if":">10"`, result("a", "pass", "3"), false, ""},
		"could not run": {"", result("a", "error", "null"), false, ""},
		"skipped":       {"", result("a", "skipped", "null"), true, ""},
		"written by docs generate, which runs none":           {"", result("a", "success", "null"), true, ""},
		"only a warning, and nobody can say it passed":        {`"severity":"WARN"`, "", false, ""},
		"some failures allowed, and nobody can say it passed": {`"error_if":">10"`, "", false, ""},
		"a warning that passed":                               {`"severity":"WARN"`, result("a", "pass", "0"), true, "2026-11-30"},
		"switched off":                                        {`"enabled":false`, "", false, ""},
		"narrowed to some rows":                               {`"where":"created_at > current_date - 3"`, result("a", "pass", "0"), false, ""},
		"narrowed to the filled rows":                         {`"where":"status is not null"`, "", true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := project(t, "postgres", model("orders", "")+","+columnTest("a", "accepted_values", "orders", "status", `,"values":["new"]`, c.config), "", c.results, "")
			got := discover(t, dir, nil)[orders]
			if !c.believed {
				assert.NotContains(t, got, "accepted_values")
				return
			}
			assert.Equal(t, []any{withDay(map[string]any{"column": "status", "values": []any{"new"}, "source": "dbt"}, c.day)}, got["accepted_values"])
		})
	}
}

func TestAKeyNeedsBothItsTests(t *testing.T) {
	unique, filled := columnTest("u", "unique", "orders", "id", "", ""), columnTest("n", "not_null", "orders", "id", "", "")
	for name, c := range map[string]struct {
		tests, results string
		keys           any
	}{
		"unique alone":     {unique, "", nil},
		"not_null fails":   {unique + "," + filled, result("u", "pass", "0") + "," + result("n", "fail", "1"), nil},
		"one has no day":   {unique + "," + filled, result("u", "pass", "0"), []any{key("", "id")}},
		"an expression":    {columnTest("u", "unique", "orders", "id || '-' || line", "", "") + "," + columnTest("n", "not_null", "orders", "id || '-' || line", "", ""), "", nil},
		"both of a column": {unique + "," + filled, "", []any{key("", "id")}},
	} {
		t.Run(name, func(t *testing.T) {
			dir := project(t, "postgres", model("orders", "")+","+c.tests, "", c.results, "")
			assert.Equal(t, c.keys, discover(t, dir, nil)["mrn://asset/table/postgresql/wh.marts.orders"]["unique_keys"])
		})
	}
}

func TestWhichWayARelationshipPoints(t *testing.T) {
	const customers, orders = "model.shop.customers", "model.shop.orders"
	key := columnTest("u", "unique", "customers", "id", "", "")
	every := columnTest("r", "relationships", "customers", "id", `,"to":"ref('orders')","field":"customer_id"`, "", orders)
	nodes := model("customers", "") + "," + model("orders", "") + ","

	got := discover(t, project(t, "postgres", nodes+key+","+every, "", "", ""), nil)
	assert.NotContains(t, got["mrn://asset/table/postgresql/wh.marts.customers"], "foreign_keys", "every customer has an order, which does not make a customer point to one")

	right := columnTest("r", "relationships", "orders", "customer_id", `,"to":"ref('customers')","field":"id"`, "", customers)
	narrowed := columnTest("r2", "relationships", "orders", "owner_id", `,"to":"ref('customers')","field":"id"`, `"where":"owner_type = 'customer'"`, customers)
	got = discover(t, project(t, "postgres", nodes+key+","+right+","+narrowed, "", "", ""), nil)
	assert.Equal(t, []any{map[string]any{"name": "r", "columns": []any{"customer_id"}, "referenced_table": "marts.customers", "referenced_columns": []any{"id"}, "source": "dbt"}},
		got["mrn://asset/table/postgresql/wh.marts.orders"]["foreign_keys"], "owner_id points to a customer in some rows only")

	parent := columnTest("p", "relationships", "customers", "parent_id", `,"to":"ref('customers')","field":"id"`, "")
	got = discover(t, project(t, "postgres", nodes+parent, "", "", ""), nil)
	assert.Len(t, got["mrn://asset/table/postgresql/wh.marts.customers"]["foreign_keys"], 1, "a table may point to itself")
}

func TestATargetIsNamedInManyWays(t *testing.T) {
	versioned := func(v, more string) string {
		return `"model.shop.customers.v` + v + `":{"unique_id":"model.shop.customers.v` + v + `","name":"customers","alias":"customers_v` + v + `","resource_type":"model","package_name":"shop","database":"wh","schema":"marts","version":` + v + `,"latest_version":2` + more + `}`
	}
	both := []string{"model.shop.customers.v1", "model.shop.customers.v2"}
	for name, c := range map[string]struct {
		to    string
		deps  []string
		table any
	}{
		"the latest version":     {`ref('customers')`, both, "marts.customers_v2"},
		"a version":              {`ref('customers', v=1)`, both, "marts.customers_v1"},
		"a package":              {`ref(\"shop\", \"customers\", version=2)`, both, "marts.customers_v2"},
		"another package":        {`ref('crm', 'customers')`, both, nil},
		"a variable":             {`var('customers_table')`, both[:1], "marts.customers_v1"},
		"a variable, two others": {`var('customers_table')`, both, nil},
		"a source elsewhere":     {`source('crm', 'people')`, []string{"source.shop.crm.people"}, "other.raw.people_2026"},
		"an ephemeral model":     {`ref('eph')`, []string{"model.shop.eph"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			nodes := model("orders", "") + "," + versioned("1", "") + "," + versioned("2", "") + `,"model.shop.eph":{"unique_id":"model.shop.eph","name":"eph","resource_type":"model","package_name":"shop","database":"wh","schema":"marts","config":{"materialized":"ephemeral"}},` +
				columnTest("r", "relationships", "orders", "customer_id", `,"to":"`+c.to+`","field":"id"`, "", c.deps...)
			source := `"source.shop.crm.people":{"unique_id":"source.shop.crm.people","name":"people","source_name":"crm","identifier":"people_2026","resource_type":"source","package_name":"shop","database":"other","schema":"raw"}`
			got := discover(t, project(t, "postgres", nodes, source, "", ""), nil)["mrn://asset/table/postgresql/wh.marts.orders"]
			if c.table == nil {
				assert.NotContains(t, got, "foreign_keys")
				return
			}
			require.Contains(t, got, "foreign_keys")
			assert.Equal(t, c.table, got["foreign_keys"].([]any)[0].(map[string]any)["referenced_table"])
		})
	}
}

// Snowflake holds names in capitals that a project writes in lower case, and a column can go while its tests stay.
func TestNamesAreTheWarehouses(t *testing.T) {
	built := func(table, columns string) string {
		return `"model.shop.` + table + `":{"metadata":{"type":"BASE TABLE","database":"WH","schema":"MARTS","name":"` + table + `"},"columns":{` + columns + `}}`
	}
	catalog := `{"nodes":{` + built("ORDERS", "") + `,` + built("orders", `"CUSTOMER_ID":{"name":"CUSTOMER_ID"}`) + `,` + built("customers", `"ID":{"name":"ID"}`) + `},"sources":{}}`
	nodes := model("orders", "") + "," + model("customers", "") + "," +
		columnTest("r", "relationships", "orders", "customer_id", `,"to":"ref('customers')","field":"id"`, "", "model.shop.customers") + "," +
		columnTest("v", "accepted_values", "orders", "gone", `,"values":["a"]`, "")
	got := discover(t, project(t, "snowflake", nodes, "", "", catalog), nil)["mrn://asset/table/snowflake/wh.marts.orders"]
	assert.NotContains(t, got, "accepted_values")
	ref := got["foreign_keys"].([]any)[0].(map[string]any)
	assert.Equal(t, []any{"CUSTOMER_ID"}, ref["columns"])
	assert.Equal(t, []any{"ID"}, ref["referenced_columns"])
	assert.Equal(t, "MARTS.customers", ref["referenced_table"])
}

func TestOwnersOfASecondSourceOfOneTable(t *testing.T) {
	source := func(name, meta string) string {
		return `"source.shop.` + name + `.orders":{"unique_id":"source.shop.` + name + `.orders","name":"orders","source_name":"` + name + `","resource_type":"source","package_name":"shop","database":"wh","schema":"raw","source_meta":{` + meta + `}}`
	}
	got := discover(t, project(t, "postgres", "", source("app", "")+","+source("legacy", `"owner":["Ana",{"email":"ben@example.com"}]`), "", ""), nil)
	require.Len(t, got, 1)
	assert.Equal(t, []any{"Ana", "ben@example.com"}, got["mrn://asset/table/postgresql/wh.raw.orders"]["owners"])
}

func TestAMetricInAnUnknownFormLeavesOutOnlyItself(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"metadata":{"adapter_type":"postgres"},"nodes":{`+model("orders", "")+`},
		"metrics":{"metric.shop.a":{"name":["a"]},
			"metric.shop.b":{"name":"b","type":"simple","type_params":{"metric_aggregation_params":{"semantic_model":"orders","agg":"count_distinct","expr":"customer_id"}},"depends_on":{"nodes":["model.shop.orders"]}},
			"metric.shop.c":{"name":"c","type":"simple","type_params":{"metric_aggregation_params":{"agg":"percentile","expr":"amount"}},"depends_on":{"nodes":["model.shop.orders"]}},
			"metric.shop.d":{"name":"d","label":"Orders abroad","type":"simple","filter":{"where_filters":[{"where_sql_template":"{{ Dimension('customer__region') }} = 'EU'"}]},"type_params":{"metric_aggregation_params":{"agg":"count","expr":"id"}},"depends_on":{"nodes":["model.shop.orders"]}}}}`), 0o600))
	assert.Equal(t, "b = count(distinct customer_id)\nc (how it is worked out is left out here: its aggregation takes more than its name to say)\nd (how it is worked out is left out here: its filter is on time, on another table or in a form of its own): Orders abroad", discover(t, dir, nil)["mrn://asset/table/postgresql/wh.marts.orders"]["dbt_metrics"], "a percentile and a filter on another table can't be said in a line, so they are not said by half")
}

// dbt writes the table a contract points to as the warehouse calls it.
func TestAContractsForeignKeyMayNameTheTable(t *testing.T) {
	for to, keeps := range map[string]bool{`"wh"."marts"."customers"`: false, "marts.customers": false, `"wh"."other"."customers"`: true} {
		w := newWitness()
		w.model("customers")
		orders := w.model("orders")
		w.test("relationships", "model.shop.customers", "id", object{"to": "orders", "field": "customer_id"}, nil)
		for _, form := range []object{{"to": to, "to_columns": []any{"id"}}, {"expression": to + " (id) on delete cascade"}} {
			form["type"], form["columns"] = "foreign_key", []any{"customer_id"}
			w.nodes[orders].(object)["constraints"] = []any{form}
			got, err := w.run()
			require.NoError(t, err)
			assert.Equal(t, keeps, got["wh.marts.customers"]["foreign_keys"] != nil, form)
		}
	}
}

// Tests, owners and exposures of a snapshot are read as a model's are.
func TestFactsOfASnapshot(t *testing.T) {
	test := func(id, kind, args, config string) string {
		return `"test.shop.` + id + `":{"unique_id":"test.shop.` + id + `","name":"` + id + `","resource_type":"test","package_name":"shop","depends_on":{"nodes":["snapshot.shop.past"` + map[bool]string{true: `,"model.shop.customers"`}[kind == "relationships"] + `]},"attached_node":"snapshot.shop.past","config":{` + config + `},"test_metadata":{"name":"` + kind + `","kwargs":{` + args + `}}}`
	}
	past := `"snapshot.shop.past":{"unique_id":"snapshot.shop.past","name":"past","resource_type":"snapshot","package_name":"shop","database":"wh","schema":"snap","meta":{"owner":"Ana Pop"},"config":{"materialized":"snapshot"}}`
	nodes := strings.Join([]string{past, model("customers", ""),
		test("u", "unique", `"column_name":"dbt_scd_id"`, ""), test("n", "not_null", `"column_name":"dbt_scd_id"`, ""),
		test("current", "unique", `"column_name":"id"`, `"where":"dbt_valid_to is null"`), test("filled", "not_null", `"column_name":"id"`, ""),
		test("fk", "relationships", `"column_name":"customer_id","to":"ref('customers')","field":"id"`, ""),
		test("values", "accepted_values", `"column_name":"status","values":["new","paid"]`, ""),
	}, ",")
	passed := strings.Join([]string{result("u", "pass", "0"), result("n", "pass", "0"), result("current", "pass", "0"), result("filled", "pass", "0")}, ",")
	got := discover(t, project(t, "postgres", nodes, "", passed, ""), nil)["mrn://asset/table/postgresql/wh.snap.past"]
	assert.Equal(t, []any{key("2026-11-30", "dbt_scd_id")}, got["unique_keys"], "id is unique among the current rows alone")
	require.Len(t, got["foreign_keys"], 1)
	assert.Equal(t, "marts.customers", got["foreign_keys"].([]any)[0].(map[string]any)["referenced_table"])
	require.Len(t, got["accepted_values"], 1)
	assert.Equal(t, []any{"Ana Pop"}, got["owners"])
}
