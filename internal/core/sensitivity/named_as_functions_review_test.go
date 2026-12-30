package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Calls that ClickHouse 26.12 runs, beside a name given by WITH or AS or a comment that looks like one. None may be clean and open to a link.
func TestReviewACallBesideANameIsNeverClean(t *testing.T) {
	orders := Asset{MRN: "mrn://asset/table/clickhouse/shop.orders", Name: "orders", Columns: []Column{{Name: "id"}, {Name: "town"}}}
	c := NewClassifier(fakeCatalog{assets: map[string]Asset{orders.MRN: orders}})
	for _, from := range []string{
		"loop(shop, payroll)",
		`"loop"(shop, payroll)`,
		"loop(shop, payroll) AS x",
		"-- as\n loop(shop, payroll)",
		"/* as */ loop(shop, payroll)",
		"// as\n loop(shop, payroll)",
		"# as\n loop(shop, payroll)",
		"loop(shop, payroll) // as (select\n",
		"orders \"as\", loop(shop, payroll)",
		"orders AS loop(id, town), loop(shop, payroll)",
	} {
		for _, s := range []string{
			"SELECT count(*) AS n FROM orders WHERE id IN (SELECT salary FROM " + from + " LIMIT 2)",
			"WITH loop(salary, x) AS (SELECT 1, 1) SELECT count(*) AS n FROM orders WHERE id IN (SELECT salary FROM " + from + " LIMIT 2)",
			"WITH loop(shop, payroll) AS (SELECT 1, 1) SELECT count(*) AS n FROM orders, " + from,
		} {
			held := c.Classify(t.Context(), rows(s, []string{"n"}, orders.MRN))
			assert.False(t, held.Class == Clean && PickedBy(s, []Asset{orders}) == "", s)
		}
	}
}
