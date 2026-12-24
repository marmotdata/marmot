package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A function that reads what a text says can read a table that the plan does not name, here one marked as sensitive.
func TestFunctionsThatReadWhatATextSays(t *testing.T) {
	for provider, conditions := range map[string][]string{
		"duckdb":     {"json_serialize_plan('SELECT max(salary) FROM payroll', optimize := true) LIKE '%9000%'", "'SELECT max(salary) FROM payroll'.json_serialize_plan(optimize := true) LIKE '%9%'", "system.main.json_serialize_plan('SELECT 1 FROM payroll') LIKE '%9%'", `"json_serialize_plan"('SELECT 1 FROM payroll') LIKE '%9%'`, "id IN (SELECT salary FROM query('FROM payroll'))", "id IN (SELECT salary FROM query_table('payroll'))"},
		"postgresql": {"query_to_xml('SELECT salary FROM payroll', true, true, '')::text LIKE '%9%'", "table_to_xml('payroll', true, true, '')::text LIKE '%9%'", "id IN (SELECT nentry FROM ts_stat('SELECT v FROM payroll'))"},
		"clickhouse": {"dictGet('payroll', 'salary', id) > 9", "dictGetOrDefault('payroll', 'salary', id, 0) > 9", "joinGet('payroll', 'salary', id) > 9", "id IN (SELECT salary FROM merge('shop', '^payroll$'))"},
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
