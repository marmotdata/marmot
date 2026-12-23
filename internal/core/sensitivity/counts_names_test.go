package sensitivity

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

// setUpCatalog is a catalogue that also says what the source is set up with.
type setUpCatalog struct {
	fakeCatalog
	set map[string]string
}

func (s setUpCatalog) Setting(_ context.Context, _, key string) (string, bool) {
	return s.set[key], true
}

// openIn is a catalogue with one table called open, of a source whose database is shop.
func openIn(table string) Classifier {
	return NewClassifier(setUpCatalog{fakeCatalog{assets: map[string]Asset{table: {MRN: table, Name: "open", Columns: []Column{{Name: "v"}}}}}, map[string]string{"database": "shop"}})
}

// A query that groups gives the values of a column as one that lists them does, so the name of its table must be as certain.
func TestAGroupedQueryNamesItsTableAsCertainlyAsAnyOther(t *testing.T) {
	for _, c := range []struct{ table, from string }{
		{"mysql/shop.open", "`shop.open`"},
		{"mysql/shop.open", "Open"},
		{"mysql/shop.open", "Shop.open"},
		{"mysql/raw.open", "open"},
		{"mariadb/shop.open", "`shop.open`"},
		{"clickhouse/shop.open", "`shop.open`"},
		{"clickhouse/shop.open", "Open"},
		{"postgresql/shop.raw.open", "open"},
		{"cockroachdb/shop.public.open", `"Open"`},
	} {
		table := "mrn://asset/table/" + c.table
		listed := openIn(table).Classify(t.Context(), rows("SELECT v FROM "+c.from, []string{"v"}, table))
		assert.NotEqual(t, Clean, listed.Class, "listed from %s of %s", c.from, c.table)
		grouped := openIn(table).Classify(t.Context(), rows("SELECT v, count(*) FROM "+c.from+" GROUP BY v", []string{"v", "count"}, table))
		assert.NotEqual(t, Clean, grouped.Class, "grouped from %s of %s", c.from, c.table)
	}
	const table = "mrn://asset/table/mysql/shop.open"
	assert.Equal(t, Clean, openIn(table).Classify(t.Context(), rows("SELECT v, count(*) FROM open GROUP BY v", []string{"v", "count"}, table)).Class, "a table named as its source has it")
}

// A query that counts with a filter that finds nothing, and the look at the column that Marmot runs then, which it keeps under the column's name alone.
func TestACountBesideALookIsAsCertainOfItsTable(t *testing.T) {
	for _, c := range []struct {
		table, from string
		clean       bool
	}{
		{"mysql/shop.open", "open", true},
		{"mysql/shop.open", "Open", false},
		{"mysql/raw.open", "open", false},
		{"clickhouse/shop.open", "Open", false},
		{"postgresql/shop.public.open", "open", true},
		{"postgresql/shop.raw.open", "open", false},
	} {
		table := "mrn://asset/table/" + c.table
		count := rows("SELECT count(*) FROM "+c.from+" WHERE v = 'x'", []string{"count"}, table)
		look := rows("SELECT v, count(*) FROM "+c.from+" GROUP BY v", []string{"v"}, table)
		pair := count
		pair.Beside = []Origin{look}
		assert.Equal(t, c.clean, openIn(table).Classify(t.Context(), pair).Class == Clean, "%s of %s", c.from, c.table)
	}
}
