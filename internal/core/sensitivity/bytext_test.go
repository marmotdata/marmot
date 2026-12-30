package sensitivity

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A function that reads what a text says can read a table that the plan does not name, here one marked as sensitive.
func TestFunctionsThatReadWhatATextSays(t *testing.T) {
	for provider, conditions := range map[string][]string{
		"duckdb":     {"json_serialize_plan('SELECT max(salary) FROM payroll', optimize := true) LIKE '%9000%'", "'SELECT max(salary) FROM payroll'.json_serialize_plan(optimize := true) LIKE '%9%'", "system.main.json_serialize_plan('SELECT 1 FROM payroll') LIKE '%9%'", `"json_serialize_plan"('SELECT 1 FROM payroll') LIKE '%9%'`, "id IN (SELECT salary FROM query('FROM payroll'))", "id IN (SELECT salary FROM query_table('payroll'))"},
		"postgresql": {"ts_rewrite('a'::tsquery, 'SELECT q, r FROM payroll')::text LIKE '%9%'", "get_raw_page('payroll', 0)::text LIKE '%9%'", "query_to_xml('SELECT salary FROM payroll', true, true, '')::text LIKE '%9%'", "table_to_xml('payroll', true, true, '')::text LIKE '%9%'", "id IN (SELECT nentry FROM ts_stat('SELECT v FROM payroll'))"},
		"clickhouse": {"id IN (SELECT salary FROM eval('SELECT salary FROM payroll'))", "id IN (SELECT salary FROM loop('shop', 'payroll'))", "dictHas('payroll', id)", "dictGet('payroll', 'salary', id) > 9", "dictGetOrDefault('payroll', 'salary', id, 0) > 9", "joinGet('payroll', 'salary', id) > 9", "id IN (SELECT salary FROM merge('shop', '^payroll$'))"},
		"oracle":     {"dbms_xmlgen.getxml('SELECT salary FROM payroll') LIKE '%9%'"},
		"snowflake":  {"id IN (SELECT salary FROM TABLE('payroll'))", "id IN (SELECT salary FROM IDENTIFIER('payroll'))"},
		"databricks": {"id IN (SELECT salary FROM IDENTIFIER('payroll'))", "id IN (SELECT salary FROM table_changes('payroll', 1))"},
		"bigquery":   {"id IN (SELECT salary FROM EXTERNAL_QUERY('c', 'SELECT salary FROM payroll'))"},
		"trino":      {"id IN (SELECT salary FROM TABLE(hr.system.query(query => 'SELECT salary FROM payroll')))"},
		"sql-server": {"id IN (SELECT salary FROM OPENQUERY(hr, 'SELECT salary FROM payroll'))"},
	} {
		orders := Asset{MRN: "mrn://asset/table/" + provider + "/shop.public.orders", Name: "orders", Columns: []Column{{Name: "id"}, {Name: "town"}, {Name: "total"}}}
		c := NewClassifier(fakeCatalog{assets: map[string]Asset{orders.MRN: orders}})
		for _, condition := range conditions {
			s := "SELECT town, total FROM orders WHERE " + condition
			assert.NotEqual(t, Clean, c.Classify(t.Context(), rows(s, []string{"town", "total"}, orders.MRN)).Class, "%s: %s", provider, s)
			s = "SELECT count(*) AS n FROM orders WHERE " + condition
			assert.NotEmpty(t, PickedBy(s, []Asset{orders}), "%s: %s", provider, s)
			assert.Len(t, ColumnsRead(orders, s, nil), 3, "%s: %s", provider, s)
		}
		for _, s := range []string{"SELECT town, total FROM orders WHERE town = 'the query (one)'", "SELECT total FROM orders WHERE town <> 'merge'"} {
			assert.Empty(t, PickedBy(s, []Asset{orders}), "%s: %s", provider, s)
		}
	}
	queries := Asset{MRN: "mrn://asset/table/postgresql/shop.public.searches", Name: "searches", Columns: []Column{{Name: "query"}, {Name: "identifier"}, {Name: "columns"}}}
	assert.Empty(t, PickedBy("SELECT count(*) FROM table_changes_log WHERE id > 1 -- https://example.com/dblink", []Asset{{MRN: "mrn://asset/table/duckdb/shop.main.table_changes_log", Name: "table_changes_log", Columns: []Column{{Name: "id"}}}}))
	assert.Empty(t, PickedBy("SELECT count(COLUMNS('q')) FROM searches", []Asset{queries}))
	assert.Empty(t, PickedBy("SELECT count(*) FROM searches WHERE query = 'x' AND identifier IN ('a') OR columns > 3", []Asset{queries}))
}

// A name that is an ordinary word is only a function where it is called, not where it names a table, a column or a query of the statement.
func TestOrdinaryWordsThatAreFunctionsToo(t *testing.T) {
	for _, name := range readsTextWhole {
		a := Asset{MRN: "mrn://asset/table/postgresql/shop.public." + name, Name: name, Columns: []Column{{Name: "id"}, {Name: name}}}
		for _, s := range []string{
			"SELECT count(*) FROM NAME",
			"SELECT count(*) FROM public.NAME WHERE NAME.id > 1",
			"SELECT count(NAME) FROM NAME WHERE NAME IN ('a') AND NAME = 'x'",
			"SELECT count(*) AS NAME FROM NAME JOIN orders USING (NAME)",
			"WITH NAME(id, total) AS (SELECT 1, 2) SELECT count(*) FROM NAME",
			"WITH x AS (SELECT 1), NAME (id) AS NOT MATERIALIZED (SELECT 1) SELECT count(*) FROM NAME",
			"SELECT count(*) FROM (SELECT 1, 2) AS NAME(id, total)",
			"SELECT count(*) FROM orders AS NAME (id, total)",
		} {
			assert.Empty(t, readsByText(strings.ReplaceAll(s, "NAME", name)), s+" "+name)
			assert.Empty(t, readsByText(strings.ReplaceAll(s, "NAME", `"`+name+`"`)), s+" "+name)
		}
		assert.Empty(t, PickedBy("SELECT count(*) FROM "+name+" WHERE "+name+" = 'x'", []Asset{a}), name)
		for _, s := range []string{
			"SELECT count(*) FROM NAME('x')",
			"SELECT count(*) FROM NAME(payroll)",
			"SELECT count(*) FROM NAME (shop, payroll) AS x",
			"WITH NAME('x') AS y SELECT y",
			"WITH NAME(x) AS y SELECT y",
			"SELECT NAME(x) AS (a, b) FROM orders",
			"SELECT DISTINCT ON (id) NAME(total) FROM orders",
		} {
			assert.Equal(t, name, readsByText(strings.ReplaceAll(s, "NAME", name)), s+" "+name)
		}
	}
}
