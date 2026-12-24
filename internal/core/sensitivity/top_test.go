package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTheTopOfASQLServerQuery(t *testing.T) {
	const orders, people, postgres = "mrn://asset/table/sql-server/shop.dbo.orders", "mrn://asset/table/sql-server/shop.dbo.people", "mrn://asset/table/postgresql/shop.public.orders"
	columns := []Column{{Name: "sku"}, {Name: "status"}, {Name: "email"}}
	c := NewClassifier(setUpCatalog{fakeCatalog{assets: map[string]Asset{
		orders:   {MRN: orders, Name: "orders", Schema: "dbo", Database: "shop", Columns: columns},
		postgres: {MRN: postgres, Name: "orders", Columns: columns},
		people:   {MRN: people, Name: "people", Schema: "dbo", Database: "shop", Tags: []string{"pii"}, Columns: columns},
	}}, map[string]string{"database": "shop"}})
	for _, tc := range []struct {
		statement string
		columns   []string
		table     string
		clean     bool
	}{
		{"SELECT TOP 10 sku FROM orders", []string{"sku"}, orders, true},
		{"SELECT TOP (10) sku FROM orders", []string{"sku"}, orders, true},
		{"select top(10) sku from orders", []string{"sku"}, orders, true},
		{"SELECT TOP 10 PERCENT sku FROM orders", []string{"sku"}, orders, true},
		{"SELECT TOP (10) PERCENT WITH TIES sku FROM orders ORDER BY sku", []string{"sku"}, orders, true},
		{"SELECT TOP 10 WITH TIES sku FROM orders ORDER BY sku", []string{"sku"}, orders, true},
		{"SELECT DISTINCT TOP 10 sku FROM orders", []string{"sku"}, orders, true},
		{"SELECT ALL TOP (10) sku FROM orders", []string{"sku"}, orders, true},
		{"SELECT TOP 10 status, count(*) AS n FROM orders GROUP BY status ORDER BY n DESC", []string{"status", "n"}, orders, true},
		{"SELECT TOP (5) WITH TIES status, count(*) AS n FROM orders GROUP BY status ORDER BY n DESC", []string{"status", "n"}, orders, true},
		{"SELECT sku FROM (SELECT TOP 10 sku FROM orders ORDER BY status) x", []string{"sku"}, orders, true},
		{"SELECT TOP 1 count(*) AS n FROM people", []string{"n"}, people, true},

		{"SELECT TOP 10 email FROM orders", []string{"email"}, orders, false},
		{"SELECT TOP 10 * FROM orders", []string{"sku", "status", "email"}, orders, false},
		{"SELECT TOP (10) PERCENT o.* FROM orders o", []string{"a", "b", "c"}, orders, false},
		{"SELECT DISTINCT TOP 10 * FROM orders", []string{"a", "b", "c"}, orders, false},
		{"SELECT TOP 10 email AS v, count(*) AS n FROM orders GROUP BY email", []string{"v", "n"}, orders, false},
		{"SELECT TOP 10 status, count(*) AS n FROM people GROUP BY status", []string{"status", "n"}, people, false},
		{"SELECT TOP 10 sku FROM people", []string{"sku"}, people, false},
		{"SELECT TOP 10 sku FROM other", []string{"sku"}, orders, false},
		{"SELECT TOP 10 peek(sku) FROM orders", []string{"v"}, orders, false},
		{"SELECT TOP (peek(1)) sku FROM orders", []string{"sku"}, orders, false},
		{"SELECT TOP (SELECT max(id) FROM other) sku FROM orders", []string{"sku"}, orders, false},
		{"SELECT TOP (10 sku FROM orders", []string{"sku"}, orders, false},
		{"SELECT TOP 10 WITH sku FROM orders", []string{"sku"}, orders, false},
		{"SELECT sku FROM orders WHERE TOP 10 sku > 1", []string{"sku"}, orders, false},
		// Elsewhere it is a function somebody made
		{"SELECT top(10) sku FROM orders", []string{"sku"}, postgres, false},
	} {
		got := c.Classify(t.Context(), rows(tc.statement, tc.columns, tc.table))
		assert.Equal(t, tc.clean, got.Class == Clean, "%s on %s: %s", tc.statement, tc.table, got.Why)
	}
}
