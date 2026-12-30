package sensitivity

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// People group by these every day, and grouping makes the name of a table no less certain.
func TestAnOrdinaryGroupedQueryIsAsCertainAsItsListing(t *testing.T) {
	for _, path := range []string{"mysql/shop.open", "clickhouse/shop.open", "postgresql/shop.public.open", "sqlite/shop.open"} {
		table := "mrn://asset/table/" + path
		catalog := setUpCatalog{fakeCatalog{assets: map[string]Asset{table: {MRN: table, Name: "open", Columns: []Column{{Name: "placed"}, {Name: "total"}}}}}, map[string]string{"database": "shop"}}
		for _, column := range []string{"status", "type", "date", "month", "day", "year", "region", "level", "value", "language", "source", "role", "size", "active", "first", "last", "text", "range", "groups"} {
			known := catalog.assets[table]
			known.Columns = append(known.Columns[:2:2], Column{Name: column})
			catalog.assets[table] = known
			c := NewClassifier(catalog)
			listed := c.Classify(t.Context(), rows(fmt.Sprintf("SELECT %s FROM open", column), []string{column}, table))
			assert.Equal(t, Clean, listed.Class, "%s of %s: %s", column, path, listed.Why)
			for _, q := range []string{
				"SELECT %[1]s, count(*) FROM open GROUP BY %[1]s",
				"SELECT %[1]s, count(*) AS n FROM open GROUP BY %[1]s ORDER BY n DESC LIMIT 10;",
				"SELECT o.%[1]s, sum(o.total) FROM open AS o WHERE o.placed >= date '2026-01-01' AND o.%[1]s IS NOT NULL GROUP BY o.%[1]s HAVING count(*) > 5 ORDER BY 2 DESC",
				"SELECT %[1]s, avg(total) FROM open WHERE extract(year FROM placed) = 2026 AND total NOT IN (1, 2) GROUP BY %[1]s ORDER BY %[1]s ASC",
			} {
				q = fmt.Sprintf(q, column)
				got := c.Classify(t.Context(), rows(q, []string{column, "n"}, table))
				assert.Equal(t, Clean, got.Class, "%s of %s: %s", q, path, got.Why)
			}
		}
	}
}
