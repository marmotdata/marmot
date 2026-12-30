package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Functions of the engines' own lists that read what a text names and stand where a value does, so that a plan can look whole without the table: dictHas and dictIsIn from ClickHouse's system.functions, the others from the vendors' documentation.
func TestReviewMoreFunctionsThatReadWhatATextNames(t *testing.T) {
	for provider, conditions := range map[string][]string{
		"clickhouse": {"dictHas('shop.payroll', id)", "dictIsIn('shop.payroll', id, 7)", "hasColumnInTable('shop', 'payroll', 'salary')"},
		"snowflake":  {`SNOWFLAKE.CORTEX.SEARCH_PREVIEW('hr.payroll', '{"query": "Ana Ruiz", "columns": ["salary"]}')::text LIKE '%9%'`, "SNOWFLAKE.CORTEX.DATA_AGENT_RUN('hr.agent', '{}') LIKE '%9%'"},
		"postgresql": {"ts_rewrite('a'::tsquery, 'SELECT t, s FROM payroll')::text <> ''", "get_raw_page('payroll', 0)::text LIKE '%Ana%'"},
		"oracle":     {"urifactory.geturi('/oradb/HR/PAYROLL').getclob() LIKE '%9%'", "dbms_xmlquery.getxml('SELECT * FROM payroll') LIKE '%9%'"},
	} {
		orders := Asset{MRN: "mrn://asset/table/" + provider + "/shop.public.orders", Name: "orders", Columns: []Column{{Name: "id"}, {Name: "town"}, {Name: "total"}}}
		for _, condition := range conditions {
			s := "SELECT count(*) AS n FROM orders WHERE " + condition
			assert.NotEmpty(t, PickedBy(s, []Asset{orders}), "%s: %s", provider, s)
		}
	}
}
