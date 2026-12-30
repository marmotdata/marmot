package tablefacts

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func TestAJoinTheStatementHasIsNotTold(t *testing.T) {
	t.Parallel()
	one := foundJoin("customer_id", "shop.customers")
	two := foundJoin("customer_id", "shop.customers", func(j *KnownJoin) {
		j.Columns, j.ToColumns = []string{"customer_id", "shop"}, []string{"id", "shop"}
	})
	for statement, told := range map[string]bool{
		"SELECT 1 FROM shop.orders o JOIN shop.customers c ON c.id = o.customer_id":                              false,
		"SELECT 1 FROM shop.orders o JOIN shop.customers AS c ON o.customer_id=c.id WHERE 1 = 1":                 false,
		`SELECT 1 FROM "shop"."orders" o LEFT JOIN "shop"."customers" ON "o"."customer_id" = "customers"."id"`:   false,
		"SELECT 1 FROM orders, customers c WHERE customer_id = c.id":                                             false,
		"SELECT 1 FROM orders o, shops s, customers c WHERE s.id = o.shop_id AND o.customer_id = c.id":           false,
		"SELECT 1 FROM orders o JOIN customers c ON c.id::text = o.customer_id":                                  true,
		"SELECT 1 FROM orders o JOIN customers c ON c.number = o.customer_id":                                    true,
		"SELECT 1 FROM orders o JOIN customers c ON c.id = o.id":                                                 true,
		"SELECT 1 FROM orders o JOIN customers c ON c.id = o.customer_id + 1":                                    true,
		"SELECT 1 FROM orders o JOIN customers c ON 1 + c.id = o.customer_id":                                    true,
		"SELECT 1 FROM orders o JOIN shops c ON c.id = o.customer_id JOIN customers d ON d.shop = c.shop":        true,
		"SELECT 1 FROM orders o JOIN customers c ON c.id >= o.customer_id":                                       true,
		"SELECT customer_id FROM orders":                                                                         true,
		"SELECT count(*) FROM orders":                                                                            false,
		"SELECT 1 FROM orders WHERE customer_id = 4 AND EXISTS (SELECT 1 FROM customers WHERE id = customer_id)": false,
	} {
		assert.Equal(t, told, len(Table{}.WithJoins([]KnownJoin{one}).Lines(statement, Room)) > 0, statement)
	}
	for statement, told := range map[string]bool{
		"SELECT 1 FROM orders o JOIN customers c ON c.id = o.customer_id":                     true,
		"SELECT 1 FROM orders o JOIN customers c ON c.id = o.customer_id AND o.shop = c.shop": false,
		"SELECT 1 FROM orders o JOIN customers c USING (shop) WHERE c.id = o.customer_id":     false,
		"SELECT 1 FROM orders o JOIN customers c USING (shop)":                                true,
	} {
		assert.Equal(t, told, len(Table{}.WithJoins([]KnownJoin{two}).Lines(statement, Room)) > 0, statement)
	}
	text := foundJoin("customer_id", "shop.customers", func(j *KnownJoin) { j.AsText = true })
	assert.Len(t, Table{}.WithJoins([]KnownJoin{text}).Lines("SELECT 1 FROM orders o JOIN customers c ON c.id = o.customer_id", Room), 1, "it has to be compared as text")
}

func TestATableThatRefersToItself(t *testing.T) {
	t.Parallel()
	const own = "mrn://asset/table/postgresql/db.shop.categories"
	found := Table{MRN: own}.WithJoins([]KnownJoin{foundJoin("parent_id", "shop.categories")})
	declared := Table{MRN: own, References: []asset.ForeignKey{{Columns: []string{"parent_id"}, ReferencedTable: "categories", ReferencedColumns: []string{"id"}}}}
	other := Table{MRN: own, References: []asset.ForeignKey{{Columns: []string{"old_id"}, ReferencedTable: "archive.categories", ReferencedColumns: []string{"id"}}}}
	for statement, told := range map[string]bool{
		"SELECT count(*) FROM shop.categories":                                          false,
		"SELECT p.name FROM shop.products p JOIN shop.categories c ON c.id = p.kind":    false,
		"SELECT count(*) FROM shop.categories c JOIN shop.categories p ON p.id = c.top": true,
		"SELECT parent_id FROM shop.categories":                                         true,
	} {
		for what, table := range map[string]Table{"found": found, "declared": declared} {
			assert.Equal(t, told, len(table.Lines(statement, Room)) > 0, "%s: %s", what, statement)
		}
	}
	assert.Len(t, other.Lines("SELECT 1 FROM shop.categories c JOIN archive.categories a ON true", Room), 1, "one of the same name elsewhere is another table")
	from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", MRNs: []string{own}}
	told, _ := Table{Joins: found.Joins}.Told("SELECT 1 FROM products JOIN categories ON true", own, from, nil)
	assert.Empty(t, told.Lines("SELECT 1 FROM products JOIN categories ON true", Room), "Told says which table it is")
}

func TestReadingAStatementTakesTimeThatGrowsWithIt(t *testing.T) {
	t.Parallel()
	for _, s := range []string{strings.Repeat("from a, ", 40000), strings.Repeat("a = ", 80000), strings.Repeat("using (", 40000), strings.Repeat("a.", 100000), "from " + strings.Repeat("a, ", 100000)} {
		readStatement(s)
	}
}
