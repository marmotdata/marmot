package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Two slashes divide in DuckDB, so a query there stays as clean as it was, and text that holds them is only text.
func TestTwoSlashesThatHideNothing(t *testing.T) {
	duck := Asset{MRN: "mrn://asset/table/duckdb/shop.main.orders", Name: "orders", Columns: []Column{{Name: "total"}, {Name: "placed"}, {Name: "card", Labels: []string{"pii"}}}}
	snow := duck
	snow.MRN = "mrn://asset/table/snowflake/shop.main.orders"
	c := NewClassifier(fakeCatalog{assets: map[string]Asset{duck.MRN: duck, snow.MRN: snow}})
	divides := "SELECT total // 2 AS half FROM orders"
	assert.Equal(t, Clean, c.Classify(t.Context(), rows(divides, []string{"half"}, duck.MRN)).Class)
	assert.Equal(t, Sensitive, c.Classify(t.Context(), rows(divides, []string{"half"}, snow.MRN)).Class)
	assert.Empty(t, PickedBy(divides, []Asset{duck}))
	assert.Equal(t, "orders.card", PickedBy(divides, []Asset{snow}))
	for _, a := range []Asset{duck, snow} {
		assert.Len(t, ColumnsRead(a, "SELECT total FROM orders WHERE 'https://example.com' <> ''", nil), 1)
	}
	assert.Len(t, ColumnsRead(duck, divides, nil), 1)
	assert.Len(t, ColumnsRead(snow, divides, nil), 3)
}

func TestReadsWholeWhereDialectsDisagree(t *testing.T) {
	table := func(provider string) Asset {
		return Asset{MRN: "mrn://asset/table/" + provider + "/orders", Name: "orders", Columns: []Column{{Name: "total"}, {Name: "card"}}}
	}
	for s, provider := range map[string]string{
		"SELECT total // '\n, o FROM orders o // '":      "clickhouse",
		"SELECT total --1 \nFROM orders o":               "mysql",
		"SELECT total /*! , o */ FROM orders o":          "mysql",
		"SELECT total /* /* */ '*/, o, '' FROM orders o": "postgresql",
		"SELECT total -- a\r, o\nFROM orders o":          "postgresql",
		"SELECT total AS ['], o FROM orders o --']":      "sql-server",
		"SELECT '''a' + ''' , o, ''' b''' FROM orders o": "bigquery",
	} {
		assert.True(t, readsWhole(s, table(provider)), s)
	}
	for _, s := range []string{"SELECT total -- a\r\nFROM orders", "SELECT total /* a */ FROM orders", "SELECT '''a''', total FROM orders"} {
		assert.False(t, readsWhole(s, table("postgresql")), s)
	}
}

// In BigQuery three quotes begin a string that only three end, which a count is held for only where it matters.
func TestCountsWithThreeQuotes(t *testing.T) {
	a := Asset{MRN: "mrn://asset/table/bigquery/orders", Name: "orders", Columns: []Column{{Name: "town"}}}
	assert.False(t, onlyCounts("SELECT count(*) FROM orders WHERE town = '''a' OR town = ''' OR town = 'b'", []string{"n"}, []Asset{a}))
	assert.True(t, onlyCounts("SELECT count(*) FROM orders WHERE town = '''Leeds'''", []string{"n"}, []Asset{a}))
	assert.True(t, onlyCounts("SELECT count(*) FROM orders WHERE town = 'the ''Lane'''", []string{"n"}, []Asset{a}))
}
